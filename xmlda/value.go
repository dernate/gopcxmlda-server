package xmlda

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"time"

	"github.com/dernate/gopcxmlda-server/internal/lexical"
	"github.com/dernate/gopcxmlda-server/internal/valuecheck"
)

// ScalarType identifies an OPC XML-DA scalar wire type by its xsi:type
// local name (for array types, the type of one element). See
// docs/specification/type-mapping.md for the full XSD-to-Go mapping.
type ScalarType string

// Standard OPC XML-DA / XSD scalar types, per §2.7.1 of the specification.
const (
	TypeString        ScalarType = "string"        // VT_BSTR
	TypeBoolean       ScalarType = "boolean"       // VT_BOOL
	TypeFloat         ScalarType = "float"         // VT_R4
	TypeDouble        ScalarType = "double"        // VT_R8
	TypeDecimal       ScalarType = "decimal"       // VT_CY
	TypeLong          ScalarType = "long"          // VT_I8
	TypeInt           ScalarType = "int"           // VT_I4
	TypeShort         ScalarType = "short"         // VT_I2
	TypeByte          ScalarType = "byte"          // VT_I1
	TypeUnsignedLong  ScalarType = "unsignedLong"  // VT_UI8
	TypeUnsignedInt   ScalarType = "unsignedInt"   // VT_UI4
	TypeUnsignedShort ScalarType = "unsignedShort" // VT_UI2
	TypeUnsignedByte  ScalarType = "unsignedByte"  // VT_UI1
	TypeBase64Binary  ScalarType = "base64Binary"  // byte array
	TypeDateTime      ScalarType = "dateTime"      // VT_DATE
	TypeTime          ScalarType = "time"          // VT_DATE, see OQ-12
	TypeDate          ScalarType = "date"          // VT_DATE, see OQ-12
	TypeDuration      ScalarType = "duration"      // VT_BSTR
	TypeQName         ScalarType = "QName"         // no Variant equivalent
	TypeAnyType       ScalarType = "anyType"       // array element type only
)

// Kind identifies which shape a Value holds.
type Kind uint8

const (
	// KindScalar is a single scalar value of one ScalarType.
	KindScalar Kind = iota
	// KindArray is an ArrayOf<X> value; see Value.Array.
	KindArray
	// KindUnknown is a value whose xsi:type was not recognized (a vendor
	// or future type). Its exact wire bytes are preserved for round-trip;
	// see ADR-021.
	KindUnknown
	// KindQuality is an OPCQuality-typed value. It is the one complex
	// type the specification puts in a <Value> position: standard item
	// property 3, "Item Quality", has the data type OPCQuality
	// (§3.1.10 p.40). Without it a backend could serve every standard
	// property except that one. See Value.Quality and NewQualityValue.
	KindQuality
)

// String returns a human-readable name for k, used in error messages.
func (k Kind) String() string {
	switch k {
	case KindScalar:
		return "scalar"
	case KindArray:
		return "array"
	case KindUnknown:
		return "unknown"
	case KindQuality:
		return "quality"
	default:
		return "invalid"
	}
}

// ValidDuration reports whether s is a well-formed xsd:duration literal per
// the grammar of XSD Part 2 (§3.2.6.1): an optional sign, a mandatory "P", at
// least one component, in their order, and a "T" if and only if a time
// component follows.
func ValidDuration(s string) bool {
	valuecheck.CountBytes(len(s))
	return lexical.IsDuration(s)
}

// Decimal preserves the exact lexical xsd:decimal wire text. VT_CY (the
// OPC Variant type decimal maps to) is fixed-point with no exact float64
// representation, so Decimal is a validated string, not a float64 — see
// ADR-002.
type Decimal string

// NewDecimal validates s as an xsd:decimal literal and returns it as a
// Decimal. It returns an error if s is not a valid decimal lexical form.
func NewDecimal(s string) (Decimal, error) {
	valuecheck.CountBytes(len(s))
	if !lexical.IsDecimal(s) {
		return "", fmt.Errorf("xmlda: %q is not a valid xsd:decimal literal", lexical.Shortened(s))
	}
	return Decimal(s), nil
}

// NewDecimalFromFloat64 formats f as a Decimal. Callers needing exact
// wire-format fidelity should prefer NewDecimal with the original literal
// text instead, since the float64-to-decimal-text conversion may not
// reproduce the exact digits of a value that originated as decimal text.
//
// It returns an error for NaN and \u00b1Inf: xsd:decimal has no lexical form
// for either (unlike xsd:double, which spells them "NaN"/"INF"), and
// strconv.FormatFloat would otherwise hand back "NaN"/"+Inf" \u2014 text that
// NewDecimal rejects and that nothing downstream revalidates before it
// reaches the wire.
func NewDecimalFromFloat64(f float64) (Decimal, error) {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return "", fmt.Errorf("xmlda: %v has no xsd:decimal lexical representation", f)
	}
	return Decimal(strconv.FormatFloat(f, 'f', -1, 64)), nil
}

// Float64 parses d as a float64, accepting the precision loss inherent in
// that conversion.
func (d Decimal) Float64() (float64, error) {
	f, err := strconv.ParseFloat(string(d), 64)
	if err != nil {
		return 0, fmt.Errorf("xmlda: Decimal %q: %w", lexical.Shortened(string(d)), lexical.ShortenedCause(err))
	}
	return f, nil
}

// String returns the exact decimal literal text.
func (d Decimal) String() string { return string(d) }

// RawValue preserves an unrecognized <Value> element exactly as received:
// its declared xsi:type and its verbatim inner XML bytes. See ADR-021.
type RawValue struct {
	// TypeName is the xsi:type this value declared, resolved to a QName.
	TypeName QName
	// Namespaces are the prefix -> URI bindings the captured content
	// references but does not itself declare, collected from the document
	// it was decoded out of. The prefix "" is there if the content has a
	// name without a prefix that depends on the default namespace around
	// it, and maps to "" if there was none.
	//
	// Without them the round trip is not one: ,innerxml captures the
	// bytes and nothing else, so a <v:inner> whose xmlns:v was declared on
	// an ancestor came back out with the prefix intact and the binding
	// gone. A peer re-reading the value then resolved v against whatever
	// happened to be in scope — usually nothing, making the prefix an
	// unbound one — which is precisely the fidelity KindUnknown exists to
	// provide (ADR-021).
	Namespaces map[string]string
	// InnerXML is the exact captured child content (text and/or nested
	// elements). The server writes its elements, attributes and text back
	// with the names as they are here; comments, processing instructions
	// and directives are not relayed.
	InnerXML []byte
}

// TypeError reports that a Value or Array accessor was called for a type
// it does not actually hold — never a panic.
type TypeError struct {
	// Receiver is which type's accessor failed: "Value" or "Array". Left
	// empty, it defaults to "Value" (the common case).
	Receiver string
	// Op names the accessor that failed, e.g. "Int32" or "Strings".
	Op string
	// Kind is the Value's actual Kind (always KindArray for an
	// Array-sourced error).
	Kind Kind
	// Actual is the Value's (or Array's element) actual ScalarType (zero
	// if Kind is KindUnknown).
	Actual ScalarType
	// TypeName is the actual xsi:type, always populated.
	TypeName QName
	// Nil reports whether the Value was present but declared xsi:nil.
	// Never set for an Array-sourced error.
	Nil bool
}

