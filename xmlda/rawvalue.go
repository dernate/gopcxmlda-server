package xmlda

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
)

// This file handles the content of a <Value> whose xsi:type this package
// does not know (KindUnknown, ADR-003). Such content is stored as it was
// received and sent back later — usually to other clients than the one it
// came from. Both directions therefore work on the tokens as written, with
// their prefixes unresolved, and what could not be sent back as
// well-formed XML is refused on the way in.

// xmlnsNamespace is the namespace of the xmlns attributes themselves. It
// must not be declared, neither for a prefix nor as the default (Namespaces
// in XML 1.0 §3), so no name in it can be written.
const xmlnsNamespace = "http://www.w3.org/2000/xmlns/"

// checkDeclaration reports whether a document may declare prefix, "" for
// the default namespace, as uri (Namespaces in XML 1.0 §3 and §5).
func checkDeclaration(prefix, uri string) error {
	switch {
	case prefix == "xmlns", uri == xmlnsNamespace, (prefix == "xml") != (uri == xmlNamespace):
		return fmt.Errorf("xmlda: prefix %q must not be bound to %q", prefix, uri)
	case prefix != "" && uri == "":
		return fmt.Errorf("xmlda: prefix %q is bound to the empty namespace", prefix)
	}
	return nil
}

// isNCName reports whether s is a name without colon, which is what each
// half of a qualified name has to be (Namespaces in XML 1.0 §4; the
// character classes are those of XML 1.0, fifth edition, §2.3).
func isNCName(s string) bool {
	for i, r := range s {
		if !isNameStartChar(r) && (i == 0 || !isLaterNameChar(r)) {
			return false
		}
	}
	return s != ""
}

func isNameStartChar(r rune) bool {
	switch {
	case 'a' <= r && r <= 'z', 'A' <= r && r <= 'Z', r == '_',
		0xC0 <= r && r <= 0x2FF && r != 0xD7 && r != 0xF7,
		0x370 <= r && r <= 0x1FFF && r != 0x37E,
		0x200C <= r && r <= 0x200D, 0x2070 <= r && r <= 0x218F,
		0x2C00 <= r && r <= 0x2FEF, 0x3001 <= r && r <= 0xD7FF,
		0xF900 <= r && r <= 0xFDCF, 0xFDF0 <= r && r < 0xFFFD,
		0x10000 <= r && r <= 0xEFFFF:
		return true
	}
	return false
}

func isLaterNameChar(r rune) bool {
	return '0' <= r && r <= '9' || r == '-' || r == '.' || r == 0xB7 ||
		0x300 <= r && r <= 0x36F || 0x203F <= r && r <= 0x2040
}

// decodeUnknown always reports consumed=true, for the same reason
// decodeScalar does: an innerxml decode reads through the end tag.
func (v *Value) decodeUnknown(d *xml.Decoder, start xml.StartElement, tn QName) (bool, error) {
	var holder struct {
		Inner []byte `xml:",innerxml"`
	}
	if err := d.DecodeElement(&holder, &start); err != nil {
		return true, fmt.Errorf("xmlda: decoding unrecognized-type value %s: %w", tn, err)
	}
	if !isNCName(tn.Local) {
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
	namespaces, err := checkRawContent(holder.Inner, func(prefix string) (string, bool) {
		if uri, ok := declared[prefix]; ok {
			return uri, true
		}
		return documentPrefix(d, prefix)
	})
	if err != nil {
		return true, fmt.Errorf("xmlda: value of type %s: %w", tn, err)
	}
	v.kind, v.typeName, v.raw = KindUnknown, tn, RawValue{
		TypeName:   tn,
		InnerXML:   holder.Inner,
		Namespaces: namespaces,
	}
	return true, nil
}

// checkRawContent verifies that inner, the content of an element that
// encoding/xml has read, is also well-formed in the points encoding/xml
// does not check: every prefix is bound, and no reserved name is redefined.
// That attributes are unique has been checked for the whole document
// (checkUniqueAttrs).
//
// It returns the bindings inner uses but does not declare, as outside
// reports them for the element around it; nil if there are none.
func checkRawContent(inner []byte, outside func(prefix string) (string, bool)) (map[string]string, error) {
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
		uri, ok := outside(prefix)
		if !ok && prefix != "" { // no default namespace is one of ""
			return "", fmt.Errorf("unbound prefix %q", prefix)
		}
		if err := checkDeclaration(prefix, uri); err != nil {
			return "", err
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

// checkRawNames checks the names of one start tag, given the bindings in
// scope: its own declarations included.
func checkRawNames(t xml.StartElement, resolve func(prefix string) (string, error)) error {
	check := func(n xml.Name) (uri string, err error) {
		if !isNCName(n.Local) {
			return "", fmt.Errorf("%q is not a qualified name", flatName(n).Local)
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
		if a.Name.Space == "" && isNCName(a.Name.Local) {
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
			_, _ = resolve(prefix)
		}
	}
	return nil
}

// marshalUnknown writes v as start's element: v's type, the bindings its
// content relies on, and the content.
func (v Value) marshalUnknown(e *xml.Encoder, start xml.StartElement) error {
	start.Attr = slices.Clone(start.Attr)
	used := make(map[string]string, len(v.raw.Namespaces)+2)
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
			if other, rebound := v.raw.Namespaces[p]; !rebound || other == uri {
				return p
			}
		}
		for n := 1; ; n++ {
			p := conventional
			if n > 1 {
				p += strconv.Itoa(n)
			}
			if other, taken := v.raw.Namespaces[p]; taken && other != uri {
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
	typeName := v.typeName.Local
	if v.typeName.Space != "" {
		typeName = prefixFor(v.typeName.Space, prefixForNamespace(v.typeName.Space)) + ":" + typeName
	}
	start.Attr = append(start.Attr, xml.Attr{Name: xml.Name{Local: xsi + ":type"}, Value: typeName})
	if uri, relied := v.raw.Namespaces[""]; relied {
		if opc, ok := ancestorPrefix(e, Namespace); !ok || uri != Namespace {
			// In a response the default namespace is the protocol's, so the
			// content's has to be declared. That applies to this element's
			// own name too, which therefore needs a prefix there.
			if ok && !strings.Contains(start.Name.Local, ":") {
				start.Name.Local = prefixFor(Namespace, opc) + ":" + start.Name.Local
			}
			start.Attr = append(start.Attr, xml.Attr{Name: xml.Name{Local: "xmlns"}, Value: uri})
		}
	}
	for _, prefix := range slices.Sorted(maps.Keys(v.raw.Namespaces)) {
		if prefix == "" {
			continue
		}
		if _, declared := used[prefix]; !declared {
			start.Attr = append(start.Attr,
				xml.Attr{Name: xml.Name{Local: "xmlns:" + prefix}, Value: v.raw.Namespaces[prefix]})
		}
	}
	if err := e.EncodeToken(start); err != nil {
		return err
	}
	if err := writeRawInnerXML(e, v.raw.InnerXML); err != nil {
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
// are dropped because they carry no value.
func writeRawInnerXML(e *xml.Encoder, raw []byte) error {
	if !hasMarkup(raw) && ValidText(string(raw)) {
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
