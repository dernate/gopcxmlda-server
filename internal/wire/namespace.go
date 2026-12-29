package wire

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/dernate/gopcxmlda-server/internal/element"
	"github.com/dernate/gopcxmlda-server/internal/lexical"
	"github.com/dernate/gopcxmlda-server/internal/valuecheck"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// XSINamespace is the namespace of the attributes xsi:type and xsi:nil.
const XSINamespace = "http://www.w3.org/2001/XMLSchema-instance"

const xmlNamespace = "http://www.w3.org/XML/1998/namespace"

// prefixScope is one decoded document's namespace-prefix context, used
// when a QName's prefix is not declared on the element the value itself
// came from (see resolveQNameIn).
type prefixScope struct {
	table *prefixTable
}

// prefixTable holds what every prefix of one document is bound to, as the
// places where that changes. The key is the prefix, "" for the default
// namespace; each list is in document order.
type prefixTable struct {
	bindings map[string][]prefixBinding
}

// prefixBinding says what a prefix is bound to from offset on, up to the
// next entry for it. offset is an input offset of the decoder: the end of a
// start tag that declares the prefix, or the end of the element's end tag,
// where the binding around the element applies again.
type prefixBinding struct {
	offset int64
	uri    string
	bound  bool
	// noURI is set for a uri beyond DefaultMaxNamespaceLength that is none. It
	// is found out once for the declaration, and not for each of the values
	// that use the prefix.
	noURI bool
}

// lookup returns the URI prefix is bound to at offset. ok is false if no
// declaration of it is in scope there.
func (t *prefixTable) lookup(prefix string, offset int64) (uri string, ok bool) {
	b := t.bindingAt(prefix, offset)
	return b.uri, b.bound
}

func (t *prefixTable) bindingAt(prefix string, offset int64) prefixBinding {
	if prefix == "xml" {
		return prefixBinding{uri: xmlNamespace, bound: true} // by definition, in every document
	}
	bindings := t.bindings[prefix]
	i := sort.Search(len(bindings), func(i int) bool {
		valuecheck.CountSteps(1)
		return bindings[i].offset > offset
	}) - 1
	if i < 0 {
		return prefixBinding{}
	}
	return bindings[i]
}

// decoderScopes associates a *xml.Decoder instance with the prefixScope
// built for the document it is decoding.
//
// Keying on the decoder pointer is forced by xml.Unmarshaler's signature:
// UnmarshalXML receives only (*xml.Decoder, xml.StartElement), with no
// room for caller-supplied context, and a nested value's xsi:type or
// ResultID cannot be resolved without the document's declarations. Two
// facts make it safe: encoding/xml passes the same *Decoder pointer
// through every nested UnmarshalXML call within one Decode invocation,
// and each top-level Decode uses a fresh *Decoder — so entries never
// bleed between unrelated or concurrent decodes. The entry is removed by
// the cleanup function withScope returns, which every entry point defers
// (so it runs on a panicking decode too, and no stale entry can outlive
// its decoder and be inherited by a later one allocated at the same
// address).
var decoderScopes sync.Map // map[*xml.Decoder]*prefixScope

// protocolNamespaces are the names a conforming request has to declare, or
// that SOAP toolkits declare in every one. They are fixed by the
// specifications and not chosen by a client, so
// DocumentLimits.MaxNamespaceLength does not apply to them: a limit that
// suits short item names would otherwise refuse every request.
var protocolNamespaces = map[string]bool{
	xmlda.Namespace:        true,
	xmlda.XSDNamespace:     true,
	XSINamespace:           true,
	xmlNamespace:           true,
	lexical.XMLNSNamespace: true, // refused by checkReservedNames
	"http://schemas.xmlsoap.org/soap/envelope/": true,
	"http://schemas.xmlsoap.org/soap/encoding/": true,
	"http://www.w3.org/2003/05/soap-envelope":   true,
	"http://www.w3.org/2003/05/soap-encoding":   true,
}

// errDocumentType refuses a document type declaration: "A SOAP message MUST NOT
// contain a Document Type Declaration" (SOAP 1.1 §3), "The XML infoset of a SOAP
// message MUST NOT contain a document type declaration information item" (SOAP
// 1.2 Part 1 §5).
var errDocumentType = errors.New("xmlda: a document type declaration (DOCTYPE) is not allowed in a SOAP message")

// errNotUTF8 refuses a document with bytes that are no UTF-8, wherever they
// stand: "It is a fatal error if an XML entity is determined (...) to be encoded
// in a certain encoding but contains byte sequences that are not legal in that
// encoding" (XML 1.0 §4.3.3).
var errNotUTF8 = errors.New("xmlda: the document is not valid UTF-8")

// errMarkupDeclaration refuses every other "<!" construct that is no comment
// and no CDATA section. Inside or behind the root element none is well-formed
// (XML 1.0 §2.1, §2.8), and before it only a document type declaration is.
// encoding/xml hands each out as an xml.Directive, wherever it stands.
var errMarkupDeclaration = errors.New("xmlda: a markup declaration (<!…>) is not allowed in a SOAP message")

func isDocumentType(d xml.Directive) bool {
	const keyword = "DOCTYPE"
	return len(d) >= len(keyword) && strings.EqualFold(string(d[:len(keyword)]), keyword)
}

// documentHead is what buildPrefixTable learns about the request on the way.
type documentHead struct {
	op    xml.Name // the SOAP Body's first child
	envNS string   // the namespace of the root element
	// textBeforeRoot reports, before the root element, a CDATA section, a
	// character reference, or a character that XML does not count as white
	// space.
	textBeforeRoot bool
	// rootLocal is the local name of the root element.
	rootLocal string
	envelope  EnvelopeChildren
	// localeID is that of the operation or of its Options.
	localeID    string
	localeIDSet bool
}

