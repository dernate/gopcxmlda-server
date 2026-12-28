package wire

import (
	"bytes"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/dernate/gopcxmlda-server/internal/lexical"
	"github.com/dernate/gopcxmlda-server/internal/valuecheck"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// --- scalar parsing/formatting ---

func parseBytesLiteral(s string) ([]byte, error) {
	// What inboundLiteral lets through is such a literal; this is only the
	// second line of defense. There may be whitespace between the characters
	// (XML Schema Part 2 §3.2.16).
	s = strings.Map(func(r rune) rune {
		if strings.ContainsRune(lexical.Space, r) {
			return -1
		}
		return r
	}, s)
	// Strict refuses a last character with bits that belong to no byte, for
	// which that section has no literal either: "AR==" would be read as "AQ==".
	b, err := base64.StdEncoding.Strict().DecodeString(s)
	if err != nil {
		return nil, fmt.Errorf("xmlda: invalid xsd:base64Binary literal: %w", err)
	}
	return b, nil
}

// parseUnsigned is strconv.ParseUint for decimal literals, except that they
// may have a sign (XSD Part 2 §3.3.13), and that a negative number is out of
// range and not a syntax error: it is an integer like any other, only not
// one the type can hold. -0 is 0.
func parseUnsigned(s string, bitSize int) (uint64, error) {
	if strings.HasPrefix(s, "-") {
		i, err := strconv.ParseInt(s, 10, 64)
		if err == nil && i != 0 {
			err = strconv.ErrRange
		}
		return 0, err
	}
	return strconv.ParseUint(strings.TrimPrefix(s, "+"), 10, bitSize)
}

// parseScalar parses text as an xsd literal of the given ScalarType. It
// does not handle TypeQName, which needs decoder-scoped prefix
// resolution and is handled directly in decodeScalar.
//
// What is a literal is decided by inboundLiteral. The parsers after it accept more,
// but do not get to see it.
func parseScalar(st xmlda.ScalarType, text string) (any, error) {
	text, err := inboundLiteral(st, text)
	if err != nil {
		return nil, err
	}
	switch st {
	case xmlda.TypeString:
		return text, nil
	case xmlda.TypeBoolean:
		b, err := strconv.ParseBool(text)
		if err != nil {
			return nil, fmt.Errorf("xmlda: invalid xsd:boolean literal %q: %w", lexical.Shortened(text), err)
		}
		return b, nil
	case xmlda.TypeFloat:
		f, err := strconv.ParseFloat(text, 32)
		if err != nil {
			return nil, fmt.Errorf("xmlda: invalid xsd:float literal %q: %w", lexical.Shortened(text), err)
		}
		return float32(f), nil
	case xmlda.TypeDouble:
		f, err := strconv.ParseFloat(text, 64)
		if err != nil {
			return nil, fmt.Errorf("xmlda: invalid xsd:double literal %q: %w", lexical.Shortened(text), err)
		}
		return f, nil
	case xmlda.TypeDecimal:
		return xmlda.NewDecimal(text)
	case xmlda.TypeLong:
		i, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("xmlda: invalid xsd:long literal %q: %w", lexical.Shortened(text), err)
		}
		return i, nil
	case xmlda.TypeInt:
		i, err := strconv.ParseInt(text, 10, 32)
		if err != nil {
			return nil, fmt.Errorf("xmlda: invalid xsd:int literal %q: %w", lexical.Shortened(text), err)
		}
		return int32(i), nil
	case xmlda.TypeShort:
		i, err := strconv.ParseInt(text, 10, 16)
		if err != nil {
			return nil, fmt.Errorf("xmlda: invalid xsd:short literal %q: %w", lexical.Shortened(text), err)
		}
		return int16(i), nil
	case xmlda.TypeByte:
		i, err := strconv.ParseInt(text, 10, 8)
		if err != nil {
			return nil, fmt.Errorf("xmlda: invalid xsd:byte literal %q: %w", lexical.Shortened(text), err)
		}
		return int8(i), nil
	case xmlda.TypeUnsignedLong:
		u, err := parseUnsigned(text, 64)
		if err != nil {
			return nil, fmt.Errorf("xmlda: invalid xsd:unsignedLong literal %q: %w", lexical.Shortened(text), err)
		}
		return u, nil
	case xmlda.TypeUnsignedInt:
		u, err := parseUnsigned(text, 32)
		if err != nil {
			return nil, fmt.Errorf("xmlda: invalid xsd:unsignedInt literal %q: %w", lexical.Shortened(text), err)
		}
		return uint32(u), nil
	case xmlda.TypeUnsignedShort:
		u, err := parseUnsigned(text, 16)
		if err != nil {
			return nil, fmt.Errorf("xmlda: invalid xsd:unsignedShort literal %q: %w", lexical.Shortened(text), err)
		}
		return uint16(u), nil
	case xmlda.TypeUnsignedByte:
		u, err := parseUnsigned(text, 8)
		if err != nil {
			return nil, fmt.Errorf("xmlda: invalid xsd:unsignedByte literal %q: %w", lexical.Shortened(text), err)
		}
		return uint8(u), nil
	case xmlda.TypeBase64Binary:
		return parseBytesLiteral(text)
	case xmlda.TypeDateTime:
		return lexical.ParseDateTime(text)
	case xmlda.TypeTime:
		return lexical.ParseTime(text)
	case xmlda.TypeDate:
		return lexical.ParseDate(text)
	case xmlda.TypeDuration:
		d := text
		if !xmlda.ValidDuration(d) {
			return nil, fmt.Errorf("xmlda: %q is not a valid xsd:duration literal", d)
		}
		return d, nil
	default:
		return nil, fmt.Errorf("xmlda: unsupported scalar type %q", st)
	}
}

