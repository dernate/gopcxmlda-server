package wire

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/dernate/gopcxmlda-server/internal/lexical"
	"github.com/dernate/gopcxmlda-server/internal/valuecheck"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// This file handles the content of a <Value> whose xsi:type this package
// does not know (KindUnknown, ADR-021). Such content is stored as it was
// received and sent back later — usually to other clients than the one it
// came from. Both directions therefore work on the tokens as written, with
// their prefixes unresolved, and what could not be sent back as
// well-formed XML is refused on the way in.

// checkDeclaration reports whether a document may declare prefix, "" for
// the default namespace, as uri (Namespaces in XML 1.0 §3 and §5).
func checkDeclaration(prefix, uri string) error {
	if err := checkReservedNames(prefix, uri); err != nil {
		return err
	}
	if prefix != "" && !lexical.IsNCName(prefix) {
		return fmt.Errorf("xmlda: %q is declared as a prefix, but is no name", lexical.Shortened(prefix))
	}
	if prefix != "" && uri == "" {
		return fmt.Errorf("xmlda: prefix %q is bound to the empty namespace", lexical.Shortened(prefix))
	}
	return nil
}

// decodeUnknown always reports consumed=true, for the same reason
// decodeScalar does: an innerxml decode reads through the end tag.
func (v *ValueElement) decodeUnknown(d *xml.Decoder, start xml.StartElement, tn xmlda.QName) (bool, error) {
	var holder struct {
		Inner []byte `xml:",innerxml"`
	}
	if err := d.DecodeElement(&holder, &start); err != nil {
		return true, fmt.Errorf("xmlda: decoding unrecognized-type value %s: %w", tn, err)
	}
	if !lexical.IsNCName(tn.Local) {
		return true, fmt.Errorf("xmlda: xsi:type %s is not a qualified name", tn)
	}
	// A map, not a search per prefix: a client chooses how many
	// declarations its <Value> carries and how many of them it uses, and
	// the product of the two is time spent before any item limit applies.
	declared := map[string]string{}
	for _, a := range start.Attr {
		if prefix, ok := declaredPrefix(a.Name); ok {
			declared[prefix] = a.Value
		}
	}
	namespaces, err := checkRawContent(holder.Inner, func(prefix string) prefixBinding {
		if uri, ok := declared[prefix]; ok {
			return prefixBinding{uri: uri, bound: true, noURI: isLongNoURI(uri)}
		}
		return documentPrefix(d, prefix)
	})
	if err != nil {
		return true, fmt.Errorf("xmlda: value of type %s: %w", tn, err)
	}
	valuecheck.SetRaw(&v.Value, xmlda.RawValue{
		TypeName:   tn,
		InnerXML:   holder.Inner,
		Namespaces: namespaces,
	})
	return true, nil
}