// checkReferences returns an error if source, from which d has just read tok,
// has a reference to a surrogate, such as &#xD800;. A document with one is not
// well-formed (XML 1.0 §4.1, "Legal Character"). encoding/xml says so for all
// others that are no character, but reads these as U+FFFD, and a client's
// value would be another one without anybody being told.
func checkReferences(d *xml.Decoder, tok xml.Token, source []byte) error {
	const read = "\uFFFD" // what encoding/xml makes of it
	switch t := tok.(type) {
	case xml.CharData:
		if !bytes.Contains(t, []byte(read)) || bytes.HasPrefix(source, []byte("<![CDATA[")) {
			return nil
		}
	case xml.StartElement:
		if !slices.ContainsFunc(t.Attr, func(a xml.Attr) bool { return strings.Contains(a.Value, read) }) {
			return nil
		}
	default:
		return nil
	}
	for {
		_, after, ok := bytes.Cut(source, []byte("&#"))
		if !ok {
			return nil
		}
		number, rest, _ := bytes.Cut(after, []byte(";"))
		digits, base := string(number), 10
		if hex, ok := strings.CutPrefix(digits, "x"); ok {
			digits, base = hex, 16
		}
		if n, err := strconv.ParseUint(digits, base, 32); err == nil && 0xD800 <= n && n <= 0xDFFF {
			line, _ := d.InputPos()
			return &xml.SyntaxError{Msg: fmt.Sprintf("illegal character code %U", n), Line: line}
		}
		source = rest
	}
}

// buildPrefixTable scans raw for every namespace declaration
// (xmlns="uri", the default namespace, and xmlns:prefix="uri") and records
// it with its scope. It also returns the document's head, also with an
// error, as far as it is known by then: whoever reports it has to know in
// which SOAP version, for which operation and in which language.
//
// The scopes are kept as input offsets because that is what ties them to
// the later, typed decode: it reads the same bytes, and a nested
// UnmarshalXML can ask its decoder for the offset but not for the elements
// it is in.
func buildPrefixTable(raw []byte, limits DocumentLimits) (*prefixTable, documentHead, error) {
	table := &prefixTable{bindings: map[string][]prefixBinding{}}
	// inScope holds, per prefix, what the open elements bind it to, the
	// innermost last.
	inScope := map[string][]prefixBinding{}
	d := newDecoder(raw)
	depth := 0
	type openElement struct {
		local    string
		own      bool     // in the namespace of the root element
		declared []string // prefixes
	}
	// path records the currently-open elements, so this
	// pass can also pick out the SOAP Body's first child — the operation
	// name. It is the only thing IdentifyOperation ever needed, and
	// tokenizing the entire document a second time to learn it cost 1.8 ms
	// and 293 KB on a 1000-item Read, roughly a ninth of the whole
	// request. This pass already visits every start element.
	var path []openElement
	var head documentHead
	rootSeen := false
	// declared is why a declaration before the root element refuses the
	// document. The scan goes on to the root, whose namespace says in which
	// SOAP version to answer.
	var declared error
	// tooLong is set once a namespace name exceeds the limit. From then on
	// the scan only looks for the operation. In particular it does not
	// compare attribute names any more, which takes time proportional to
	// the namespace names in them.
	var tooLong error
	items := map[string]int{} // by the element name of the list's entries
	for {
		if tooLong != nil && head.op.Local != "" {
			return nil, head, tooLong
		}
		start := d.InputOffset()
		tok, err := d.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err == nil {
			err = checkReferences(d, tok, raw[start:d.InputOffset()])
		}
		if err != nil {
			// Also of an entity that a declaration would have defined,
			// which encoding/xml does not read.
			if declared != nil {
				return nil, head, declared
			}
			return nil, head, fmt.Errorf("xmlda: scanning namespace declarations: %w", err)
		}
		if dir, ok := tok.(xml.Directive); ok {
			if rootSeen {
				return nil, head, errMarkupDeclaration
			}
			if declared == nil {
				declared = errMarkupDeclaration
				if isDocumentType(dir) {
					declared = errDocumentType
				}
			}
		}
		if pi, ok := tok.(xml.ProcInst); ok && strings.EqualFold(pi.Target, "xml") {
			// normalizeDocument has removed the one that is allowed. This
			// covers the declarations that name no encoding, or UTF-8;
			// refuseCharset covers the others.
			return nil, head, errMisplacedDeclaration
		}
		if _, ok := tok.(xml.EndElement); ok {
			depth--
			closed := path[len(path)-1]
			path = path[:len(path)-1]
			for _, prefix := range closed.declared {
				outer := inScope[prefix][:len(inScope[prefix])-1]
				inScope[prefix] = outer
				var b prefixBinding
				if len(outer) > 0 {
					b = outer[len(outer)-1]
				}
				b.offset = d.InputOffset()
				table.bindings[prefix] = append(table.bindings[prefix], b)
			}
			continue
		}
		// Before the root element only space, tab, CR and LF are white space
		// (XML 1.0 §2.3, §2.8), and neither a CDATA section nor a character
		// reference may stand there. The check for text below goes by
		// bytes.TrimSpace, which also trims U+0085, U+00A0, U+3000 and the
		// other white space of Unicode: these, written as they are, and an
		// empty or blank section or reference pass it, and the request is
		// processed.
		if _, ok := tok.(xml.CharData); ok && !rootSeen && len(bytes.TrimLeft(raw[start:d.InputOffset()], " \t\r\n")) > 0 {
			head.textBeforeRoot = true
		}
		if text, ok := tok.(xml.CharData); ok && depth == 0 && len(bytes.TrimSpace(text)) > 0 {
			return nil, head, errors.New("xmlda: text outside the document's root element")
		}
		se, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		depth++
		if depth == 1 {
			// encoding/xml reads a sequence of elements without complaint,
			// but a document has exactly one root (XML 1.0 §2.1) — and the
			// typed decode only ever looks at the first. Without this
			// check the operation below could come from a later root, and
			// its handler would run on a payload that was never decoded.
			if rootSeen {
				return nil, head, fmt.Errorf("xmlda: second root element <%s>", lexical.Shortened(se.Name.Local))
			}
			rootSeen = true
			head.envNS, head.rootLocal = se.Name.Space, se.Name.Local
			if declared != nil {
				return nil, head, declared
			}
		}
		// A Header and a Body are those in the namespace of the Envelope
		// (SOAP 1.1 §4, SOAP 1.2 Part 1 §5); the typed decode matches them
		// in the same way.
		own := se.Name.Space == head.envNS
		if len(path) == 1 {
			head.envelope.child(se.Name.Local, own)
		}
		// Envelope / Body / operation: the first element in the Body.
		inBody := len(path) >= 2 && path[1].own && path[1].local == "Body"
		if head.op.Local == "" && len(path) == 2 && inBody {
			head.op = se.Name
			head.localeID, head.localeIDSet = attrValue(se.Attr, xml.Name{Local: "LocaleID"})
		}
		if len(path) == 3 && inBody && isElement(se.Name, "Options") && !head.localeIDSet {
			head.localeID, head.localeIDSet = attrValue(se.Attr, xml.Name{Local: "LocaleID"})
		}
		// The depth check rides along on this pass because it is the first
		// thing that touches the document, and every protocol limit —
		// MaxItemsPerRequest above all — only applies after a full decode.
		// Nesting costs memory super-linearly in the decoder's own
		// bookkeeping: at the default 4 MiB body limit, ~600 000 nested
		// elements turned one request into ~128 MiB of live heap and a
		// second of CPU, which is an amplification MaxRequestBodyBytes
		// cannot see. No conforming OPC XML-DA document comes close to
		// the default ceiling.
		if limits.MaxElementDepth > 0 && depth > limits.MaxElementDepth {
			return nil, head, fmt.Errorf("xmlda: element nesting exceeds the maximum depth of %d", limits.MaxElementDepth)
		}
		if limits.MaxItems > 0 && len(path) >= 3 && inBody {
			name := se.Name.Local
			isItem := false
			switch name {
			case "Items":
				isItem = len(path) == 4 && path[3].local == "ItemList"
			case "ItemIDs", "PropertyNames", "ServerSubHandles":
				isItem = len(path) == 3
			}
			if isItem {
				if items[name]++; items[name] > limits.MaxItems {
					return nil, head, &TooManyItemsError{Element: name, Limit: limits.MaxItems}
				}
			}
		}
		if tooLong == nil {
			tooLong = limits.checkNamespaces(se)
		}
		if tooLong != nil {
			path = append(path, openElement{local: se.Name.Local, own: own})
			continue
		}
		if err := checkUniqueAttrs(se); err != nil {
			return nil, head, err
		}
		var prefixes []string
		for _, a := range se.Attr {
			prefix, ok := declaredPrefix(a.Name)
			if !ok {
				continue
			}
			if err := checkReservedNames(prefix, a.Value); err != nil {
				return nil, head, err
			}
			b := prefixBinding{offset: d.InputOffset(), uri: a.Value, bound: true, noURI: isLongNoURI(a.Value)}
			inScope[prefix] = append(inScope[prefix], b)
			table.bindings[prefix] = append(table.bindings[prefix], b)
			prefixes = append(prefixes, prefix)
		}
		path = append(path, openElement{local: se.Name.Local, own: own, declared: prefixes})
	}
	if tooLong != nil {
		return nil, head, tooLong
	}
	if declared != nil {
		return nil, head, declared
	}
	if !rootSeen {
		return nil, head, errors.New("xmlda: the document has no root element")
	}
	return table, head, nil
}