// formatScalar renders val (as produced by parseScalar or one of the NewX
// constructors) as its xsd literal text. It does not handle TypeQName.
func formatScalar(st xmlda.ScalarType, val any) (string, error) {
	// Every assertion below is checked. An unchecked one would panic on a
	// Value whose declared ScalarType and stored payload disagree — which
	// no constructor and no decoding produces, but which a
	// panic is the wrong way to report: it unwinds through the encoder
	// into ServeHTTP's recover and reaches the client as a bare E_FAIL
	// with the actual cause only in a stack trace.
	bad := func(want string) (string, error) {
		return "", fmt.Errorf("xmlda: value declared as %s holds %T, not %s (internal inconsistency)", st, val, want)
	}
	switch st {
	case xmlda.TypeString:
		v, ok := val.(string)
		if !ok {
			return bad("string")
		}
		return v, nil
	case xmlda.TypeBoolean:
		v, ok := val.(bool)
		if !ok {
			return bad("bool")
		}
		if v {
			return "true", nil
		}
		return "false", nil
	case xmlda.TypeFloat:
		v, ok := val.(float32)
		if !ok {
			return bad("float32")
		}
		return lexical.FormatFloat(float64(v), 32), nil
	case xmlda.TypeDouble:
		v, ok := val.(float64)
		if !ok {
			return bad("float64")
		}
		return lexical.FormatFloat(v, 64), nil
	case xmlda.TypeDecimal:
		v, ok := val.(xmlda.Decimal)
		if !ok {
			return bad("Decimal")
		}
		return v.String(), nil
	case xmlda.TypeLong:
		v, ok := val.(int64)
		if !ok {
			return bad("int64")
		}
		return strconv.FormatInt(v, 10), nil
	case xmlda.TypeInt:
		v, ok := val.(int32)
		if !ok {
			return bad("int32")
		}
		return strconv.FormatInt(int64(v), 10), nil
	case xmlda.TypeShort:
		v, ok := val.(int16)
		if !ok {
			return bad("int16")
		}
		return strconv.FormatInt(int64(v), 10), nil
	case xmlda.TypeByte:
		v, ok := val.(int8)
		if !ok {
			return bad("int8")
		}
		return strconv.FormatInt(int64(v), 10), nil
	case xmlda.TypeUnsignedLong:
		v, ok := val.(uint64)
		if !ok {
			return bad("uint64")
		}
		return strconv.FormatUint(v, 10), nil
	case xmlda.TypeUnsignedInt:
		v, ok := val.(uint32)
		if !ok {
			return bad("uint32")
		}
		return strconv.FormatUint(uint64(v), 10), nil
	case xmlda.TypeUnsignedShort:
		v, ok := val.(uint16)
		if !ok {
			return bad("uint16")
		}
		return strconv.FormatUint(uint64(v), 10), nil
	case xmlda.TypeUnsignedByte:
		v, ok := val.(uint8)
		if !ok {
			return bad("uint8")
		}
		return strconv.FormatUint(uint64(v), 10), nil
	case xmlda.TypeBase64Binary:
		v, ok := val.([]byte)
		if !ok {
			return bad("[]byte")
		}
		return base64.StdEncoding.EncodeToString(v), nil
	case xmlda.TypeDateTime:
		v, ok := val.(time.Time)
		if !ok {
			return bad("time.Time")
		}
		return lexical.FormatDateTime(v), nil
	case xmlda.TypeTime:
		v, ok := val.(time.Time)
		if !ok {
			return bad("time.Time")
		}
		return lexical.FormatTime(v), nil
	case xmlda.TypeDate:
		v, ok := val.(time.Time)
		if !ok {
			return bad("time.Time")
		}
		return lexical.FormatDate(v), nil
	case xmlda.TypeDuration:
		v, ok := val.(string)
		if !ok {
			return bad("string")
		}
		return v, nil
	default:
		return "", fmt.Errorf("xmlda: unsupported scalar type %q", st)
	}
}

// --- xsi:type attribute rendering ---