// checkRawContent verifies that inner, the content of an element that
// encoding/xml has read, is also well-formed in the points encoding/xml
// does not check: every prefix is bound, no reserved name is redefined, and
// every namespace is one that other clients can read (lexical.IsNamespaceURI).
// That attributes are unique has been checked for the whole document
// (checkUniqueAttrs).
//
// It returns the bindings inner uses but does not declare, as outside
// reports them for the element around it; nil if there are none.
func checkRawContent(inner []byte, outside func(prefix string) prefixBinding) (map[string]string, error) {
	var inherited map[string]string
	// scopes holds, per prefix, the URIs the open elements bind it to, the
	// innermost last. open holds the prefixes each open element declares.
	scopes := map[string][]string{}
	var open [][]string

	resolve := func(prefix string) (string, error) {
		if prefix == "xml" {
			return xmlNamespace, nil
		}
		if uris := scopes[prefix]; len(uris) > 0 {
			return uris[len(uris)-1], nil
		}
		if uri, ok := inherited[prefix]; ok {
			return uri, nil
		}
		b := outside(prefix)
		uri := b.uri
		if !b.bound && prefix != "" { // no default namespace is one of ""
			return "", fmt.Errorf("%w %q", errUnboundPrefix, lexical.Shortened(prefix))
		}
		if err := checkDeclaration(prefix, uri); err != nil {
			return "", err
		}
		if b.noURI || len(uri) <= DefaultMaxNamespaceLength && !lexical.IsNamespaceURI(uri) {
			return "", fmt.Errorf("prefix %q: %s", lexical.Shortened(prefix), lexical.NoNamespaceURI)
		}
		if inherited == nil {
			inherited = map[string]string{}
		}
		inherited[prefix] = uri
		return uri, nil
	}

	d := xml.NewDecoder(bytes.NewReader(inner))
	for {
		tok, err := d.RawToken()
		if errors.Is(err, io.EOF) {
			return inherited, nil
		}
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			var declares []string
			for _, a := range t.Attr {
				prefix, ok := declaredPrefix(a.Name)
				if !ok {
					continue
				}
				if err := checkDeclaration(prefix, a.Value); err != nil {
					return nil, err
				}
				if !lexical.IsNamespaceURI(a.Value) {
					return nil, fmt.Errorf("prefix %q: %s", lexical.Shortened(prefix), lexical.NoNamespaceURI)
				}
				scopes[prefix] = append(scopes[prefix], a.Value)
				declares = append(declares, prefix)
			}
			open = append(open, declares)
			if err := checkRawNames(t, resolve); err != nil {
				return nil, err
			}
		case xml.EndElement:
			for _, prefix := range open[len(open)-1] {
				scopes[prefix] = scopes[prefix][:len(scopes[prefix])-1]
			}
			open = open[:len(open)-1]
		}
	}
}

var errUnboundPrefix = errors.New("unbound prefix")

// checkRawNames checks the names of one start tag, given the bindings in
// scope: its own declarations included.
func checkRawNames(t xml.StartElement, resolve func(prefix string) (string, error)) error {
	check := func(n xml.Name) (uri string, err error) {
		if !lexical.IsNCName(n.Local) {
			return "", fmt.Errorf("%q is not a qualified name", lexical.Shortened(flatName(n).Local))
		}
		return resolve(n.Space)
	}
	if _, err := check(t.Name); err != nil {
		return err
	}
	for _, a := range t.Attr {
		if _, ok := declaredPrefix(a.Name); ok {
			continue
		}
		if a.Name.Space == "" && lexical.IsNCName(a.Name.Local) {
			continue // the default namespace is not for attributes
		}
		uri, err := check(a.Name)
		if err != nil {
			return err
		}
		if uri == XSINamespace && a.Name.Local == "type" {
			// The one attribute whose VALUE is known to use a prefix. A
			// binding found here is kept with the value like any other. If
			// there is none, that is a flaw of the vendor's type and not
			// of the document, so it is no reason to refuse the value.
			prefix, _, ok := strings.Cut(strings.TrimSpace(a.Value), ":")
			if !ok {
				prefix = ""
			}
			if _, err := resolve(prefix); err != nil && !errors.Is(err, errUnboundPrefix) {
				return err
			}
		}
	}
	return nil
}