// checkReservedNames returns an error if a declaration of prefix, "" for the
// default namespace, as uri redefines a reserved name (Namespaces in XML 1.0 §3,
// "Reserved Prefixes and Namespace Names"): xml stands for its namespace, which it
// may be declared as, and no other prefix for that; xmlns must not be declared, and
// nothing as its namespace. encoding/xml does not mind. Such a document is not
// namespace-well-formed. What its names mean is not defined, those that do not
// have the prefix included, so it is refused as a whole.
func checkReservedNames(prefix, uri string) error {
	if prefix != "xmlns" && uri != lexical.XMLNSNamespace && (prefix == "xml") == (uri == xmlNamespace) {
		return nil
	}
	name := "the default namespace"
	if prefix != "" {
		name = fmt.Sprintf("the prefix %q", lexical.Shortened(prefix))
	}
	return fmt.Errorf("xmlda: %s must not be declared as %q", name, lexical.Shortened(uri))
}

// checkUniqueAttrs refuses a start tag that has two attributes of the same
// name, which encoding/xml lets pass. Such a document is not well-formed
// (XML 1.0 §3.1), or not namespace-well-formed if the names are equal only
// once their prefixes are resolved, as they are here (Namespaces in XML 1.0
// §6.3). It says nothing definite about anything that depends on the
// attribute, so it is refused as a whole and not item by item.
func checkUniqueAttrs(se xml.StartElement) error {
	const few = 16 // up to here comparing each with each is the fastest
	var seen map[xml.Name]struct{}
	if len(se.Attr) > few {
		seen = make(map[xml.Name]struct{}, len(se.Attr))
	}
	for i, a := range se.Attr {
		var dup bool
		if seen != nil {
			_, dup = seen[a.Name]
			seen[a.Name] = struct{}{}
		} else {
			dup = slices.ContainsFunc(se.Attr[:i], func(b xml.Attr) bool { return b.Name == a.Name })
		}
		if dup {
			return fmt.Errorf("xmlda: <%s> has two attributes %q", lexical.Shortened(se.Name.Local), lexical.Shortened(a.Name.Local))
		}
	}
	return nil
}

// encoderScopes associates an *xml.Encoder with the namespace prefixes an
// ANCESTOR element has already declared, so the elements below it need not
// declare them again.
//
// It is the encode-side twin of decoderScopes and exists for the same
// reason: xml.Marshaler's signature is MarshalXML(*xml.Encoder,
// xml.StartElement) and leaves no room for caller-supplied context, while
// the decision "does this element still have to declare xmlns:opc" needs
// exactly that. Keying on the encoder pointer is safe for the same two
// reasons as on the decoder side: encoding/xml threads one *Encoder
// through every nested MarshalXML of a single Encode, and each top-level
// Encode uses a fresh one.
//
// Without it every element declared its own prefixes, because none could
// know what its parent had done. That is correct XML and it is what makes
// a standalone xmlda.Value self-contained — but inside a full response it
// meant 6004 xmlns declarations for a 1000-item Read, 62 % of the bytes on
// the wire.
var encoderScopes sync.Map // map[*xml.Encoder]map[string]string  (URI -> prefix)

// DeclareAncestorNamespaces records that an enclosing element of whatever
// e writes next already declares decls (a URI -> prefix map), so this
// package's marshalers can reference those prefixes without redeclaring
// them. It returns a cleanup function the caller must defer.
//
// The caller is responsible for actually emitting the declarations on that
// ancestor; getting that wrong produces a document with unbound prefixes.
// In this library there is exactly one such caller — the response writer,
// which is also the one place that knows both the SOAP envelope and the
// OPC XML-DA namespaces.
func DeclareAncestorNamespaces(e *xml.Encoder, decls map[string]string) func() {
	if len(decls) == 0 {
		return func() {}
	}
	cp := make(map[string]string, len(decls))
	maps.Copy(cp, decls)
	encoderScopes.Store(e, cp)
	return func() { encoderScopes.Delete(e) }
}