// typeAttrs returns the {xsi:type, xmlns:*} attributes needed to declare
// tn as an element's xsi:type. It always locally declares whatever
// namespace prefix it uses (a clean, conventional name — "xsd", "opc", or
// "ext" for anything else — never Go's auto-generated synthetic prefix),
// so the output is self-contained and correct whether or not it is
// embedded in a larger document that already declares a (possibly
// different) prefix for the same namespace.
//
// xsi:type is deliberately returned first, ahead of the xmlns:*
// declarations it depends on. XML attribute order carries no semantic
// meaning — a namespace declaration's scope covers its whole element
// regardless of where in the attribute list it appears — but at least
// one real-world OPC XML-DA client (github.com/dernate/gopcxmlda, as of
// v1.1.4) decodes a <Value> element's type by reading attribute index 0
// and splitting its value on ":", rather than resolving by attribute
// name. Putting xsi:type first costs nothing and happens to make that
// client's Read/Write/Subscribe/GetProperties value decoding work; see
// docs/interoperability.md.
func typeAttrs(e *xml.Encoder, existing []xml.Attr, tn xmlda.QName) []xml.Attr {
	out := make([]xml.Attr, 0, 3)
	// xsi itself: declared here unless an ancestor already did, in which
	// case that binding is used and nothing is emitted.
	xsiPrefix, xsiInherited := ancestorPrefix(e, XSINamespace)
	if !xsiInherited {
		xsiPrefix = "xsi"
	}
	typeAttr := xml.Attr{Name: xml.Name{Local: xsiPrefix + ":type"}}
	if tn.Space == "" {
		typeAttr.Value = tn.Local
	} else if prefix, ok := ancestorPrefix(e, tn.Space); ok {
		typeAttr.Value = prefix + ":" + tn.Local
	} else {
		prefix := prefixIn(existing, tn.Space)
		typeAttr.Value = prefix + ":" + tn.Local
		out = append(out, xml.Attr{Name: xml.Name{Local: "xmlns:" + prefix}, Value: tn.Space})
	}
	out = append(out, typeAttr)
	if !xsiInherited {
		out = append(out, xml.Attr{Name: xml.Name{Local: "xmlns:xsi"}, Value: XSINamespace})
	}
	return out
}

func prefixForNamespace(space string) string {
	switch space {
	case xmlda.XSDNamespace:
		return "xsd"
	case xmlda.Namespace:
		return "opc"
	case xmlNamespace:
		return "xml" // no other prefix may be bound to it
	default:
		return "ext"
	}
}

// prefixIn returns the prefix to use for space on an element that already
// carries the attributes in existing: the conventional one from
// prefixForNamespace when it is free or already bound to this very URI,
// and a numbered variant ("ext2", "ext3", ...) when it is taken by a
// different URI.
//
// Every non-standard namespace shares the conventional prefix "ext", so
// one element declaring two QNames from two different vendor namespaces
// would otherwise emit xmlns:ext twice with different values — a
// duplicate attribute, and therefore a document no conforming parser
// accepts. That is not a contrived case: §3.1.9 requires a vendor result
// code to carry a vendor namespace and §3.1.10 requires the same of a
// vendor item property, and nothing obliges the two to be the same
// vendor. An ItemProperty naming one and failing with the other hits it.
//
// mergeAttrs cannot repair this on its own: by the time it sees the
// declaration, the attribute *value* ("ext:E_VENDOR") has already been
// built around the prefix, so the choice has to be made here, before the
// value is rendered.
func prefixIn(existing []xml.Attr, space string) string {
	base := prefixForNamespace(space)
	boundTo := func(p string) (string, bool) {
		for _, a := range existing {
			if a.Name.Local == "xmlns:"+p {
				return a.Value, true
			}
		}
		return "", false
	}
	if uri, taken := boundTo(base); !taken || uri == space {
		return base
	}
	for n := 2; ; n++ {
		cand := base + strconv.Itoa(n)
		if uri, taken := boundTo(cand); !taken || uri == space {
			return cand
		}
	}
}

// --- the element of a value ---

// ValueElement is a value as an element of a message. xmlda.Value cannot write
// or read itself, so that no application gets the idea to do that without the
// document around it; whatever has a value in a message has it as one of these.
type ValueElement struct {
	Value xmlda.Value
	// received is what a dateTime was before Value took one without a timezone
	// for UTC. ItemValue needs that to make a time or a date of it.
	received time.Time
}

// MarshalXML implements xml.Marshaler. It renders the value exactly as the
// specification's real-world wire format: scalars as element text, arrays
// as repeated scalar-typed child elements, and unknown types verbatim.
//
// It is the only way for a value into a message, together with the text that
// transmitted makes of one, and both check the value first.
func (v ValueElement) MarshalXML(e *xml.Encoder, start xml.StartElement) error {
	// Which is quick if package server has done it, see checkMark.
	if err := valuecheck.Check(&v.Value); err != nil {
		return err
	}
	return writeValue(e, start, v.Value)
}

// writeValue is MarshalXML for a value that has been checked. The
// elements of an ArrayOfAnyType go through it directly, because the check
// of the array has covered them.
//
// It writes a nil value with xsi:nil. That is for those elements: the server
// leaves a nil Value of an item out, whatever its quality (see NewNil).
func writeValue(e *xml.Encoder, start xml.StartElement, v xmlda.Value) error {
	if v.Kind() == xmlda.KindQuality && !v.IsNil() {
		// Delegated with start's attributes untouched, because
		// QualityElement writes the xsi:type itself. Adding it
		// here first would emit the attribute twice — a duplicate
		// attribute is not well-formed XML, and encoding/xml will not
		// stop it. A nilled quality falls through to the branch below,
		// which is the same shape every other nilled value takes.
		q, err := v.Quality()
		if err != nil {
			return err
		}
		return QualityElement{q}.MarshalXML(e, start)
	}
	if v.Kind() == xmlda.KindUnknown && !v.IsNil() {
		return writeUnknown(e, start, v)
	}
	base := append([]xml.Attr{}, start.Attr...)
	if v.IsNil() {
		xsi, inherited := ancestorPrefix(e, XSINamespace)
		if !inherited {
			xsi = "xsi"
		}
		if v.TypeName() != untyped {
			base = mergeAttrs(base, typeAttrs(e, base, v.TypeName())...)
		} else if !inherited {
			base = mergeAttrs(base, xml.Attr{Name: xml.Name{Local: "xmlns:xsi"}, Value: XSINamespace})
		}
		start.Attr = append(base, xml.Attr{Name: xml.Name{Local: xsi + ":nil"}, Value: "true"})
		if err := e.EncodeToken(start); err != nil {
			return err
		}
		return e.EncodeToken(start.End())
	}
	start.Attr = mergeAttrs(base, typeAttrs(e, base, v.TypeName())...)
	switch {
	case v.Kind() == xmlda.KindArray:
		return writeArray(e, start, v)
	case v.Type() == xmlda.TypeQName:
		return writeQName(e, start, v)
	default:
		val, err := scalarOf(v)
		if err != nil {
			return err
		}
		text, err := formatScalar(v.Type(), val)
		if err != nil {
			return err
		}
		return writeText(e, start, text)
	}
}