// Error implements the error interface.
func (e *TypeError) Error() string {
	receiver := e.Receiver
	if receiver == "" {
		receiver = "Value"
	}
	if e.Nil {
		return fmt.Sprintf("xmlda: %s.%s: value is xsi:nil (declared type %s)", receiver, e.Op, e.TypeName)
	}
	if receiver == "Array" {
		return fmt.Sprintf("xmlda: Array.%s: array has element type %s, not the requested type", e.Op, e.Actual)
	}
	switch e.Kind {
	case KindUnknown:
		return fmt.Sprintf("xmlda: Value.%s: value has unrecognized type %s", e.Op, e.TypeName)
	case KindQuality:
		return fmt.Sprintf("xmlda: Value.%s: value is a quality (%s), not the requested type", e.Op, e.TypeName)
	case KindArray:
		return fmt.Sprintf("xmlda: Value.%s: value is an array of %s, not the requested scalar type", e.Op, e.Actual)
	default:
		return fmt.Sprintf("xmlda: Value.%s: value has scalar type %s, not the requested type", e.Op, e.Actual)
	}
}

// Value is the generic container for every OPC XML-DA <Value> element
// (of an item, a property, an array element of any type).
//
// The zero Value is not a usable value and is never produced by the
// constructors in this file or by decoding. Because KindScalar is Kind's
// own zero, it reports Kind() == KindScalar with an empty Type(), which
// IsUnknown() does not flag — so a zero Value cannot be detected by
// inspecting it, only by knowing it was never constructed. Marshaling one
// fails, as CheckEncodable reports beforehand, rather than
// emitting a typeless element; that error is a signal that some code path
// passed along a Value it never built. Use NewNil to represent an
// explicit xsi:nil value of a known declared type, which is the correct
// way to express "no value" on the wire.
//
// Only the server writes the form that a value has in a message. To
// encoding/xml a Value is a structure without exported fields, so that
// xml.Marshal(value) returns an empty element, and no error.
type Value struct {
	kind     Kind
	typ      ScalarType
	typeName QName
	isNil    bool
	scalar   any
	array    Array
	raw      RawValue
	// longNamespaceOK says that v was decoded with a namespace name of more
	// than 1024 bytes (wire.DefaultMaxNamespaceLength), as its type or in its
	// content. It is possible text then: encoding/xml refuses characters that
	// XML does not have, also as references. Nor is it anything but a URI; see
	// prefixBinding.noURI in package wire. All
	// values of a request can share one name of megabytes, and reading it for
	// each of them took minutes.
	longNamespaceOK bool
	// checked is set once the value has passed CheckEncodable on its way into a
	// reply; see checkOnce.
	checked bool
}

// Kind reports which shape v holds.
func (v Value) Kind() Kind { return v.kind }

// Type returns v's ScalarType (the element type, if v is an array). It is
// the zero ScalarType if v.Kind() is KindUnknown.
func (v Value) Type() ScalarType { return v.typ }

// TypeName returns v's exact xsi:type, resolved to a QName. It is always
// populated, for every Kind.
func (v Value) TypeName() QName { return v.typeName }

// IsNil reports whether v is present on the wire but declared xsi:nil
// (REQ-READ-005: e.g. a write-only item read back).
func (v Value) IsNil() bool { return v.isNil }

// IsUnknown reports whether v.Kind() is KindUnknown.
func (v Value) IsUnknown() bool { return v.kind == KindUnknown }

// IsValid reports whether v was actually constructed — that is, whether
// it has a declared type. It is false for
// exactly one thing: the zero Value, which no constructor and no decode
// ever produces (see Value's doc comment).
//
// It does not mean that v can be marshaled; CheckEncodable answers that.
// Callers accepting a Value across the backend boundary should check it
// before putting one on the wire. A zero Value reaching the encoder fails
// the whole encode, which the server can only report as a
// whole-operation E_FAIL — turning one backend slip (a Property whose
// ResultID says "no value available", with Value left at its zero) into a
// discarded response for every other item in the same request.
func (v Value) IsValid() bool { return !v.typeName.IsZero() }

// UnmarshalText always returns an error and leaves v as it is: a Value cannot
// be decoded from text, from XML or from JSON. The form that a value has in a
// message is read by the server alone, and the values of a request reach a
// backend already decoded. Make a value with a constructor, such as NewString
// or NewInt32.
//
// The method is there so that decoding into a Value does not end in an empty
// one without an error. encoding/xml passes its error on. encoding/json does so
// for a string and has an error of its own for every other JSON value but null,
// which by its rules changes nothing and is no error. An XML field tagged
// ",innerxml" does not call the method either and stays empty.
//
// Go promotes the method to a struct that embeds a Value, which therefore
// cannot be decoded from XML or JSON as a whole, its other fields included.
// Give the Value a field name instead.
func (v *Value) UnmarshalText([]byte) error {
	return errors.New("xmlda: a Value cannot be decoded from text, XML or JSON; " +
		"only the server reads messages; make a Value with a constructor such as NewString")
}

// Equal reports whether v and other represent the same value: same Kind,
// same declared type, same nil-ness, and equal content (using
// time.Time.Equal for time-typed scalars/arrays rather than ==, since a
// caller-constructed time.Time may carry a monotonic reading that would
// otherwise make two logically-equal times compare unequal). This is the
// only supported way to compare two Values — their fields are
// unexported specifically so callers cannot depend on their internal
// representation, only on typed accessors and this method.
//
// Two values of a type this package does not know are equal if their content
// has the same bytes and the prefixes of the names in it stand for the same
// namespaces. The same content written with another prefix is therefore a
// different value. What a prefix within text stands for is not compared: only
// the vendor's type tells that it is one, and RawValue does not record it.
func (v Value) Equal(other Value) bool { return v.equal(&other) }

// equal is Equal without copying the values, of which an array has many.
func (v *Value) equal(other *Value) bool {
	if v.kind != other.kind || v.typ != other.typ || v.isNil != other.isNil {
		return false
	}
	switch v.kind {
	case KindArray:
		return v.array.equal(&other.array)
	case KindUnknown:
		// The bytes mean the same only with the same namespaces for their
		// prefixes. Namespaces has the bindings the content uses from
		// around it, and no others; its own declarations are in the bytes.
		return v.typeName == other.typeName && bytes.Equal(v.raw.InnerXML, other.raw.InnerXML) &&
			maps.Equal(v.raw.Namespaces, other.raw.Namespaces)
	case KindQuality:
		// Compared through the accessors, not with ==: OPCQuality tells an
		// absent attribute from a present one. The accessors resolve absent
		// to the schema default, which is what makes an explicit
		// QualityField="good" and an omitted one compare equal — as they
		// must, since they mean the same quality.
		a, aok := v.scalar.(OPCQuality)
		b, bok := other.scalar.(OPCQuality)
		if !aok || !bok {
			return false
		}
		return a.QualityField() == b.QualityField() &&
			a.LimitField() == b.LimitField() &&
			a.VendorField() == b.VendorField()
	default: // KindScalar
		return scalarEqual(v.typ, v.scalar, other.scalar)
	}
}