// ancestorPrefix reports the prefix an ancestor already bound to space,
// if any.
func ancestorPrefix(e *xml.Encoder, space string) (string, bool) {
	if e == nil || space == "" {
		return "", false
	}
	v, ok := encoderScopes.Load(e)
	if !ok {
		return "", false
	}
	prefix, ok := v.(map[string]string)[space]
	return prefix, ok
}

// ResponseNamespaces is the set of namespaces this package's response
// marshalers reference, in the conventional prefixes they use. A caller
// that declares exactly these on an enclosing element and passes them to
// DeclareAncestorNamespaces gets the same document with each declaration
// written once instead of once per element.
func ResponseNamespaces() map[string]string {
	return map[string]string{
		xmlda.Namespace:    "opc",
		xmlda.XSDNamespace: "xsd",
		XSINamespace:       "xsi",
	}
}

// withScope registers table as the prefix scope for d and returns a cleanup
// function that must be called (via defer) once the top-level decode using d
// has returned, to prevent the map from growing unboundedly across many
// decodes.
func withScope(d *xml.Decoder, table *prefixTable) func() {
	decoderScopes.Store(d, &prefixScope{table: table})
	return func() { decoderScopes.Delete(d) }
}

// declaredPrefix reports the prefix a decoded attribute declares, "" for
// the default namespace, or false if it is not a namespace declaration.
func declaredPrefix(n xml.Name) (string, bool) {
	switch {
	case n.Space == "xmlns":
		return n.Local, true
	case n.Space == "" && n.Local == "xmlns":
		return "", true
	default:
		return "", false
	}
}

// localPrefixBinding reports the URI attrs binds prefix to, if any.
// prefix "" asks about the default namespace (xmlns="…"), which may
// legitimately be bound to the empty URI as an explicit reset — hence the
// second return value rather than an empty-string sentinel.
func localPrefixBinding(attrs []xml.Attr, prefix string) (string, bool) {
	for i, a := range attrs {
		if p, ok := declaredPrefix(a.Name); ok && p == prefix {
			valuecheck.CountSteps(i + 1)
			return a.Value, true
		}
	}
	valuecheck.CountSteps(len(attrs))
	return "", false
}

// resolveQNameIn resolves raw ("prefix:local", or a bare local name)
// against, in order: the namespace declarations carried on elemAttrs —
// the attribute list of the very element the value came from — and then
// the declarations on the elements around the decoder's position.
//
// The element's own declarations have to be looked at separately, not only
// because they win: callers may resolve after they have read the element
// to its end, where its own declarations no longer apply.
func resolveQNameIn(d *xml.Decoder, elemAttrs []xml.Attr, raw string) (xmlda.QName, error) {
	raw = lexical.Collapse(raw)
	prefix, local, hasPrefix := strings.Cut(raw, ":")
	if !hasPrefix {
		local, prefix = prefix, ""
	}
	if !lexical.IsQName(raw) {
		return xmlda.QName{}, fmt.Errorf("xmlda: %q is not a qualified name", lexical.Shortened(raw))
	}
	if uri, ok := localPrefixBinding(elemAttrs, prefix); ok {
		switch {
		case uri == lexical.XMLNSNamespace:
			return xmlda.QName{}, fmt.Errorf("xmlda: unresolvable QName %q: prefix %q is bound to the reserved namespace %s", lexical.Shortened(raw), lexical.Shortened(prefix), uri)
		case uri != "":
			return xmlda.QName{Space: uri, Local: local}, nil
		case prefix == "":
			// xmlns="" — an explicit "no default namespace" reset, which
			// this library's own encoder emits for an unqualified QName.
			return xmlda.QName{Local: local}, nil
		default:
			return xmlda.QName{}, fmt.Errorf("xmlda: unresolvable QName %q: prefix %q is locally bound to the empty namespace", lexical.Shortened(raw), lexical.Shortened(prefix))
		}
	}
	return resolveQName(d, raw)
}

// isLongNoURI is what prefixBinding.noURI says.
func isLongNoURI(uri string) bool {
	if len(uri) <= DefaultMaxNamespaceLength {
		return false
	}
	valuecheck.CountSteps(len(uri))
	return !lexical.IsNamespaceURI(uri)
}

// namesNoURI reports whether the prefix of raw, which resolveQNameIn has
// resolved to a name beyond DefaultMaxNamespaceLength, is bound to something
// that is no URI.
func namesNoURI(d *xml.Decoder, elemAttrs []xml.Attr, raw string) bool {
	prefix, _, hasPrefix := strings.Cut(raw, ":")
	if !hasPrefix {
		prefix = ""
	}
	if uri, ok := localPrefixBinding(elemAttrs, prefix); ok {
		return isLongNoURI(uri)
	}
	scope, ok := decoderScopes.Load(d)
	return ok && scope.(*prefixScope).table.bindingAt(prefix, d.InputOffset()).noURI
}

// errNoDefaultNamespace is why a name without a prefix is not resolved. It
// would be one without a namespace, which no code and no type is; see
// decodePropertyNameElement for the names that may be.
var errNoDefaultNamespace = errors.New("no default namespace in scope")

// resolveQName is the single place any "prefix:local" wire text is ever
// interpreted. It resolves raw (an xsi:type value, a ResultID value, an
// ItemProperty Name, ...) against the prefix scope registered for d via
// withScope. Everywhere else in this package, QName equality is by
// (Space, Local) only — never by comparing prefixed strings.
func resolveQName(d *xml.Decoder, raw string) (xmlda.QName, error) {
	prefix, local, hasPrefix := strings.Cut(lexical.Collapse(raw), ":")
	if !hasPrefix {
		// No colon: local name only, resolved against the default namespace
		// in scope (which may itself be "" if no default namespace applies).
		local, prefix = prefix, ""
	}
	scope, ok := decoderScopes.Load(d)
	if !ok {
		// Not an internal error: this is what a caller sees who reached
		// for encoding/xml directly. Say so, and name the fix — a QName
		// value like xsi:type or ResultID cannot be resolved without the
		// document's prefix declarations, which only xmlda's own entry
		// points collect.
		return xmlda.QName{}, fmt.Errorf("xmlda: cannot resolve QName %q: this type must be decoded via "+
			"wire.Decode or (*wire.Document).Decode, not encoding/xml's Unmarshal/Decode, "+
			"which cannot supply the document's namespace-prefix scope", raw)
	}
	ps, ok := scope.(*prefixScope)
	if !ok {
		return xmlda.QName{}, fmt.Errorf("xmlda: prefix scope for this decoder holds %T, not a *prefixScope "+
			"(internal inconsistency)", scope)
	}
	uri, ok := ps.table.lookup(prefix, d.InputOffset())
	if !ok || (uri == "" && prefix != "") {
		if prefix == "" {
			return xmlda.QName{}, fmt.Errorf("xmlda: unresolvable QName %q: %w", lexical.Shortened(raw), errNoDefaultNamespace)
		}
		return xmlda.QName{}, fmt.Errorf("xmlda: unresolvable QName %q: unbound prefix %q", lexical.Shortened(raw), lexical.Shortened(prefix))
	}
	if uri == lexical.XMLNSNamespace {
		return xmlda.QName{}, fmt.Errorf("xmlda: unresolvable QName %q: prefix %q is bound to the reserved namespace %s", lexical.Shortened(raw), lexical.Shortened(prefix), uri)
	}
	return xmlda.QName{Space: uri, Local: local}, nil
}