// untyped is the type of a nil value for which no type was given.
var untyped = xmlda.QName{Space: xmlda.XSDNamespace, Local: "anyType"}

// writeText writes an element that has only text.
func writeText(e *xml.Encoder, start xml.StartElement, text string) error {
	if err := e.EncodeToken(start); err != nil {
		return err
	}
	if text != "" {
		if err := e.EncodeToken(xml.CharData(text)); err != nil {
			return err
		}
	}
	return e.EncodeToken(start.End())
}

func writeQName(e *xml.Encoder, start xml.StartElement, v xmlda.Value) error {
	qn, err := v.QNameValue()
	if err != nil {
		return err
	}
	text := qn.Local
	if qn.Space != "" {
		prefix := prefixIn(start.Attr, qn.Space)
		start.Attr = mergeAttrs(start.Attr, xml.Attr{Name: xml.Name{Local: "xmlns:" + prefix}, Value: qn.Space})
		text = prefix + ":" + qn.Local
	} else {
		// The declaration below also applies to this element's own name.
		// In a response, whose default namespace it would leave, the name
		// therefore takes the prefix an ancestor bound to it.
		if p, ok := ancestorPrefix(e, xmlda.Namespace); ok && start.Name.Space == "" && !strings.Contains(start.Name.Local, ":") {
			start.Name.Local = p + ":" + start.Name.Local
		}
		// Explicitly declare "no default namespace" in this scope so an
		// unprefixed QName value round-trips unambiguously even when
		// nothing else in the document happens to declare a default
		// namespace (see resolveQName: an unprefixed value with no
		// default namespace in scope is otherwise unresolvable).
		start.Attr = mergeAttrs(start.Attr, xml.Attr{Name: xml.Name{Local: "xmlns"}, Value: ""})
	}
	if err := e.EncodeToken(start); err != nil {
		return err
	}
	if err := e.EncodeToken(xml.CharData(text)); err != nil {
		return err
	}
	return e.EncodeToken(start.End())
}

func writeArray(e *xml.Encoder, start xml.StartElement, v xmlda.Value) error {
	array, err := v.Array()
	if err != nil {
		return err
	}
	if err := e.EncodeToken(start); err != nil {
		return err
	}
	if array.ElemType() == xmlda.TypeAnyType {
		elems, err := array.Any()
		if err != nil {
			return err
		}
		for _, elem := range elems {
			if err := writeValue(e, xml.StartElement{Name: xml.Name{Local: "anyType"}}, elem); err != nil {
				return err
			}
		}
		return e.EncodeToken(start.End())
	}
	element, err := elementsOf(array)
	if err != nil {
		return err
	}
	for i := range array.Len() {
		val := element(i)
		childStart := xml.StartElement{Name: xml.Name{Local: string(array.ElemType())}}
		var text string
		if val == nil {
			// writeValue has declared the prefix if no ancestor did.
			xsi, ok := ancestorPrefix(e, XSINamespace)
			if !ok {
				xsi = "xsi"
			}
			childStart.Attr = []xml.Attr{{Name: xml.Name{Local: xsi + ":nil"}, Value: "true"}}
		} else if text, err = formatScalar(array.ElemType(), val); err != nil {
			return err
		}
		if err := writeText(e, childStart, text); err != nil {
			return err
		}
	}
	return e.EncodeToken(start.End())
}

// scalarOf returns what v, a scalar and no QName, holds.
func scalarOf(v xmlda.Value) (any, error) {
	switch v.Type() {
	case xmlda.TypeString:
		return v.StringValue()
	case xmlda.TypeBoolean:
		return v.Bool()
	case xmlda.TypeFloat:
		return v.Float32()
	case xmlda.TypeDouble:
		return v.Float64()
	case xmlda.TypeDecimal:
		return v.Decimal()
	case xmlda.TypeLong:
		return v.Int64()
	case xmlda.TypeInt:
		return v.Int32()
	case xmlda.TypeShort:
		return v.Int16()
	case xmlda.TypeByte:
		return v.Int8()
	case xmlda.TypeUnsignedLong:
		return v.Uint64()
	case xmlda.TypeUnsignedInt:
		return v.Uint32()
	case xmlda.TypeUnsignedShort:
		return v.Uint16()
	case xmlda.TypeUnsignedByte:
		return v.Uint8()
	case xmlda.TypeBase64Binary:
		return v.Bytes()
	case xmlda.TypeDateTime, xmlda.TypeTime, xmlda.TypeDate:
		return v.Time()
	case xmlda.TypeDuration:
		return v.Duration()
	default:
		return nil, fmt.Errorf("xmlda: unsupported scalar type %q", v.Type())
	}
}