func scalarEqual(t ScalarType, a, b any) bool {
	switch t {
	case TypeBase64Binary:
		ab, aok := a.([]byte)
		bb, bok := b.([]byte)
		return aok == bok && bytes.Equal(ab, bb)
	case TypeDateTime, TypeTime, TypeDate:
		at, aok := a.(time.Time)
		bt, bok := b.(time.Time)
		return aok == bok && valuePart(t, at).Equal(valuePart(t, bt))
	case TypeFloat, TypeDouble:
		// IEEE-754 says NaN != NaN, but the question this function
		// answers is "is this the same value as before", and two
		// consecutive NaN readings from a failed analog input are the
		// same reading. Comparing them with == reported a change on
		// every single poll: every long-poll returned immediately, the
		// buffer filled, DataBufferOverflow was raised, and one broken
		// sensor turned a subscription into a busy loop. The deadband
		// path already treats consecutive NaNs as unchanged
		// (internal/subscription/poll.go's sampleChanged); this is the same rule
		// for the far more common no-deadband path.
		af, aok := numericAsFloat(a)
		bf, bok := numericAsFloat(b)
		if aok && bok && math.IsNaN(af) && math.IsNaN(bf) {
			return true
		}
		return a == b
	default:
		return a == b
	}
}

// valuePart returns t without what a value of the given type does not have,
// the date of a time or the time of day of a date. The caller of NewTime or
// NewDate may have passed any, and so may a peer that transmits the value as
// a dateTime.
func valuePart(typ ScalarType, t time.Time) time.Time {
	year, month, day := t.Date()
	_, offset := t.Zone()
	switch typ {
	case TypeTime:
		// In UTC, so that times are equal that differ in the timezone only,
		// even if one of them is on the day before there.
		u := t.UTC()
		return time.Date(1, 1, 1, u.Hour(), u.Minute(), u.Second(), u.Nanosecond(), time.UTC)
	case TypeDate:
		return time.Date(year, month, day, 0, 0, 0, 0, time.UTC).Add(-time.Duration(offset) * time.Second)
	}
	return t
}

// numericAsFloat reports a's float value for the two floating-point
// scalar representations, so scalarEqual can ask about NaN without
// duplicating the type switch.
func numericAsFloat(a any) (float64, bool) {
	switch v := a.(type) {
	case float32:
		return float64(v), true
	case float64:
		return v, true
	default:
		return 0, false
	}
}

// equal compares two Arrays. The same rules apply to the elements as to a value
// of their type: times by time.Time.Equal, NaN equals NaN, and the elements of
// an ArrayOfAnyType by Value.Equal.
//
// The subscription engine asks at every poll, for each item, and the elements
// can be many. So nothing is copied, and nothing is looked at if both have the
// same elements in memory, as if a backend returns a value it keeps.
func (a *Array) equal(other *Array) bool {
	n := a.Len()
	if a.elemType != other.elemType || n != other.Len() {
		return false
	}
	if n == 0 || a.first() == other.first() {
		return true
	}
	if f := valuecheck.Compared.Load(); f != nil {
		(*f)(n)
	}
	switch av := a.data.(type) {
	case []Value:
		bv, ok := other.data.([]Value)
		if !ok {
			return false
		}
		for i := range av {
			if !av[i].equal(&bv[i]) {
				return false
			}
		}
		return true
	case []*string:
		return equalElements(av, other.data, func(a, b *string) bool { return a == b || a != nil && b != nil && *a == *b })
	case []time.Time:
		return equalElements(av, other.data, time.Time.Equal)
	case []float32:
		return equalElements(av, other.data, equalOrBothNaN[float32])
	case []float64:
		return equalElements(av, other.data, equalOrBothNaN[float64])
	case []string:
		return sameElements(av, other.data)
	case []Decimal:
		return sameElements(av, other.data)
	case []bool:
		return sameElements(av, other.data)
	case []int8:
		return sameElements(av, other.data)
	case []int16:
		return sameElements(av, other.data)
	case []uint16:
		return sameElements(av, other.data)
	case []int32:
		return sameElements(av, other.data)
	case []uint32:
		return sameElements(av, other.data)
	case []int64:
		return sameElements(av, other.data)
	case []uint64:
		return sameElements(av, other.data)
	}
	return false
}

func equalElements[E any](a []E, other any, equal func(a, b E) bool) bool {
	b, ok := other.([]E)
	return ok && slices.EqualFunc(a, b, equal)
}

func sameElements[E comparable](a []E, other any) bool {
	b, ok := other.([]E)
	return ok && slices.Equal(a, b)
}

// first returns a pointer to the first element, nil if there is none. Two arrays
// for which it is the same have the same elements: a slice is made for one array
// and is never cut (see checked.go).
func (a *Array) first() any {
	if a.Len() == 0 {
		return nil
	}
	switch d := a.data.(type) {
	case []int8:
		return &d[0]
	case []int16:
		return &d[0]
	case []uint16:
		return &d[0]
	case []int32:
		return &d[0]
	case []uint32:
		return &d[0]
	case []int64:
		return &d[0]
	case []uint64:
		return &d[0]
	case []float32:
		return &d[0]
	case []Decimal:
		return &d[0]
	case []float64:
		return &d[0]
	case []bool:
		return &d[0]
	case []string:
		return &d[0]
	case []*string:
		return &d[0]
	case []time.Time:
		return &d[0]
	case []Value:
		return &d[0]
	}
	return nil
}

func equalOrBothNaN[F float32 | float64](a, b F) bool {
	return a == b || (a != a && b != b)
}

// NewNil returns the Value that says that there is none, of an item whose data
// type is typeName. Kind() reflects what
// typeName actually denotes (array, scalar, or unrecognized), matching
// the xsi:nil decode path (decodeNilKind) — a nil ArrayOf<X>-typed value
// must still report KindArray, not be silently flattened to KindScalar.
//
// If the type is not known, or not to be told, use xsd:anyType:
//
//	xmlda.NewNil(xmlda.QName{Space: xmlda.XSDNamespace, Local: "anyType"})
//
// is what <Value xsi:nil="true"/> without an xsi:type is decoded to.
//
// The server leaves out the Value element of an item or a property whose value
// is nil. The text of the specification asks for an empty one: of a write-only
// item, "The response will provide an empty value element and its type will be
// xsi:nil" (§3.3.2 p.49, §3.4.1 p.52), and likewise "if the server does not
// have a value" at the time of a Subscribe (§3.5.2 p.60). But its schema
// (Appendix B) does not declare Value nillable, so that such a response is
// invalid; it does make Value optional. Where the two disagree, this library
// follows the schema. In an array of xsd:anyType, whose elements are nillable,
// a nil value is written with xsi:nil="true".
//
// So a nil value of good quality is sent as good quality without a Value: the
// schema has no way to say "nil", and the table of what goes with which quality
// (§3.1.5 p.32) has no row for good without a value. A client can tell it from a
// value only by the missing element. If there is no value because something is
// wrong, say so by the quality or a result code.
// The conformance kit, package backend/backendtest, fails a backend that reads
// a nil value of good quality, or of an uncertain one, for an item of its
// fixture, or sends it in an event: those items are declared to have a value.
//
// A client may write a nil value, although the schema does not allow it
// either: the backend gets it like any other, and it asks for the item to have
// no value. A backend that has no such state answers E_BADTYPE.
func NewNil(typeName QName) Value {
	kind, typ := decodeNilKind(typeName)
	return Value{kind: kind, typ: typ, typeName: typeName, isNil: true}
}