// Document is a raw OPC XML-DA/SOAP document together with its
// namespace-prefix table, so that table is built once and reused across
// however many decodes a caller performs on the same bytes.
//
// A server handling a request decodes the same document at least twice —
// once to identify the operation, then again into that operation's
// concrete request type — and buildPrefixTable is itself a full
// token-level scan. Going through a Document turns four whole-document
// parses per request into two.
type Document struct {
	// raw is the document as normalizeDocument returned it, not as it was
	// received: UTF-8, without XML declaration.
	raw   []byte
	table *prefixTable
	// operation is the resolved name of the SOAP Body's first child,
	// picked up by the same pass that built the prefix table. The zero
	// Name means the document has no Body child at all.
	operation xml.Name
	// envelopeNS is the namespace of the document's root element, from
	// the same pass. It is what tells a caller which SOAP version the
	// peer spoke; this package does not interpret it.
	envelopeNS string
	rootLocal  string
	envelope   EnvelopeChildren
	// charset is what the encoding named by the transport meant for raw.
	charset charsetUse
}

// EnvelopeNamespace returns the namespace URI of the document's root
// element — for a SOAP envelope, the one that says which SOAP version the
// peer spoke. Empty when the root carries no namespace.
func (doc *Document) EnvelopeNamespace() string { return doc.envelopeNS }

// EnvelopeChildren says what stands in the root element of a document, as far
// as a SOAP envelope is concerned. Header and Body are the elements of these
// names in the root's own namespace.
type EnvelopeChildren struct {
	HasBody bool
	// OtherBeforeBody and OtherAfterBody report an element that is neither,
	// by where it stands: before the first Body, or behind it.
	OtherBeforeBody, OtherAfterBody bool
}

func (c *EnvelopeChildren) child(local string, own bool) {
	switch {
	case own && local == "Body":
		c.HasBody = true
	case own && local == "Header":
	case c.HasBody:
		c.OtherAfterBody = true
	default:
		c.OtherBeforeBody = true
	}
}

// EnvelopeChildren returns what stands in the document's root element.
func (doc *Document) EnvelopeChildren() EnvelopeChildren { return doc.envelope }

// IsEnvelope reports whether the document's root element is called Envelope,
// in whatever namespace.
func (doc *Document) IsEnvelope() bool { return doc.rootLocal == "Envelope" }

// NewDocument scans raw's namespace declarations, returning an error if raw
// is not well-formed XML or exceeds one of the default limits
// (DefaultMaxElementDepth, DefaultMaxNamespaceLength).
func NewDocument(raw []byte) (*Document, error) {
	return NewDocumentLimited(raw, DefaultMaxElementDepth)
}

// DefaultMaxElementDepth is the element-nesting ceiling NewDocument
// applies. It is a resource limit, not a protocol one: no conforming OPC
// XML-DA document nests anywhere near this deep (the deepest shape in the
// schema is Envelope/Body/Operation/ItemList/Items/Value/element, seven
// levels), while a body of nothing but nested start tags costs memory
// super-linearly in encoding/xml's own bookkeeping — an amplification
// MaxRequestBodyBytes cannot see, because it bounds the input rather than
// what the input costs.
const DefaultMaxElementDepth = 64

// DefaultMaxNamespaceLength is the limit NewDocument applies to the length
// of a namespace name, in bytes. The names in use have well below 200.
const DefaultMaxNamespaceLength = 1024

// NewDocumentLimited is NewDocument with an explicit nesting ceiling.
// A maxDepth of zero or less disables the check.
func NewDocumentLimited(raw []byte, maxDepth int) (*Document, error) {
	return NewDocumentWithLimits(raw, DocumentLimits{MaxElementDepth: maxDepth, MaxNamespaceLength: DefaultMaxNamespaceLength})
}

// DocumentLimits are the resource limits NewDocumentWithLimits enforces. A
// field of zero or less disables that limit.
type DocumentLimits struct {
	// MaxElementDepth is the element-nesting ceiling; see
	// DefaultMaxElementDepth.
	MaxElementDepth int
	// MaxSize bounds the document's size in bytes after it was decoded to
	// UTF-8. That can be more than was received: a character that takes
	// one byte in ISO-8859-1 takes two in UTF-8.
	MaxSize int64
	// MaxNamespaceLength bounds each namespace name the document declares,
	// in bytes. A document writes the name once and refers to it by a
	// prefix of one letter as often as it likes, but a type name in an
	// error or a declaration in a response contains all of it each time.
	// The namespaces of SOAP, XML Schema and OPC XML-DA are exempt. A
	// document over this limit is refused with a *NamespaceTooLongError.
	MaxNamespaceLength int
	// MaxItems bounds each list a request can have: the Items of an
	// ItemList, and ItemIDs, PropertyNames and ServerSubHandles. A decoded
	// item takes about a hundred times the memory of the shortest element
	// that is one, so counting the decoded ones would be too late. A
	// document over this limit is refused with a *TooManyItemsError at the
	// first item too many, without reading on.
	MaxItems int
}

// checkNamespaces checks the namespaces se declares.
func (l DocumentLimits) checkNamespaces(se xml.StartElement) error {
	if l.MaxNamespaceLength <= 0 {
		return nil
	}
	for _, a := range se.Attr {
		if len(a.Value) <= l.MaxNamespaceLength {
			continue
		}
		if _, ok := declaredPrefix(a.Name); ok && !protocolNamespaces[a.Value] {
			return &NamespaceTooLongError{Length: len(a.Value), Limit: l.MaxNamespaceLength}
		}
	}
	return nil
}

// NamespaceTooLongError reports a document that declares a namespace name
// longer than DocumentLimits.MaxNamespaceLength.
type NamespaceTooLongError struct {
	Length, Limit int // bytes
}