// scalarValue is the opposite of scalarOf: the value of type st that holds
// what parseScalar returned for it.
func scalarValue(st xmlda.ScalarType, val any) (xmlda.Value, error) {
	switch val := val.(type) {
	case string:
		if st == xmlda.TypeDuration {
			var v xmlda.Value
			valuecheck.SetDuration(&v, val) // parseScalar has verified it
			return v, nil
		}
		return xmlda.NewString(val), nil
	case bool:
		return xmlda.NewBool(val), nil
	case float32:
		return xmlda.NewFloat32(val), nil
	case float64:
		return xmlda.NewFloat64(val), nil
	case xmlda.Decimal:
		return xmlda.NewDecimalValue(val), nil
	case int64:
		return xmlda.NewInt64(val), nil
	case int32:
		return xmlda.NewInt32(val), nil
	case int16:
		return xmlda.NewInt16(val), nil
	case int8:
		return xmlda.NewInt8(val), nil
	case uint64:
		return xmlda.NewUint64(val), nil
	case uint32:
		return xmlda.NewUint32(val), nil
	case uint16:
		return xmlda.NewUint16(val), nil
	case uint8:
		return xmlda.NewUint8(val), nil
	case []byte:
		return xmlda.NewBytes(val), nil
	case time.Time:
		switch st {
		case xmlda.TypeDateTime:
			return xmlda.NewDateTime(val), nil
		case xmlda.TypeTime:
			return xmlda.NewTime(val), nil
		case xmlda.TypeDate:
			return xmlda.NewDate(val), nil
		}
	}
	return xmlda.Value{}, fmt.Errorf("xmlda: unsupported scalar type %q", st)
}

// elementsOf returns a function for the elements of a, which is no
// ArrayOfAnyType. It returns nil for a missing string, which is the only
// element that can be missing. The array's accessors copy it, so each is
// called once, not for every element.
func elementsOf(a xmlda.Array) (func(i int) any, error) {
	switch a.ElemType() {
	case xmlda.TypeByte:
		return elements(a.Int8s())
	case xmlda.TypeShort:
		return elements(a.Int16s())
	case xmlda.TypeUnsignedShort:
		return elements(a.Uint16s())
	case xmlda.TypeInt:
		return elements(a.Int32s())
	case xmlda.TypeUnsignedInt:
		return elements(a.Uint32s())
	case xmlda.TypeLong:
		return elements(a.Int64s())
	case xmlda.TypeUnsignedLong:
		return elements(a.Uint64s())
	case xmlda.TypeFloat:
		return elements(a.Float32s())
	case xmlda.TypeDecimal:
		return elements(a.Decimals())
	case xmlda.TypeDouble:
		return elements(a.Float64s())
	case xmlda.TypeBoolean:
		return elements(a.Bools())
	case xmlda.TypeString:
		all, err := a.NullableStrings()
		return func(i int) any {
			if all[i] == nil {
				return nil
			}
			return *all[i]
		}, err
	case xmlda.TypeDateTime:
		return elements(a.DateTimes())
	default:
		return nil, fmt.Errorf("xmlda: array: unsupported element type %q", a.ElemType())
	}
}

func elements[T any](all []T, err error) (func(i int) any, error) {
	return func(i int) any { return all[i] }, err
}

// maxAnyTypeArrayDepth bounds how many levels of nested ArrayOfAnyType a
// decode will follow before failing cleanly. Without it, decodeAnyTypeArray
// recurses back into ValueElement's own decode logic once per nesting level with
// no bound, so a small but deeply-nested adversarial document could drive
// stack usage proportional to attacker-chosen depth. An implementation
// policy default (not spec-mandated), chosen generously above anything a
// legitimate OPC XML-DA message would plausibly nest.
const maxAnyTypeArrayDepth = 64

// UnmarshalXML implements xml.Unmarshaler. It does not fail on the xsi:type
// of a vendor — see ADR-003 — but on one in the namespace of XML Schema or of
// OPC XML-DA that is not defined there (see CheckEncodable). It never panics on
// malformed input; all failures are returned as errors.
//
// Whatever it returns, it leaves the decoder positioned immediately after
// start's matching end tag. That invariant is what lets a caller treat a
// rejected <Value> as one item's own condition (ItemValue.DecodeErr,
// mapped to a per-item E_BADTYPE) and carry on decoding the items after
// it, instead of the whole request having to be abandoned because the
// token stream is no longer where the caller thinks it is.
func (v *ValueElement) UnmarshalXML(d *xml.Decoder, start xml.StartElement) error {
	return v.unmarshalXML(d, start, 0)
}