// decodeNilKind resolves typeName to the Kind/ScalarType an xsi:nil value
// declaring it should report, shared by NewNil and the xsi:nil decode
// branch in ValueElement.
func decodeNilKind(typeName QName) (Kind, ScalarType) {
	if typeName == (QName{XSDNamespace, "anyType"}) {
		return KindUnknown, TypeAnyType // as for a nil without a type
	}
	if et, ok := standardType(arrayElemTypesByQName, typeName); ok {
		return KindArray, et
	}
	if st, ok := standardType(scalarTypesByQName, typeName); ok {
		return KindScalar, st
	}
	if typeName == qualityTypeName {
		return KindQuality, ""
	}
	if typeName == anyTypeName {
		return KindUnknown, TypeAnyType
	}
	return KindUnknown, ""
}

// anyTypeName is the type of a value nothing is known about.
var anyTypeName = QName{Space: XSDNamespace, Local: "anyType"}

// qualityTypeName is the xsi:type an OPCQuality-typed Value declares.
var qualityTypeName = QName{Space: Namespace, Local: "OPCQuality"}

// NewQualityValue wraps q as a Value.
//
// OPCQuality is the one complex type the specification puts in a <Value>
// position: standard item property 3, "Item Quality", is declared with
// the data type OPCQuality (§3.1.10 p.40), so a backend serving the
// standard property set needs a way to express one. Every other <Value>
// this protocol carries is an XSD simple type or an ArrayOf<X> of them.
//
//	props = append(props, backend.Property{
//		ID:    xmlda.PropQuality,
//		Value: xmlda.NewQualityValue(sample.Quality),
//	})
//
// Note that this is a property VALUE, unrelated to the quality
// of an item, which is an OPCQuality directly, not a Value wrapping one.
func NewQualityValue(q OPCQuality) Value {
	return Value{kind: KindQuality, typeName: qualityTypeName, scalar: q}
}

// Quality returns v's OPCQuality, or a *TypeError if v does not hold one.
func (v Value) Quality() (OPCQuality, error) {
	if v.isNil || v.kind != KindQuality {
		return OPCQuality{}, &TypeError{
			Op: "Quality", Kind: v.kind, Actual: v.typ, TypeName: v.typeName, Nil: v.isNil,
		}
	}
	q, ok := v.scalar.(OPCQuality)
	if !ok {
		return OPCQuality{}, &TypeError{
			Op: "Quality", Kind: v.kind, Actual: v.typ, TypeName: v.typeName,
		}
	}
	return q, nil
}

// NewArrayValue wraps a as a Value, the way the NewX constructors below
// wrap a scalar. It is how a backend returns an array-typed item: the
// NewXArray constructors (NewFloat64Array, NewStringArray, ...) build an
// Array, but backend.ItemSample.Value — and every other place a value
// crosses the public API — takes a Value, and Value's fields are
// unexported by design.
//
// The ArrayOf<X> xsi:type is already carried by a (set by whichever
// NewXArray built it), so nothing needs to be named twice:
//
//	sample.Value = xmlda.NewArrayValue(xmlda.NewFloat64Array([]float64{1.5, 2.5}))
//	// → <Value xsi:type="opc:ArrayOfDouble"><double>1.5</double>…</Value>
//
// The zero Array (never built by a constructor) has no declared type and
// yields a Value that fails to marshal, exactly as the zero Value does —
// see Value's own doc comment.
//
// There is deliberately no NewUint8Array: a byte array is base64Binary on
// the wire, not an ArrayOf<X> (the schema defines no ArrayOfUnsignedByte),
// so use NewBytes for one.
func NewArrayValue(a Array) Value {
	return Value{kind: KindArray, typ: a.elemType, typeName: a.typeName, array: a}
}

// NewString returns a scalar Value of XSD type string.
func NewString(s string) Value {
	return Value{kind: KindScalar, typ: TypeString, typeName: QName{XSDNamespace, "string"}, scalar: s}
}

// NewBool returns a scalar Value of XSD type boolean.
func NewBool(b bool) Value {
	return Value{kind: KindScalar, typ: TypeBoolean, typeName: QName{XSDNamespace, "boolean"}, scalar: b}
}

// NewFloat32 returns a scalar Value of XSD type float.
func NewFloat32(f float32) Value {
	return Value{kind: KindScalar, typ: TypeFloat, typeName: QName{XSDNamespace, "float"}, scalar: f}
}

// NewFloat64 returns a scalar Value of XSD type double.
func NewFloat64(f float64) Value {
	return Value{kind: KindScalar, typ: TypeDouble, typeName: QName{XSDNamespace, "double"}, scalar: f}
}

// NewDecimalValue returns a scalar Value of XSD type decimal.
func NewDecimalValue(d Decimal) Value {
	return Value{kind: KindScalar, typ: TypeDecimal, typeName: QName{XSDNamespace, "decimal"}, scalar: d}
}

// NewInt64 returns a scalar Value of XSD type long.
func NewInt64(i int64) Value {
	return Value{kind: KindScalar, typ: TypeLong, typeName: QName{XSDNamespace, "long"}, scalar: i}
}

// NewInt32 returns a scalar Value of XSD type int.
func NewInt32(i int32) Value {
	return Value{kind: KindScalar, typ: TypeInt, typeName: QName{XSDNamespace, "int"}, scalar: i}
}

// NewInt16 returns a scalar Value of XSD type short.
func NewInt16(i int16) Value {
	return Value{kind: KindScalar, typ: TypeShort, typeName: QName{XSDNamespace, "short"}, scalar: i}
}

// NewInt8 returns a scalar Value of XSD type byte (signed).
func NewInt8(i int8) Value {
	return Value{kind: KindScalar, typ: TypeByte, typeName: QName{XSDNamespace, "byte"}, scalar: i}
}

// NewUint64 returns a scalar Value of XSD type unsignedLong.
func NewUint64(u uint64) Value {
	return Value{kind: KindScalar, typ: TypeUnsignedLong, typeName: QName{XSDNamespace, "unsignedLong"}, scalar: u}
}

// NewUint32 returns a scalar Value of XSD type unsignedInt.
func NewUint32(u uint32) Value {
	return Value{kind: KindScalar, typ: TypeUnsignedInt, typeName: QName{XSDNamespace, "unsignedInt"}, scalar: u}
}

// NewUint16 returns a scalar Value of XSD type unsignedShort.
func NewUint16(u uint16) Value {
	return Value{kind: KindScalar, typ: TypeUnsignedShort, typeName: QName{XSDNamespace, "unsignedShort"}, scalar: u}
}

// NewUint8 returns a scalar Value of XSD type unsignedByte.
func NewUint8(u uint8) Value {
	return Value{kind: KindScalar, typ: TypeUnsignedByte, typeName: QName{XSDNamespace, "unsignedByte"}, scalar: u}
}