// Error implements the error interface.
func (e *NamespaceTooLongError) Error() string {
	return fmt.Sprintf("xmlda: a namespace name has %d bytes, more than the maximum of %d", e.Length, e.Limit)
}

// TooManyItemsError reports a document with a list that has more entries than
// DocumentLimits.MaxItems.
type TooManyItemsError struct {
	Element string // the name of the list's entries, e.g. "Items"
	Limit   int
}

// Error implements the error interface.
func (e *TooManyItemsError) Error() string {
	return fmt.Sprintf("xmlda: more than the maximum of %d <%s> elements", e.Limit, e.Element)
}

// DocumentError is the error of NewDocumentWithLimits and the functions
// based on it: why the document was refused, and what was known about it at
// that point, which is what answering it takes.
type DocumentError struct {
	// EnvelopeNamespace is the namespace of the root element, as
	// Document.EnvelopeNamespace returns it; "" if none was reached.
	EnvelopeNamespace string
	// RootLocal is the local name of the root element; "" if none was reached,
	// or if a CDATA section, a character reference or a character that XML does
	// not count as white space stands before it.
	RootLocal string
	// Operation is the operation the document asks for; the zero Operation
	// if that was not reached or is not one of the eight.
	Operation Operation
	// Err is the reason.
	Err error

	localeID    string
	localeIDSet bool
}

// RequestedLocaleID returns the LocaleID of the request and whether it has
// one, as RequestOptions.RequestedLocaleID does, for the text that explains
// the refusal; false if it was not reached.
func (e *DocumentError) RequestedLocaleID() (id string, ok bool) {
	return requestedLocale(e.localeID, e.localeIDSet)
}

// Error implements the error interface.
func (e *DocumentError) Error() string { return e.Err.Error() }

// Unwrap supports errors.Is and errors.As against the reason.
func (e *DocumentError) Unwrap() error { return e.Err }

// NewDocumentWithLimits is NewDocument with explicit resource limits. Its
// error is always a *DocumentError.
func NewDocumentWithLimits(raw []byte, limits DocumentLimits) (*Document, error) {
	return NewDocumentWithCharset(raw, nil, limits)
}

// NewDocumentWithCharset is NewDocumentWithLimits for a document that came
// with statements about its encoding: charsets are the charset parameters of
// its Content-Type header, as CharsetsOfContentType returns them. A document
// that is not the same text in every encoding that is named for it, by them
// or by itself, or a name the server does not know, is refused.
func NewDocumentWithCharset(raw []byte, charsets []string, limits DocumentLimits) (*Document, error) {
	raw, use, err := normalizeDocument(raw, charsets, limits.MaxSize)
	if err != nil {
		return nil, &DocumentError{Err: use.explain(err)}
	}
	table, head, err := buildPrefixTable(raw, limits)
	// A document that is refused for its encoding was scanned for the SOAP
	// version to answer in, and what the scan says about it does not matter.
	// Else: encoding/xml looks at the encoding of character data and names
	// only, not at that of comments and processing instructions.
	switch {
	case use.refusal != nil:
		err = use.refusal
	case err != nil:
	case !utf8.Valid(raw):
		err = errNotUTF8
	}
	if err != nil {
		// RootName, for a request that is refused before it is scanned, makes
		// out no root element behind either; nor is one here.
		rootLocal := head.rootLocal
		if head.textBeforeRoot {
			rootLocal = ""
		}
		return nil, &DocumentError{
			EnvelopeNamespace: head.envNS,
			RootLocal:         rootLocal,
			Operation:         operations[xmlda.QName{Space: head.op.Space, Local: head.op.Local}],
			Err:               use.explain(err),
			localeID:          head.localeID,
			localeIDSet:       head.localeIDSet,
		}
	}
	return &Document{raw: raw, table: table, operation: head.op, envelopeNS: head.envNS, rootLocal: head.rootLocal, envelope: head.envelope, charset: use}, nil
}

// DoubtfulCharset reports whether the charset given to
// NewDocumentWithCharset decided how doc was read and is probably wrong,
// because the document is valid UTF-8 or got control characters by it. It
// returns the encoding used, or "" if there is nothing to doubt. Such a
// document decodes without an error, but names in it are not what the client
// meant, so this is for a log entry about it.
func (doc *Document) DoubtfulCharset() string {
	if !doc.charset.doubtful {
		return ""
	}
	return doc.charset.name
}

// Decode decodes doc into v, with doc's prefix scope available to every
// nested UnmarshalXML call (via resolveQName) for the decode's duration.
// It may be called more than once, with different target types.
func (doc *Document) Decode(v any) error {
	d := newDecoder(doc.raw)
	defer withScope(d, doc.table)()
	return d.Decode(v)
}

// Decode is the top-level entry point for decoding a full OPC XML-DA/SOAP
// document into v. It builds the document's namespace-prefix scope once and
// makes it available to every nested UnmarshalXML call (via resolveQName)
// for the duration of the decode. Callers decoding the same bytes more
// than once should build a Document instead, to reuse that scope.
func Decode(raw []byte, v any) error {
	doc, err := NewDocument(raw)
	if err != nil {
		return err
	}
	return doc.Decode(v)
}

// newDecoder returns the decoder every entry point in this package uses.
// raw must have gone through normalizeDocument.
func newDecoder(raw []byte) *xml.Decoder {
	d := xml.NewDecoder(bytes.NewReader(raw))
	d.CharsetReader = refuseCharset
	return d
}

// isElement reports whether name is that of the element local of OPC XML-DA
// (see element.Is).
func isElement(name xml.Name, local string) bool { return element.Is(name, xmlda.Namespace, local) }

// isOwn reports whether an element called name can be one of OPC XML-DA (see
// element.In).
func isOwn(name xml.Name) bool { return element.In(name, xmlda.Namespace) }

// ownAttrs returns the attributes in attrs that can be those of an OPC XML-DA
// element. They have no namespace. One that is qualified with the namespace of
// OPC XML-DA is accepted as well: strictly it is an unknown attribute, but it
// cannot mean anything else, which is not so for one of another namespace.
//
// It is for the elements whose attributes encoding/xml decodes, which looks at
// the local name only. The others go through attrValue, which has the same
// rule.
func ownAttrs(attrs []xml.Attr) []xml.Attr {
	return slices.DeleteFunc(slices.Clone(attrs), func(a xml.Attr) bool {
		return a.Name.Space != "" && a.Name.Space != xmlda.Namespace
	})
}