// unmarshalXML is UnmarshalXML's real implementation, plus the depth
// counter threaded through ArrayOfAnyType recursion (see
// maxAnyTypeArrayDepth) that xml.Unmarshaler's fixed method signature has
// no room for.
//
// It enforces the always-consumed invariant documented on UnmarshalXML:
// decodeElement reports whether it got as far as this element's end tag,
// and anything that failed before that is finished off with d.Skip().
func (v *ValueElement) unmarshalXML(d *xml.Decoder, start xml.StartElement, depth int) error {
	*v = ValueElement{}
	consumed, err := v.decodeElement(d, start, depth)
	long := len(v.Value.TypeName().Space)
	if v.Value.Type() == xmlda.TypeQName {
		qn, _ := v.Value.QNameValue() // the zero QName if it is nil
		long = max(long, len(qn.Space))
	}
	if long > DefaultMaxNamespaceLength {
		// NewDocument and namesNoURI have looked at it, once for all values.
		valuecheck.AllowLongNamespace(&v.Value)
	}
	if err == nil && depth == 0 {
		// Whatever is accepted here may be stored and sent to other
		// clients, so it has to be possible to send it.
		if err = v.Value.CheckEncodable(); err != nil {
			v.Value = xmlda.Value{}
		}
	}
	if err != nil && !consumed {
		if skipErr := d.Skip(); skipErr != nil {
			return errors.Join(err, skipErr)
		}
	}
	return err
}

// isNilled reports whether an element with these attributes has
// xsi:nil="true". The error is for one that says neither yes nor no. A blank
// attribute is a missing one (§3.1.2 p.28).
func isNilled(attrs []xml.Attr) (bool, error) {
	v, _ := attrValue(attrs, xml.Name{Space: XSINamespace, Local: "nil"})
	if lexical.Collapse(v) == "" {
		return false, nil
	}
	v, err := inboundLiteral(xmlda.TypeBoolean, v)
	if err != nil {
		return false, fmt.Errorf("xmlda: xsi:nil: %w", err)
	}
	return v == "true" || v == "1", nil
}

// errNilContent is the error for an element that has both xsi:nil="true" and a
// value. Which of the two is meant is not for this package to decide.
var errNilContent = errors.New("xmlda: an element with xsi:nil has content")

// textContent reads the rest of an element of a simple type, whose start tag
// has been read, up to and including its end tag, also if there is an error.
//
// The text is all that such an element can have. Comments, processing
// instructions and CDATA sections do not change it: 1<!-- -->2 is 12, as it is
// for every parser (XML 1.0 §2.4, §2.5; XML Information Set §2.6). A child
// element is no part of the text but would be an error of the value (XML
// Schema Part 1 §3.3.4), so 1<a>5</a>2 must not be taken for 12. Neither is a
// markup declaration, which the decoder accepts anywhere.
func textContent(d *xml.Decoder) (string, error) {
	var text []byte
	var bad error
	for {
		tok, err := d.Token()
		if err != nil {
			return "", err
		}
		switch t := tok.(type) {
		case xml.CharData:
			text = append(text, t...)
		case xml.StartElement:
			bad = fmt.Errorf("xmlda: element %s in a value that can only be text", xmlda.QName{Space: t.Name.Space, Local: t.Name.Local})
			if err := d.Skip(); err != nil {
				return "", errors.Join(bad, err)
			}
		case xml.Directive:
			bad = errDirective
		case xml.EndElement:
			return string(text), bad
		}
	}
}

var errDirective = errors.New("xmlda: a markup declaration in a value")

// noContent is textContent for an element that must be empty.
func noContent(d *xml.Decoder, reason error) error {
	text, err := textContent(d)
	if err == nil && lexical.Collapse(text) != "" {
		err = reason
	}
	return err
}

// decodeElement decodes start into v, reporting whether start's element
// was fully consumed from d (which, on the error paths, is what tells
// unmarshalXML whether it still has to skip the remainder).
func (v *ValueElement) decodeElement(d *xml.Decoder, start xml.StartElement, depth int) (consumed bool, err error) {
	if depth > maxAnyTypeArrayDepth {
		return false, fmt.Errorf("xmlda: ArrayOfAnyType nesting exceeds the maximum depth of %d", maxAnyTypeArrayDepth)
	}
	isNil, err := isNilled(start.Attr)
	if err != nil {
		return false, err
	}

	rawType, ok := attrValue(start.Attr, xml.Name{Space: XSINamespace, Local: "type"})
	if !ok {
		// A nilled element needs no xsi:type: the schema declares
		// ArrayOfAnyType's and ArrayOfString's elements nillable="true",
		// and <anyType xsi:nil="true"/> is the shape a peer sends for a
		// missing element of unknown type. Rejecting it cost the item
		// E_BADTYPE and discarded the entire array value around it.
		// xsd:anyType is the honest declared type here — it is what the
		// schema says the element is — and IsNil() reports the absence.
		if isNil {
			v.Value = xmlda.NewNil(untyped)
			return true, noContent(d, errNilContent)
		}
		return false, fmt.Errorf("xmlda: <%s> is missing a required xsi:type attribute", start.Name.Local)
	}
	tn, err := resolveQNameIn(d, start.Attr, rawType)
	if err != nil {
		return false, err
	}

	// A nil value of the type says what values of it are.
	empty := xmlda.NewNil(tn)
	if isNil {
		v.Value = empty
		return true, noContent(d, errNilContent)
	}

	switch empty.Kind() {
	case xmlda.KindScalar:
		return v.decodeScalar(d, start, empty.Type(), tn)
	case xmlda.KindArray:
		return v.decodeArray(d, empty.Type(), tn, depth)
	case xmlda.KindQuality:
		// Recognized rather than left to decodeUnknown: a quality that
		// round-trips as opaque bytes cannot be inspected by a client,
		// and this is a type the specification defines, not a vendor
		// extension.
		var q QualityElement
		if err := q.UnmarshalXML(d, start); err != nil {
			return true, err
		}
		v.Value = xmlda.NewQualityValue(q.Quality)
		return true, nil
	}
	return v.decodeUnknown(d, start, tn)
}