// NewBytes returns a scalar Value of XSD type base64Binary. b is copied.
// A nil b and a non-nil empty b are preserved as distinct:
// append(nil-dst, empty-src...) always yields nil in Go, so copying b's nil-ness must be done
// explicitly rather than via a single unconditional append.
func NewBytes(b []byte) Value {
	var cp []byte
	if b != nil {
		cp = append([]byte{}, b...)
	}
	return Value{kind: KindScalar, typ: TypeBase64Binary, typeName: QName{XSDNamespace, "base64Binary"}, scalar: cp}
}

// NewDateTime returns a scalar Value of XSD type dateTime.
func NewDateTime(t time.Time) Value {
	return Value{kind: KindScalar, typ: TypeDateTime, typeName: QName{XSDNamespace, "dateTime"}, scalar: t}
}

// NewTime returns a scalar Value of XSD type time. It is written with t's
// timezone, or without one if t is in NoTimezone; its date is ignored. An
// ItemValue transmits it as a dateTime with a ValueTypeQualifier, see
// docs/specification/open-questions.md OQ-12.
func NewTime(t time.Time) Value {
	return Value{kind: KindScalar, typ: TypeTime, typeName: QName{XSDNamespace, "time"}, scalar: t}
}

// NewDate returns a scalar Value of XSD type date. It is written with t's
// timezone, or without one if t is in NoTimezone; its time of day is ignored.
// An ItemValue transmits it as a dateTime with a ValueTypeQualifier.
func NewDate(t time.Time) Value {
	return Value{kind: KindScalar, typ: TypeDate, typeName: QName{XSDNamespace, "date"}, scalar: t}
}

// NewDuration returns a scalar Value of XSD type duration with the given
// ISO-8601 duration literal (e.g. "P1D"), or an error if it is none by the
// rules of XML Schema (see ValidDuration).
func NewDuration(iso8601 string) (Value, error) {
	if !ValidDuration(iso8601) {
		return Value{}, fmt.Errorf("xmlda: %q is not a valid xsd:duration literal", lexical.Shortened(iso8601))
	}
	return durationValue(iso8601), nil
}

// durationValue is NewDuration for a literal that has been checked or will be.
func durationValue(literal string) Value {
	return Value{kind: KindScalar, typ: TypeDuration, typeName: QName{XSDNamespace, "duration"}, scalar: literal}
}

// NewQNameValue returns a scalar Value of XSD type QName, wrapping q as
// the value's own payload (distinct from v.TypeName, which remains
// {XSDNamespace, "QName"}).
func NewQNameValue(q QName) Value {
	return Value{kind: KindScalar, typ: TypeQName, typeName: QName{XSDNamespace, "QName"}, scalar: q}
}

// checkScalar returns a *TypeError if v is not a present scalar of type
// want, or nil if the access is valid.
func (v Value) checkScalar(op string, want ScalarType) error {
	if v.isNil {
		return &TypeError{Op: op, Kind: v.kind, Actual: v.typ, TypeName: v.typeName, Nil: true}
	}
	if v.kind != KindScalar || v.typ != want {
		return &TypeError{Op: op, Kind: v.kind, Actual: v.typ, TypeName: v.typeName}
	}
	return nil
}

// StringValue returns v's value as a string, or a *TypeError if v is not a
// scalar string.
func (v Value) StringValue() (string, error) {
	if err := v.checkScalar("StringValue", TypeString); err != nil {
		return "", err
	}
	return v.scalar.(string), nil
}

// Bool returns v's value as a bool, or a *TypeError if v is not a scalar
// boolean.
func (v Value) Bool() (bool, error) {
	if err := v.checkScalar("Bool", TypeBoolean); err != nil {
		return false, err
	}
	return v.scalar.(bool), nil
}

// Float32 returns v's value as a float32, or a *TypeError if v is not a
// scalar float.
func (v Value) Float32() (float32, error) {
	if err := v.checkScalar("Float32", TypeFloat); err != nil {
		return 0, err
	}
	return v.scalar.(float32), nil
}

// Float64 returns v's value as a float64, or a *TypeError if v is not a
// scalar double.
func (v Value) Float64() (float64, error) {
	if err := v.checkScalar("Float64", TypeDouble); err != nil {
		return 0, err
	}
	return v.scalar.(float64), nil
}

// Decimal returns v's value as a Decimal, or a *TypeError if v is not a
// scalar decimal.
func (v Value) Decimal() (Decimal, error) {
	if err := v.checkScalar("Decimal", TypeDecimal); err != nil {
		return "", err
	}
	return v.scalar.(Decimal), nil
}

// Int64 returns v's value as an int64, or a *TypeError if v is not a
// scalar long.
func (v Value) Int64() (int64, error) {
	if err := v.checkScalar("Int64", TypeLong); err != nil {
		return 0, err
	}
	return v.scalar.(int64), nil
}

// Int32 returns v's value as an int32, or a *TypeError if v is not a
// scalar int.
func (v Value) Int32() (int32, error) {
	if err := v.checkScalar("Int32", TypeInt); err != nil {
		return 0, err
	}
	return v.scalar.(int32), nil
}

// Int16 returns v's value as an int16, or a *TypeError if v is not a
// scalar short.
func (v Value) Int16() (int16, error) {
	if err := v.checkScalar("Int16", TypeShort); err != nil {
		return 0, err
	}
	return v.scalar.(int16), nil
}

// Int8 returns v's value as an int8, or a *TypeError if v is not a scalar
// (signed) byte.
func (v Value) Int8() (int8, error) {
	if err := v.checkScalar("Int8", TypeByte); err != nil {
		return 0, err
	}
	return v.scalar.(int8), nil
}

// Uint64 returns v's value as a uint64, or a *TypeError if v is not a
// scalar unsignedLong.
func (v Value) Uint64() (uint64, error) {
	if err := v.checkScalar("Uint64", TypeUnsignedLong); err != nil {
		return 0, err
	}
	return v.scalar.(uint64), nil
}

// Uint32 returns v's value as a uint32, or a *TypeError if v is not a
// scalar unsignedInt.
func (v Value) Uint32() (uint32, error) {
	if err := v.checkScalar("Uint32", TypeUnsignedInt); err != nil {
		return 0, err
	}
	return v.scalar.(uint32), nil
}

// Uint16 returns v's value as a uint16, or a *TypeError if v is not a
// scalar unsignedShort.
func (v Value) Uint16() (uint16, error) {
	if err := v.checkScalar("Uint16", TypeUnsignedShort); err != nil {
		return 0, err
	}
	return v.scalar.(uint16), nil
}

// Uint8 returns v's value as a uint8, or a *TypeError if v is not a
// scalar unsignedByte.
func (v Value) Uint8() (uint8, error) {
	if err := v.checkScalar("Uint8", TypeUnsignedByte); err != nil {
		return 0, err
	}
	return v.scalar.(uint8), nil
}