// attrValue returns the value of the first attribute in attrs that is called
// name, and whether it was found. For a name without a namespace see
// ownAttrs.
func attrValue(attrs []xml.Attr, name xml.Name) (string, bool) {
	for _, a := range attrs {
		if a.Name.Local == name.Local && (a.Name.Space == name.Space || name.Space == "" && a.Name.Space == xmlda.Namespace) {
			return a.Value, true
		}
	}
	return "", false
}

// presentAttr returns the value of the attribute local without the white
// space around it, and whether there is one. A blank attribute counts as a
// missing one: "Servers and clients should support null parameters by
// intelligently ignoring them", and "by default, null and "" have the same
// meaning" (§3.1.2 p.28). It is for the attributes that are numbers,
// booleans or enumerations, none of which has an empty literal, so that
// there is nothing else a blank one could mean than the default.
func presentAttr(attrs []xml.Attr, local string) (string, bool) {
	v, _ := attrValue(attrs, xml.Name{Local: local})
	v = lexical.Collapse(v)
	return v, v != ""
}

// enumAttr is presentAttr for an enumeration. Its values are strings, in which
// whitespace counts (XML Schema Part 2 §4.3.6), so " good" is none of them.
func enumAttr(attrs []xml.Attr, local string) (string, bool) {
	if _, ok := presentAttr(attrs, local); !ok {
		return "", false
	}
	return attrValue(attrs, xml.Name{Local: local})
}

// boolAttr and int32Attr return the attribute local as the type the schema
// declares, nil if it is missing or blank. What is a boolean is the same as in a
// value, the spellings of toleratedLiterals included.
func boolAttr(attrs []xml.Attr, local string) (*bool, error) {
	v, ok := presentAttr(attrs, local)
	if !ok {
		return nil, nil
	}
	v, err := inboundLiteral(xmlda.TypeBoolean, v)
	if err != nil {
		return nil, fmt.Errorf("xmlda: invalid %s: %w", local, err)
	}
	b := v == "true" || v == "1"
	return &b, nil
}

func int32Attr(attrs []xml.Attr, local string) (*int32, error) {
	v, ok := presentAttr(attrs, local)
	if !ok {
		return nil, nil
	}
	n, err := strconv.ParseInt(v, 10, 32) // takes the literals of XML Schema and no others
	if err != nil {
		return nil, fmt.Errorf("xmlda: invalid %s: %q is not a valid xsd:int: %w", local, lexical.Shortened(v), lexical.ShortenedCause(err))
	}
	n32 := int32(n)
	return &n32, nil
}

// requestedLocale is the result of the RequestedLocaleID methods.
func requestedLocale(id string, set bool) (string, bool) {
	return id, set || id != ""
}

// qnameAttr renders qn as a plain (non-namespace-prefixed-by-Go) attribute
// named local, e.g. ID="opc:E_FAIL". It always locally declares whatever
// namespace prefix it uses — the same self-contained, conventional-prefix
// approach as typeAttrs (see value.go), so the output is correct whether
// or not the surrounding document already declares a (possibly different)
// prefix for the same namespace. Used for every QName-shaped attribute
// value in this package: OPCError.ID, ItemValue/ItemProperty ResultID,
// ItemProperty.Name, and similar.
func qnameAttr(e *xml.Encoder, existing []xml.Attr, local string, qn xmlda.QName) []xml.Attr {
	if qn.Space == "" {
		return unqualifiedQNameAttr(local, qn.Local)
	}
	if prefix, ok := ancestorPrefix(e, qn.Space); ok {
		return []xml.Attr{{Name: xml.Name{Local: local}, Value: prefix + ":" + qn.Local}}
	}
	prefix := prefixIn(existing, qn.Space)
	return []xml.Attr{
		{Name: xml.Name{Local: "xmlns:" + prefix}, Value: qn.Space},
		{Name: xml.Name{Local: local}, Value: prefix + ":" + qn.Local},
	}
}

// unqualifiedQNameAttr renders a QName that carries no namespace, as an
// attribute value.
//
// No xmlns="" reset, and that is not a shortcut: an unprefixed QName in
// an ATTRIBUTE value has no namespace by definition — unlike one in
// element content, attributes are not covered by the default namespace
// (Namespaces in XML 1.0 §6.2, "the default namespace does not apply to
// attribute names", and by extension to QName-typed attribute values).
// So the reset changed nothing about how the value reads, while doing
// real damage: xmlns="" applies to the whole carrier element, so a single
// vendor property with no namespace pulled its <Properties> element out
// of the OPC XML-DA namespace and made the ENTIRE response fail schema
// validation. A vendor name still belongs in a vendor namespace
// (§3.1.10) — that is what the warning at the call site is for — but a
// backend that omits one must not cost every other item its response.
func unqualifiedQNameAttr(local, value string) []xml.Attr {
	return []xml.Attr{{Name: xml.Name{Local: local}, Value: value}}
}

// mergeAttrs appends add to base, dropping any namespace declaration
// (xmlns or xmlns:prefix) that base already carries with the identical
// URI. It is how every element in this package assembles its attribute
// list, and it exists because XML forbids duplicate attribute names on
// one element: typeAttrs, qnameAttr and writeQName each declare
// whatever prefix they need locally (deliberately — see their doc
// comments), so an element needing two of them would otherwise emit e.g.
// xmlns:opc twice and produce a document no conforming parser accepts.
// That is not hypothetical: an ItemValue carrying both
// xsi:type="opc:ItemValue" and ResultID="opc:E_UNKNOWNITEMNAME" — the
// single most common per-item error shape in the protocol — hit it on
// every response. Go's own encoding/xml decoder tolerates duplicate
// attributes, which is why round-trip tests never caught it; expat,
// libxml2, .NET and JAXP all reject the document outright.
//
// A prefix already bound to a *different* URI is a genuine conflict
// rather than a redundancy, so it is passed through untouched: dropping
// it would silently change the QName's meaning. Preventing that conflict
// is prefixIn's job, not this function's — by the time a declaration
// reaches here the attribute value ("ext:E_VENDOR") has already been
// built around the prefix, so a rename at this point would break the
// value it belongs to. See prefixIn (value.go) for why the conflict is
// reachable at all: every non-standard namespace shares the prefix
// "ext".
//
// TestNoDuplicateAttributes (server/wireformat_test.go) enforces the
// invariant across every response shape, including the two-vendor-
// namespace case.
func mergeAttrs(base []xml.Attr, add ...xml.Attr) []xml.Attr {
	base = slices.Grow(base, len(add))
	for _, a := range add {
		if isNamespaceDecl(a) && hasIdenticalDecl(base, a) {
			continue
		}
		base = append(base, a)
	}
	return base
}