// writeUnknown writes v as start's element: v's type, the bindings its
// content relies on, and the content.
func writeUnknown(e *xml.Encoder, start xml.StartElement, v *xmlda.Value) error {
	raw, ok := valuecheck.SharedContent(v).(xmlda.RawValue)
	if !ok {
		return fmt.Errorf("xmlda: a value of type %s has no raw content", v.TypeName())
	}
	start.Attr = slices.Clone(start.Attr)
	used := make(map[string]string, len(raw.Namespaces)+2)
	for _, a := range start.Attr {
		if prefix, ok := strings.CutPrefix(a.Name.Local, "xmlns:"); ok {
			used[prefix] = a.Value
		}
	}
	// prefixFor returns a prefix for uri that does not collide with one the
	// content uses for something else, declaring it if necessary. The
	// content cannot be renamed, so the names chosen here have to give way.
	prefixFor := func(uri, conventional string) string {
		if p, ok := ancestorPrefix(e, uri); ok {
			if other, rebound := raw.Namespaces[p]; !rebound || other == uri {
				return p
			}
		}
		for n := 1; ; n++ {
			p := conventional
			if n > 1 {
				p += strconv.Itoa(n)
			}
			if other, taken := raw.Namespaces[p]; taken && other != uri {
				continue
			}
			if other, taken := used[p]; taken {
				if other == uri {
					return p
				}
				continue
			}
			used[p] = uri
			start.Attr = append(start.Attr, xml.Attr{Name: xml.Name{Local: "xmlns:" + p}, Value: uri})
			return p
		}
	}
	// The type goes before the declarations the content needs, so that it
	// is where typeAttrs puts it for every other value: a client is known
	// that looks for it by position.
	xsi := prefixFor(XSINamespace, "xsi")
	typeName := v.TypeName().Local
	if v.TypeName().Space != "" {
		typeName = prefixFor(v.TypeName().Space, prefixForNamespace(v.TypeName().Space)) + ":" + typeName
	}
	start.Attr = append(start.Attr, xml.Attr{Name: xml.Name{Local: xsi + ":type"}, Value: typeName})
	if uri, relied := raw.Namespaces[""]; relied {
		if opc, ok := ancestorPrefix(e, xmlda.Namespace); !ok || uri != xmlda.Namespace {
			// In a response the default namespace is the protocol's, so the
			// content's has to be declared. That applies to this element's
			// own name too, which therefore needs a prefix there.
			if ok && !strings.Contains(start.Name.Local, ":") {
				start.Name.Local = prefixFor(xmlda.Namespace, opc) + ":" + start.Name.Local
			}
			start.Attr = append(start.Attr, xml.Attr{Name: xml.Name{Local: "xmlns"}, Value: uri})
		}
	}
	for _, prefix := range slices.Sorted(maps.Keys(raw.Namespaces)) {
		if prefix == "" {
			continue
		}
		if _, declared := used[prefix]; !declared {
			start.Attr = append(start.Attr,
				xml.Attr{Name: xml.Name{Local: "xmlns:" + prefix}, Value: raw.Namespaces[prefix]})
		}
	}
	if err := e.EncodeToken(start); err != nil {
		return err
	}
	if err := writeRawInnerXML(e, raw.InnerXML); err != nil {
		return err
	}
	return e.EncodeToken(start.End())
}

// writeRawInnerXML writes the content of an unknown-typed value, which
// checkRawContent has accepted.
//
// Only elements and text are relayed. An xml.Directive or xml.ProcInst
// from the stored content would end up in the middle of a response, where
// it is not allowed or not expected, with no error to signal it. Comments
// are dropped because they carry no value. A request with a markup declaration
// is refused as a whole, and no backend can make a RawValue, so this is where
// it is guaranteed that no reply holds one.
func writeRawInnerXML(e *xml.Encoder, raw []byte) error {
	if !lexical.HasMarkup(raw) && xmlda.ValidText(string(raw)) {
		return e.EncodeToken(xml.CharData(raw)) // what the loop does, ten times as fast
	}
	// RawToken, not Token: the names are to be written as they were read.
	// Token would replace each prefix by the namespace it is bound to, and
	// for one bound outside of raw there is no way back.
	d := xml.NewDecoder(bytes.NewReader(raw))
	for {
		tok, err := d.RawToken()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("xmlda: re-encoding unknown value's inner XML: %w", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			t.Name = flatName(t.Name)
			for i := range t.Attr {
				t.Attr[i].Name = flatName(t.Attr[i].Name)
			}
			tok = t
		case xml.EndElement:
			tok = xml.EndElement{Name: flatName(t.Name)}
		case xml.CharData:
		default:
			continue
		}
		if err := e.EncodeToken(tok); err != nil {
			return err
		}
	}
}

// flatName turns a name as RawToken returns it, with the prefix in Space,
// into the "prefix:local" form this package writes names in. encoding/xml's
// encoder takes a non-empty Space for a namespace URI and would declare it.
func flatName(n xml.Name) xml.Name {
	if n.Space == "" {
		return n
	}
	return xml.Name{Local: n.Space + ":" + n.Local}
}