// NumericAsFloat64 returns v's value converted to float64 if v is a
// present scalar of any numeric ScalarType (the signed/unsigned integer
// widths, float, double, or decimal), or ok=false otherwise (v is an
// array, an unknown-type value, xsi:nil, or a non-numeric scalar type
// such as string/boolean/dateTime). Unlike the individual typed
// accessors, this deliberately loses which exact numeric type v held —
// callers that need that distinction, or need exact-integer precision
// beyond float64's 2^53-exact range (int64/uint64), must use Type() plus
// the specific typed accessor instead, or ConvertTo. Intended for callers that only need an approximate
// numeric comparison, e.g. subscription deadband evaluation.
func (v Value) NumericAsFloat64() (float64, bool) {
	if v.isNil || v.kind != KindScalar {
		return 0, false
	}
	switch v.typ {
	case TypeByte:
		return float64(v.scalar.(int8)), true
	case TypeUnsignedByte:
		return float64(v.scalar.(uint8)), true
	case TypeShort:
		return float64(v.scalar.(int16)), true
	case TypeUnsignedShort:
		return float64(v.scalar.(uint16)), true
	case TypeInt:
		return float64(v.scalar.(int32)), true
	case TypeUnsignedInt:
		return float64(v.scalar.(uint32)), true
	case TypeLong:
		return float64(v.scalar.(int64)), true
	case TypeUnsignedLong:
		return float64(v.scalar.(uint64)), true
	case TypeFloat:
		return float64(v.scalar.(float32)), true
	case TypeDouble:
		return v.scalar.(float64), true
	case TypeDecimal:
		f, err := v.scalar.(Decimal).Float64()
		if err != nil {
			return 0, false
		}
		return f, true
	default:
		return 0, false
	}
}

// Bytes returns v's value as a []byte, or a *TypeError if v is not a
// scalar base64Binary. The returned slice is a copy.
func (v Value) Bytes() ([]byte, error) {
	if err := v.checkScalar("Bytes", TypeBase64Binary); err != nil {
		return nil, err
	}
	b := v.scalar.([]byte)
	if b == nil {
		return nil, nil
	}
	return append([]byte{}, b...), nil
}

// Time returns v's value as a time.Time, or a *TypeError if v is not a
// scalar dateTime, time, or date. A time or date that carries no timezone
// is returned in NoTimezone; a dateTime without one is taken for UTC.
func (v Value) Time() (time.Time, error) {
	if v.isNil {
		return time.Time{}, &TypeError{Op: "Time", Kind: v.kind, Actual: v.typ, TypeName: v.typeName, Nil: true}
	}
	if v.kind != KindScalar || (v.typ != TypeDateTime && v.typ != TypeTime && v.typ != TypeDate) {
		return time.Time{}, &TypeError{Op: "Time", Kind: v.kind, Actual: v.typ, TypeName: v.typeName}
	}
	t := v.scalar.(time.Time)
	if v.typ == TypeDateTime && t.Location() == NoTimezone {
		t = t.UTC()
	}
	return t, nil
}

// Duration returns v's value as an ISO-8601 duration literal, or a
// *TypeError if v is not a scalar duration.
func (v Value) Duration() (string, error) {
	if err := v.checkScalar("Duration", TypeDuration); err != nil {
		return "", err
	}
	return v.scalar.(string), nil
}

// QNameValue returns v's value as a QName, or a *TypeError if v is not a
// scalar QName.
func (v Value) QNameValue() (QName, error) {
	if err := v.checkScalar("QNameValue", TypeQName); err != nil {
		return QName{}, err
	}
	return v.scalar.(QName), nil
}

// Array returns v as an Array, or a *TypeError if v is not an array.
func (v Value) Array() (Array, error) {
	if v.isNil {
		return Array{}, &TypeError{Op: "Array", Kind: v.kind, Actual: v.typ, TypeName: v.typeName, Nil: true}
	}
	if v.kind != KindArray {
		return Array{}, &TypeError{Op: "Array", Kind: v.kind, Actual: v.typ, TypeName: v.typeName}
	}
	return v.array, nil
}

// Raw returns a copy of v's captured raw content, or a *TypeError if v.Kind()
// is not KindUnknown.
func (v Value) Raw() (RawValue, error) {
	if v.kind != KindUnknown {
		return RawValue{}, &TypeError{Op: "Raw", Kind: v.kind, Actual: v.typ, TypeName: v.typeName}
	}
	raw := v.raw
	raw.Namespaces, raw.InnerXML = maps.Clone(raw.Namespaces), bytes.Clone(raw.InnerXML)
	return raw, nil
}

// Array is one ArrayOf<X> value: a homogeneous sequence of elements of one
// ScalarType (or, for ArrayOfAnyType, a heterogeneous sequence of
// independently-typed Values). Reachable only through the typed
// constructors/accessors below, so misuse produces a *TypeError instead of
// a panic.
type Array struct {
	elemType ScalarType
	typeName QName
	data     any
}

// The typed accessors below (Int32s, Float64s, Strings, Any, ...) return a
// COPY of the array's storage. That matches the constructors, which copy
// their input, and Value.Bytes and Value.Raw. Handing out the
// internal slice made a Value mutable through an accessor — and in the
// subscription engine one backing array is shared by an item's last
// reported sample, every buffered update referring to it and the encoder
// writing the response, none of which the item lock can protect once a
// slice has escaped.

// ElemType returns the array's element ScalarType.
func (a Array) ElemType() ScalarType { return a.elemType }

// TypeName returns the array's declared ArrayOf<X> xsi:type, resolved to
// a QName.
func (a Array) TypeName() QName { return a.typeName }

// Len returns the number of elements in the array.
func (a Array) Len() int {
	switch d := a.data.(type) {
	case []int8:
		return len(d)
	case []int16:
		return len(d)
	case []uint16:
		return len(d)
	case []int32:
		return len(d)
	case []uint32:
		return len(d)
	case []int64:
		return len(d)
	case []uint64:
		return len(d)
	case []float32:
		return len(d)
	case []Decimal:
		return len(d)
	case []float64:
		return len(d)
	case []bool:
		return len(d)
	case []string:
		return len(d)
	case []*string:
		return len(d)
	case []time.Time:
		return len(d)
	case []Value:
		return len(d)
	default:
		return 0
	}
}

func (a Array) checkElem(op string, want ScalarType) error {
	if a.elemType != want {
		return &TypeError{Receiver: "Array", Op: op, Kind: KindArray, Actual: a.elemType, TypeName: a.typeName}
	}
	return nil
}

// NewInt8Array returns an ArrayOfByte value (signed byte elements).
func NewInt8Array(v []int8) Array {
	return Array{elemType: TypeByte, typeName: QName{Namespace, "ArrayOfByte"}, data: append([]int8(nil), v...)}
}

// NewInt16Array returns an ArrayOfShort value.
func NewInt16Array(v []int16) Array {
	return Array{elemType: TypeShort, typeName: QName{Namespace, "ArrayOfShort"}, data: append([]int16(nil), v...)}
}

// NewUint16Array returns an ArrayOfUnsignedShort value.
func NewUint16Array(v []uint16) Array {
	return Array{elemType: TypeUnsignedShort, typeName: QName{Namespace, "ArrayOfUnsignedShort"}, data: append([]uint16(nil), v...)}
}

// NewInt32Array returns an ArrayOfInt value.
func NewInt32Array(v []int32) Array {
	return Array{elemType: TypeInt, typeName: QName{Namespace, "ArrayOfInt"}, data: append([]int32(nil), v...)}
}