// isNamespaceDecl reports whether a is an xmlns="…" or xmlns:prefix="…"
// declaration. This package builds those as a flat Local name (e.g.
// Local: "xmlns:opc") rather than via Name.Space, because encoding/xml's
// encoder writes attribute names verbatim from Local and would otherwise
// invent its own prefix.
func isNamespaceDecl(a xml.Attr) bool {
	return a.Name.Local == "xmlns" || strings.HasPrefix(a.Name.Local, "xmlns:")
}

// hasIdenticalDecl reports whether attrs already binds want's exact
// prefix to want's exact URI.
func hasIdenticalDecl(attrs []xml.Attr, want xml.Attr) bool {
	valuecheck.CountSteps(len(attrs))
	for _, a := range attrs {
		if a.Name.Local == want.Name.Local && a.Value == want.Value {
			return true
		}
	}
	return false
}

// encodePropertyNames writes each name in names as a "PropertyNames"
// element carrying its (possibly namespace-prefixed) text — the wire
// representation shared by BrowseRequest and GetPropertiesRequest.
func encodePropertyNames(e *xml.Encoder, names []xmlda.QName) error {
	for _, pn := range names {
		pnStart := xml.StartElement{Name: xml.Name{Local: "PropertyNames"}}
		text := pn.Local
		if pn.Space != "" {
			prefix := prefixForNamespace(pn.Space)
			pnStart.Attr = append(pnStart.Attr, xml.Attr{Name: xml.Name{Local: "xmlns:" + prefix}, Value: pn.Space})
			text = prefix + ":" + pn.Local
		} else {
			// Explicitly declare "no default namespace" in this scope, the
			// same reason writeQName (valuecodec.go) and qnameAttr above
			// do: without it, an unprefixed name here would resolve on
			// decode against whatever default namespace an ancestor
			// element happens to declare, silently changing this QName's
			// identity instead of round-tripping it unchanged.
			// The element itself is one of OPC XML-DA all the same, for which
			// it then needs a prefix.
			prefix := prefixForNamespace(xmlda.Namespace)
			pnStart.Name.Local = prefix + ":" + pnStart.Name.Local
			pnStart.Attr = append(pnStart.Attr, xml.Attr{Name: xml.Name{Local: "xmlns:" + prefix}, Value: xmlda.Namespace},
				xml.Attr{Name: xml.Name{Local: "xmlns"}, Value: ""})
		}
		if err := e.EncodeToken(pnStart); err != nil {
			return err
		}
		if err := e.EncodeToken(xml.CharData(text)); err != nil {
			return err
		}
		if err := e.EncodeToken(pnStart.End()); err != nil {
			return err
		}
	}
	return nil
}

// elementText decodes start's character-data content, consuming through
// its end tag. Shared by every place this package needs a plain text
// element rather than a typed one.
func elementText(d *xml.Decoder, start xml.StartElement) (string, error) {
	var holder struct {
		Text string `xml:",chardata"`
	}
	if err := d.DecodeElement(&holder, &start); err != nil {
		return "", fmt.Errorf("xmlda: decoding <%s>: %w", start.Name.Local, err)
	}
	return holder.Text, nil
}

// appendPropertyName adds the name in one <PropertyNames> element to names,
// resolving any namespace prefix against d's scope. Shared by
// BrowseRequest.UnmarshalXML and GetPropertiesRequest.UnmarshalXML, the two
// operations that carry a PropertyNames list.
//
// An empty element, or one that is xsi:nil, names nothing and asks for
// nothing (§3.1.2 p.28: "null and \"\" have the same meaning"). What else is
// no xs:QName is an error of the request, because the reply could not name it
// to say that there is no such property. With ReturnAllProperties,
// "PropertyName is ignored" (p.70, p.77), so then it is no error either.
func appendPropertyName(names []xmlda.QName, all bool, d *xml.Decoder, start xml.StartElement) ([]xmlda.QName, error) {
	qn, err := decodePropertyNameElement(d, start)
	switch {
	case err == nil && !qn.IsZero():
		return append(names, qn), nil
	case err == nil || all && errors.As(err, new(*propertyNameError)):
		return names, nil
	default:
		return names, err
	}
}

// propertyNameError is about the content of a PropertyNames element, all of
// which has been read, and not about the document.
type propertyNameError struct{ error }

func (e *propertyNameError) Unwrap() error { return e.error }

func decodePropertyNameElement(d *xml.Decoder, start xml.StartElement) (xmlda.QName, error) {
	var holder struct {
		Text string `xml:",chardata"`
	}
	if err := d.DecodeElement(&holder, &start); err != nil {
		return xmlda.QName{}, err
	}
	text := lexical.Collapse(holder.Text)
	if text == "" {
		return xmlda.QName{}, nil
	}
	qn, err := resolveQNameIn(d, start.Attr, text)
	if errors.Is(err, errNoDefaultNamespace) {
		// An unprefixed name where there is no default namespace is a valid
		// xs:QName, without a namespace.
		qn, err = xmlda.QName{Local: text}, nil
	}
	if !lexical.IsQName(text) {
		err = fmt.Errorf("xmlda: PropertyNames %q is not a qualified name", lexical.Shortened(text))
	}
	if err != nil {
		return xmlda.QName{}, &propertyNameError{err}
	}
	return qn, nil
}

// decodeReturnFlags reads the ReturnAllProperties/ReturnPropertyValues/
// ReturnErrorText boolean attributes shared by BrowseRequest and
// GetPropertiesRequest. For all three, missing and blank mean false here:
// unlike in RequestOptions, the schema gives ReturnErrorText that default on
// these two elements. errText still tells the two cases apart, because the
// field it is for does.
func decodeReturnFlags(attrs []xml.Attr) (all, values bool, errText *bool, err error) {
	allPtr, err := boolAttr(attrs, "ReturnAllProperties")
	if err != nil {
		return false, false, nil, err
	}
	valuesPtr, err := boolAttr(attrs, "ReturnPropertyValues")
	if err != nil {
		return false, false, nil, err
	}
	if errText, err = boolAttr(attrs, "ReturnErrorText"); err != nil {
		return false, false, nil, err
	}
	return boolOrDefault(allPtr, false), boolOrDefault(valuesPtr, false), errText, nil
}