// decodeScalar always reports consumed=true: textContent reads through the
// element's end tag, unless there is a token-level error, which means the
// document is malformed past this point anyway. Everything that can fail
// afterwards (QName resolution, literal parsing) happens with the element
// already behind us.
func (v *ValueElement) decodeScalar(d *xml.Decoder, start xml.StartElement, st xmlda.ScalarType, tn xmlda.QName) (bool, error) {
	text, err := textContent(d)
	if err != nil {
		return true, fmt.Errorf("xmlda: decoding scalar %s: %w", tn, err)
	}
	if text, err = inboundLiteral(st, text); err != nil {
		return true, err
	}
	if st == xmlda.TypeQName {
		qn, err := resolveQNameIn(d, start.Attr, text)
		if err != nil {
			return true, err
		}
		if len(qn.Space) > DefaultMaxNamespaceLength && namesNoURI(d, start.Attr, text) {
			return true, fmt.Errorf("xmlda: the value is not a possible %s: %s", tn, lexical.NoNamespaceURI)
		}
		v.Value = xmlda.NewQNameValue(qn)
		return true, nil
	}
	var scalar any
	if st != xmlda.TypeDateTime {
		scalar, err = parseScalar(st, text)
	} else {
		// With the timezone, or the lack of one, because a
		// ValueTypeQualifier may yet turn this into an xsd:time or
		// xsd:date, where it matters.
		v.received, err = lexical.ParseDateTimeZone(text)
		scalar = v.received
	}
	if err != nil {
		return true, err
	}
	v.Value, err = scalarValue(st, scalar)
	return true, err
}

func (v *ValueElement) decodeArray(d *xml.Decoder, elemType xmlda.ScalarType, tn xmlda.QName, depth int) (bool, error) {
	var array xmlda.Array
	var err error
	switch elemType {
	case xmlda.TypeAnyType:
		var elems []xmlda.Value
		elems, err = decodeAnyTypeArray(d, depth)
		array = xmlda.NewAnyArray(elems)
	case xmlda.TypeByte:
		array, err = decodeArrayOf(d, tn, elemType, xmlda.NewInt8Array)
	case xmlda.TypeShort:
		array, err = decodeArrayOf(d, tn, elemType, xmlda.NewInt16Array)
	case xmlda.TypeUnsignedShort:
		array, err = decodeArrayOf(d, tn, elemType, xmlda.NewUint16Array)
	case xmlda.TypeInt:
		array, err = decodeArrayOf(d, tn, elemType, xmlda.NewInt32Array)
	case xmlda.TypeUnsignedInt:
		array, err = decodeArrayOf(d, tn, elemType, xmlda.NewUint32Array)
	case xmlda.TypeLong:
		array, err = decodeArrayOf(d, tn, elemType, xmlda.NewInt64Array)
	case xmlda.TypeUnsignedLong:
		array, err = decodeArrayOf(d, tn, elemType, xmlda.NewUint64Array)
	case xmlda.TypeFloat:
		array, err = decodeArrayOf(d, tn, elemType, xmlda.NewFloat32Array)
	case xmlda.TypeDecimal:
		array, err = decodeArrayOf(d, tn, elemType, xmlda.NewDecimalArray)
	case xmlda.TypeDouble:
		array, err = decodeArrayOf(d, tn, elemType, xmlda.NewFloat64Array)
	case xmlda.TypeBoolean:
		array, err = decodeArrayOf(d, tn, elemType, xmlda.NewBoolArray)
	case xmlda.TypeString:
		var elems []*string
		elems, err = decodeScalarArray(d, tn, string(elemType), func(s string) (*string, error) {
			return &s, nil
		})
		array = xmlda.NewNullableStringArray(elems)
	case xmlda.TypeDateTime:
		array, err = decodeArrayOf(d, tn, elemType, xmlda.NewDateTimeArray)
	default:
		return false, fmt.Errorf("xmlda: array %s: unsupported element type %q", tn, elemType)
	}
	if err != nil {
		// A failure inside the element list stopped short of the
		// array's own end tag.
		return false, fmt.Errorf("xmlda: decoding array %s: %w", tn, err)
	}
	v.Value = xmlda.NewArrayValue(array)
	return true, nil
}

// decodeArrayOf decodes the elements of an array of type st, for which
// parseScalar returns a T.
func decodeArrayOf[T any](d *xml.Decoder, tn xmlda.QName, st xmlda.ScalarType, newArray func([]T) xmlda.Array) (xmlda.Array, error) {
	elems, err := decodeScalarArray(d, tn, string(st), func(s string) (T, error) {
		val, err := parseScalar(st, s)
		if err != nil {
			var none T
			return none, err
		}
		return val.(T), nil
	})
	return newArray(elems), err
}