// NewUint32Array returns an ArrayOfUnsignedInt value.
func NewUint32Array(v []uint32) Array {
	return Array{elemType: TypeUnsignedInt, typeName: QName{Namespace, "ArrayOfUnsignedInt"}, data: append([]uint32(nil), v...)}
}

// NewInt64Array returns an ArrayOfLong value.
func NewInt64Array(v []int64) Array {
	return Array{elemType: TypeLong, typeName: QName{Namespace, "ArrayOfLong"}, data: append([]int64(nil), v...)}
}

// NewUint64Array returns an ArrayOfUnsignedLong value.
func NewUint64Array(v []uint64) Array {
	return Array{elemType: TypeUnsignedLong, typeName: QName{Namespace, "ArrayOfUnsignedLong"}, data: append([]uint64(nil), v...)}
}

// NewFloat32Array returns an ArrayOfFloat value.
func NewFloat32Array(v []float32) Array {
	return Array{elemType: TypeFloat, typeName: QName{Namespace, "ArrayOfFloat"}, data: append([]float32(nil), v...)}
}

// NewDecimalArray returns an ArrayOfDecimal value.
func NewDecimalArray(v []Decimal) Array {
	return Array{elemType: TypeDecimal, typeName: QName{Namespace, "ArrayOfDecimal"}, data: append([]Decimal(nil), v...)}
}

// NewFloat64Array returns an ArrayOfDouble value.
func NewFloat64Array(v []float64) Array {
	return Array{elemType: TypeDouble, typeName: QName{Namespace, "ArrayOfDouble"}, data: append([]float64(nil), v...)}
}

// NewBoolArray returns an ArrayOfBoolean value.
func NewBoolArray(v []bool) Array {
	return Array{elemType: TypeBoolean, typeName: QName{Namespace, "ArrayOfBoolean"}, data: append([]bool(nil), v...)}
}

// NewStringArray returns an ArrayOfString value.
func NewStringArray(v []string) Array {
	return Array{elemType: TypeString, typeName: QName{Namespace, "ArrayOfString"}, data: append([]string(nil), v...)}
}

// NewNullableStringArray is NewStringArray for an array in which strings
// may be missing, which is not the same as being empty. A nil pointer
// stands for a missing one and is written with xsi:nil. Of the arrays of
// simple types only this one can have such elements (Appendix B p. 88).
func NewNullableStringArray(v []*string) Array {
	return Array{elemType: TypeString, typeName: QName{Namespace, "ArrayOfString"}, data: stringArrayData(v)}
}

// stringArrayData returns the storage for the strings in v: []string if
// none is missing, so that there is one representation for each array, and
// a []*string of its own otherwise.
func stringArrayData(v []*string) any {
	if !slices.Contains(v, nil) {
		out := make([]string, len(v))
		for i, s := range v {
			out[i] = *s
		}
		return out
	}
	return cloneStrings(v)
}

func cloneStrings(v []*string) []*string {
	out := make([]*string, len(v))
	for i, s := range v {
		if s != nil {
			c := *s
			out[i] = &c
		}
	}
	return out
}

// NewDateTimeArray returns an ArrayOfDateTime value.
func NewDateTimeArray(v []time.Time) Array {
	return Array{elemType: TypeDateTime, typeName: QName{Namespace, "ArrayOfDateTime"}, data: append([]time.Time(nil), v...)}
}

// NewAnyArray returns an ArrayOfAnyType value: a heterogeneous sequence
// where each element is independently typed (and may itself be an array).
// Note: there is deliberately no NewUint8Array/ArrayOfUnsignedByte —
// the specification defines no such array type; unsigned-byte sequences
// are always transmitted as scalar base64Binary (see NewBytes).
func NewAnyArray(v []Value) Array {
	return Array{elemType: TypeAnyType, typeName: QName{Namespace, "ArrayOfAnyType"}, data: append([]Value(nil), v...)}
}

// Int8s returns the array's elements as []int8, or a *TypeError if the
// array's element type is not byte.
func (a Array) Int8s() ([]int8, error) {
	if err := a.checkElem("Int8s", TypeByte); err != nil {
		return nil, err
	}
	return slices.Clone(a.data.([]int8)), nil
}

// Int16s returns the array's elements as []int16, or a *TypeError if the
// array's element type is not short.
func (a Array) Int16s() ([]int16, error) {
	if err := a.checkElem("Int16s", TypeShort); err != nil {
		return nil, err
	}
	return slices.Clone(a.data.([]int16)), nil
}

// Uint16s returns the array's elements as []uint16, or a *TypeError if the
// array's element type is not unsignedShort.
func (a Array) Uint16s() ([]uint16, error) {
	if err := a.checkElem("Uint16s", TypeUnsignedShort); err != nil {
		return nil, err
	}
	return slices.Clone(a.data.([]uint16)), nil
}

// Int32s returns the array's elements as []int32, or a *TypeError if the
// array's element type is not int.
func (a Array) Int32s() ([]int32, error) {
	if err := a.checkElem("Int32s", TypeInt); err != nil {
		return nil, err
	}
	return slices.Clone(a.data.([]int32)), nil
}

// Uint32s returns the array's elements as []uint32, or a *TypeError if the
// array's element type is not unsignedInt.
func (a Array) Uint32s() ([]uint32, error) {
	if err := a.checkElem("Uint32s", TypeUnsignedInt); err != nil {
		return nil, err
	}
	return slices.Clone(a.data.([]uint32)), nil
}

// Int64s returns the array's elements as []int64, or a *TypeError if the
// array's element type is not long.
func (a Array) Int64s() ([]int64, error) {
	if err := a.checkElem("Int64s", TypeLong); err != nil {
		return nil, err
	}
	return slices.Clone(a.data.([]int64)), nil
}

// Uint64s returns the array's elements as []uint64, or a *TypeError if the
// array's element type is not unsignedLong.
func (a Array) Uint64s() ([]uint64, error) {
	if err := a.checkElem("Uint64s", TypeUnsignedLong); err != nil {
		return nil, err
	}
	return slices.Clone(a.data.([]uint64)), nil
}

// Float32s returns the array's elements as []float32, or a *TypeError if
// the array's element type is not float.
func (a Array) Float32s() ([]float32, error) {
	if err := a.checkElem("Float32s", TypeFloat); err != nil {
		return nil, err
	}
	return slices.Clone(a.data.([]float32)), nil
}

// Decimals returns the array's elements as []Decimal, or a *TypeError if
// the array's element type is not decimal.
func (a Array) Decimals() ([]Decimal, error) {
	if err := a.checkElem("Decimals", TypeDecimal); err != nil {
		return nil, err
	}
	return slices.Clone(a.data.([]Decimal)), nil
}

// Float64s returns the array's elements as []float64, or a *TypeError if
// the array's element type is not double.
func (a Array) Float64s() ([]float64, error) {
	if err := a.checkElem("Float64s", TypeDouble); err != nil {
		return nil, err
	}
	return slices.Clone(a.data.([]float64)), nil
}

// Bools returns the array's elements as []bool, or a *TypeError if the
// array's element type is not boolean.
func (a Array) Bools() ([]bool, error) {
	if err := a.checkElem("Bools", TypeBoolean); err != nil {
		return nil, err
	}
	return slices.Clone(a.data.([]bool)), nil
}

// Strings returns the array's elements as []string, or a *TypeError if
// the array's element type is not string. A missing string is "" in it; see
// NullableStrings.
func (a Array) Strings() ([]string, error) {
	if err := a.checkElem("Strings", TypeString); err != nil {
		return nil, err
	}
	nullable, ok := a.data.([]*string)
	if !ok {
		return slices.Clone(a.data.([]string)), nil
	}
	out := make([]string, len(nullable))
	for i, s := range nullable {
		if s != nil {
			out[i] = *s
		}
	}
	return out, nil
}

// NullableStrings is Strings with a nil pointer for each missing string,
// the counterpart of NewNullableStringArray.
func (a Array) NullableStrings() ([]*string, error) {
	if err := a.checkElem("NullableStrings", TypeString); err != nil {
		return nil, err
	}
	if nullable, ok := a.data.([]*string); ok {
		return cloneStrings(nullable), nil
	}
	plain := slices.Clone(a.data.([]string))
	out := make([]*string, len(plain))
	for i := range plain {
		out[i] = &plain[i]
	}
	return out, nil
}

// DateTimes returns the array's elements as []time.Time, or a *TypeError
// if the array's element type is not dateTime.
func (a Array) DateTimes() ([]time.Time, error) {
	if err := a.checkElem("DateTimes", TypeDateTime); err != nil {
		return nil, err
	}
	return slices.Clone(a.data.([]time.Time)), nil
}

// Any returns the array's elements as []Value, or a *TypeError if the
// array's element type is not anyType.
func (a Array) Any() ([]Value, error) {
	if err := a.checkElem("Any", TypeAnyType); err != nil {
		return nil, err
	}
	return slices.Clone(a.data.([]Value)), nil
}

// NumericFloat64s renders a numeric array's elements as float64, or
// reports false for an array whose element type has no numeric reading
// (string, boolean, dateTime, anyType, ...).
//
// It is the array counterpart of Value.NumericAsFloat64, and exists for
// the same caller: the subscription engine's deadband comparison, which
// §3.5.1 requires to apply element-wise to array types ("The entire array
// is returned if any array element exceeds the deadband threshold").
// The conversion is lossy for the widest integer types in the same way
// NumericAsFloat64 is, which is inherent to comparing against a
// percentage.
func (a Array) NumericFloat64s() ([]float64, bool) {
	switch d := a.data.(type) {
	case []int8:
		return asFloats(d), true
	case []int16:
		return asFloats(d), true
	case []uint16:
		return asFloats(d), true
	case []int32:
		return asFloats(d), true
	case []uint32:
		return asFloats(d), true
	case []int64:
		return asFloats(d), true
	case []uint64:
		return asFloats(d), true
	case []float32:
		return asFloats(d), true
	case []float64:
		return asFloats(d), true
	case []Decimal:
		out := make([]float64, len(d))
		for i, e := range d {
			f, err := e.Float64()
			if err != nil {
				return nil, false
			}
			out[i] = f
		}
		return out, true
	}
	if a.Len() > 0 {
		return nil, false
	}
	return []float64{}, true
}

func asFloats[E int8 | int16 | uint16 | int32 | uint32 | int64 | uint64 | float32 | float64](d []E) []float64 {
	out := make([]float64, len(d))
	for i, e := range d {
		out[i] = float64(e)
	}
	return out
}

// NoTimezone is the location of a time.Time that came from an xsd:time or
// xsd:date literal without a timezone. XSD Part 2 §3.2.8 makes the
// timezone optional, and leaving it out says something else than Z does,
// but every time.Time has a location. This one has the offset 0.
//
// NewTime and NewDate write a time in this location without a timezone, so
// a value keeps its meaning on its way through a backend. Use it with
// time.Time.In or time.Date to say that a time of day or a date is not
// tied to any timezone.
//
// Some clients do not cope with that. An item's time or date is transmitted
// as a dateTime (§2.7.1 p.24), which then has no timezone either. XML Schema
// allows it, but there are clients that reject such a dateTime, and with it
// the whole response, all other items included. Values that such clients are
// to read should be given a timezone. Any other location has one.
var NoTimezone = lexical.NoTimezone

// standardType looks qn up in one of the maps below. Doing that directly
// reads all of its namespace name, which a client chooses, for every value.
func standardType(types map[QName]ScalarType, qn QName) (ScalarType, bool) {
	if len(qn.Space) > max(len(XSDNamespace), len(Namespace)) {
		return "", false
	}
	valuecheck.CountSteps(len(qn.Space))
	t, ok := types[qn]
	return t, ok
}

// scalarTypesByQName maps a standard XSD scalar xsi:type QName to its
// ScalarType.
var scalarTypesByQName = map[QName]ScalarType{
	{XSDNamespace, "string"}:        TypeString,
	{XSDNamespace, "boolean"}:       TypeBoolean,
	{XSDNamespace, "float"}:         TypeFloat,
	{XSDNamespace, "double"}:        TypeDouble,
	{XSDNamespace, "decimal"}:       TypeDecimal,
	{XSDNamespace, "long"}:          TypeLong,
	{XSDNamespace, "int"}:           TypeInt,
	{XSDNamespace, "short"}:         TypeShort,
	{XSDNamespace, "byte"}:          TypeByte,
	{XSDNamespace, "unsignedLong"}:  TypeUnsignedLong,
	{XSDNamespace, "unsignedInt"}:   TypeUnsignedInt,
	{XSDNamespace, "unsignedShort"}: TypeUnsignedShort,
	{XSDNamespace, "unsignedByte"}:  TypeUnsignedByte,
	{XSDNamespace, "base64Binary"}:  TypeBase64Binary,
	{XSDNamespace, "dateTime"}:      TypeDateTime,
	{XSDNamespace, "time"}:          TypeTime,
	{XSDNamespace, "date"}:          TypeDate,
	{XSDNamespace, "duration"}:      TypeDuration,
	{XSDNamespace, "QName"}:         TypeQName,
}

// arrayElemTypesByQName maps a standard OPC XML-DA ArrayOf<X> xsi:type
// QName to the ScalarType of its elements. Deliberately absent:
// ArrayOfUnsignedByte — see NewAnyArray's doc comment.
var arrayElemTypesByQName = map[QName]ScalarType{
	{Namespace, "ArrayOfByte"}:          TypeByte,
	{Namespace, "ArrayOfShort"}:         TypeShort,
	{Namespace, "ArrayOfUnsignedShort"}: TypeUnsignedShort,
	{Namespace, "ArrayOfInt"}:           TypeInt,
	{Namespace, "ArrayOfUnsignedInt"}:   TypeUnsignedInt,
	{Namespace, "ArrayOfLong"}:          TypeLong,
	{Namespace, "ArrayOfUnsignedLong"}:  TypeUnsignedLong,
	{Namespace, "ArrayOfFloat"}:         TypeFloat,
	{Namespace, "ArrayOfDecimal"}:       TypeDecimal,
	{Namespace, "ArrayOfDouble"}:        TypeDouble,
	{Namespace, "ArrayOfBoolean"}:       TypeBoolean,
	{Namespace, "ArrayOfString"}:        TypeString,
	{Namespace, "ArrayOfDateTime"}:      TypeDateTime,
	{Namespace, "ArrayOfAnyType"}:       TypeAnyType,
}