// textInArray is the error for text between the elements of an array, which
// belongs to none of them. Whitespace is no such text.
func textInArray(tok xml.Token) error {
	switch t := tok.(type) {
	case xml.CharData:
		if len(bytes.Trim(t, lexical.Space)) > 0 {
			return errors.New("text between the elements")
		}
	case xml.Directive:
		return errDirective
	}
	return nil
}

// decodeScalarArray reads repeated <wantLocal>text</wantLocal> child
// elements until the array's end element, parsing each via parse. A string
// with xsi:nil becomes T's zero value. The elements of the other arrays cannot
// be nil: ArrayOfString is the only one here for which the schema of the
// specification (Appendix A) has nillable="true".
//
// The element names their type. An xsi:type is redundant, and if it names
// another type, even one derived from it, it is not known as what the client
// meant the value.
func decodeScalarArray[T any](d *xml.Decoder, tn xmlda.QName, wantLocal string, parse func(string) (T, error)) ([]T, error) {
	var out []T
	for {
		tok, err := d.Token()
		if err != nil {
			return nil, fmt.Errorf("array %s: %w", tn, err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if !isElement(t.Name, wantLocal) {
				// Skip the offending child before giving up. Returning
				// with its start tag already consumed left the decoder
				// one element deep inside <Value>, and unmarshalXML's
				// d.Skip() then finished off that CHILD rather than the
				// value — so ItemValue read the value's own </Value> as
				// its own end tag, and the misalignment propagated all
				// the way up to <ItemList>, failing the WHOLE request
				// with a transport-level Client fault. One item's bad
				// array element must cost that item, not the request
				// (docs/limitations.md).
				if skipErr := d.Skip(); skipErr != nil {
					return nil, errors.Join(
						fmt.Errorf("array %s: unexpected child element %s, want %s", tn, xmlda.QName{Space: t.Name.Space, Local: t.Name.Local}, xmlda.QName{Space: xmlda.Namespace, Local: wantLocal}),
						skipErr)
				}
				return nil, fmt.Errorf("array %s: unexpected child element %s, want %s", tn, xmlda.QName{Space: t.Name.Space, Local: t.Name.Local}, xmlda.QName{Space: xmlda.Namespace, Local: wantLocal})
			}
			nilled, nilErr := isNilled(t.Attr)
			attrErr := errors.Join(nilErr, checkElementType(d, t.Attr, wantLocal))
			if nilled {
				err := noContent(d, errNilContent)
				if err == nil && wantLocal != string(xmlda.TypeString) {
					err = errors.New("it is nil, which only strings can be")
				}
				if err = errors.Join(attrErr, err); err != nil {
					return nil, fmt.Errorf("array %s: element %d: %w", tn, len(out), err)
				}
				var null T
				out = append(out, null)
				continue
			}
			text, err := textContent(d)
			if err = errors.Join(attrErr, err); err != nil {
				return nil, fmt.Errorf("array %s: element %d: %w", tn, len(out), err)
			}
			val, err := parse(text)
			if err != nil {
				return nil, fmt.Errorf("array %s: element %d: %w", tn, len(out), err)
			}
			out = append(out, val)
		case xml.EndElement:
			return out, nil
		default:
			if err := textInArray(tok); err != nil {
				return nil, fmt.Errorf("array %s: %w", tn, err)
			}
		}
	}
}

// checkElementType checks the xsi:type of an element of a typed array, if it
// has one.
func checkElementType(d *xml.Decoder, attrs []xml.Attr, want string) error {
	raw, ok := attrValue(attrs, xml.Name{Space: XSINamespace, Local: "type"})
	if !ok {
		return nil
	}
	qn, err := resolveQNameIn(d, attrs, raw)
	if err == nil && qn != (xmlda.QName{Space: xmlda.XSDNamespace, Local: want}) {
		err = fmt.Errorf("it has the type %s", qn)
	}
	return err
}

// decodeAnyTypeArray reads child elements of an ArrayOfAnyType value,
// tolerating any child element local name (the .NET-style convention is
// "anyType", but only each child's own xsi:type actually matters). depth
// is this array's own nesting depth (see maxAnyTypeArrayDepth); each
// element is decoded one level deeper.
func decodeAnyTypeArray(d *xml.Decoder, depth int) ([]xmlda.Value, error) {
	var elems []xmlda.Value
	for {
		tok, err := d.Token()
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if !isOwn(t.Name) {
				err := fmt.Errorf("unexpected child element %s", xmlda.QName{Space: t.Name.Space, Local: t.Name.Local})
				return nil, errors.Join(err, d.Skip())
			}
			var elem ValueElement
			if err := elem.unmarshalXML(d, t, depth+1); err != nil {
				return nil, err
			}
			elems = append(elems, elem.Value)
		default:
			if err := textInArray(tok); err != nil {
				return nil, err
			}
		case xml.EndElement:
			return elems, nil
		}
	}
}

// documentPrefix resolves prefix against the declarations in scope at d's
// position in the document registered for it, if there is one.
func documentPrefix(d *xml.Decoder, prefix string) (string, bool) {
	v, ok := decoderScopes.Load(d)
	if !ok {
		return "", false
	}
	return v.(*prefixScope).table.lookup(prefix, d.InputOffset())
}
