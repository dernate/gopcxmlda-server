package wire

import (
	"encoding/xml"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/xmlda"
)

// marshalValue marshals v with a root element named "Value", matching every
// hand-constructed raw document below.
func marshalValue(t *testing.T, v xmlda.Value) []byte {
	t.Helper()
	out, err := xmlMarshalNamed(t, "Value", ValueElement{Value: v})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return out
}

func unmarshalValue(t *testing.T, doc []byte) xmlda.Value {
	t.Helper()
	var v xmlda.Value
	if err := decodeFragment(doc, into(&v)); err != nil {
		t.Fatalf("Decode: %v\ndoc: %s", err, doc)
	}
	return v
}

func roundTrip(t *testing.T, v xmlda.Value) xmlda.Value {
	t.Helper()
	doc := marshalValue(t, v)
	return unmarshalValue(t, doc)
}

func TestValue_ScalarRoundTrip(t *testing.T) {
	cases := []struct {
		name string
		v    xmlda.Value
	}{
		{"string empty", xmlda.NewString("")},
		{"string", xmlda.NewString("hello <world> & stuff")},
		{"bool true", xmlda.NewBool(true)},
		{"bool false", xmlda.NewBool(false)},
		{"float32 zero", xmlda.NewFloat32(0)},
		{"float32 negative", xmlda.NewFloat32(-4.5)},
		{"float32 max", xmlda.NewFloat32(math.MaxFloat32)},
		{"float32 NaN", xmlda.NewFloat32(float32(math.NaN()))},
		{"float32 +Inf", xmlda.NewFloat32(float32(math.Inf(1)))},
		{"float32 -Inf", xmlda.NewFloat32(float32(math.Inf(-1)))},
		{"float64", xmlda.NewFloat64(4.5)},
		{"float64 NaN", xmlda.NewFloat64(math.NaN())},
		{"float64 +Inf", xmlda.NewFloat64(math.Inf(1))},
		{"float64 -Inf", xmlda.NewFloat64(math.Inf(-1))},
		{"int64 min", xmlda.NewInt64(math.MinInt64)},
		{"int64 max", xmlda.NewInt64(math.MaxInt64)},
		{"int32", xmlda.NewInt32(1234)},
		{"int32 negative", xmlda.NewInt32(-1234)},
		{"int32 min", xmlda.NewInt32(math.MinInt32)},
		{"int32 max", xmlda.NewInt32(math.MaxInt32)},
		{"int16 min", xmlda.NewInt16(math.MinInt16)},
		{"int16 max", xmlda.NewInt16(math.MaxInt16)},
		{"int8 min (byte)", xmlda.NewInt8(math.MinInt8)},
		{"int8 max (byte)", xmlda.NewInt8(math.MaxInt8)},
		{"uint64 max", xmlda.NewUint64(math.MaxUint64)},
		{"uint32 max", xmlda.NewUint32(math.MaxUint32)},
		{"uint16 max", xmlda.NewUint16(math.MaxUint16)},
		{"uint8 zero (unsignedByte)", xmlda.NewUint8(0)},
		{"uint8 max (unsignedByte)", xmlda.NewUint8(math.MaxUint8)},
		{"bytes empty", xmlda.NewBytes([]byte{})},
		{"bytes", xmlda.NewBytes([]byte{0x00, 0x01, 0xFF, 0xAB})},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := roundTrip(t, tc.v)
			assertValueEqual(t, tc.v, got)
		})
	}
}

func TestValue_ByteWidthSymmetry(t *testing.T) {
	// The reference client (gopcxmlda_only_for_reference_dont_add) decodes
	// byte/unsignedByte into 16-bit Go types but infers 8-bit types on
	// write, an asymmetry bug this library must not repeat (ADR-002).
	// Verify byte and unsignedByte round-trip through exactly int8/uint8,
	// with no width change in either direction.
	b := xmlda.NewInt8(-100)
	got := roundTrip(t, b)
	i8, err := got.Int8()
	if err != nil {
		t.Fatalf("Int8: %v", err)
	}
	if i8 != -100 {
		t.Fatalf("got %d, want -100", i8)
	}
	if _, err := got.Int16(); err == nil {
		t.Fatalf("expected Int16() to fail for a byte-typed value")
	}

	ub := xmlda.NewUint8(200)
	got2 := roundTrip(t, ub)
	u8, err := got2.Uint8()
	if err != nil {
		t.Fatalf("Uint8: %v", err)
	}
	if u8 != 200 {
		t.Fatalf("got %d, want 200", u8)
	}
	if _, err := got2.Uint16(); err == nil {
		t.Fatalf("expected Uint16() to fail for an unsignedByte-typed value")
	}
}

func TestValue_DecimalRoundTrip(t *testing.T) {
	d, err := xmlda.NewDecimal("123.4500")
	if err != nil {
		t.Fatalf("NewDecimal: %v", err)
	}
	got := roundTrip(t, xmlda.NewDecimalValue(d))
	gotD, err := got.Decimal()
	if err != nil {
		t.Fatalf("Decimal: %v", err)
	}
	if gotD.String() != "123.4500" {
		t.Fatalf("got %q, want %q (exact lexical form must survive)", gotD.String(), "123.4500")
	}
}

func TestValue_DateTimeRoundTrip(t *testing.T) {
	// Matches the real fixture's timestamp format: explicit UTC offset,
	// millisecond fraction. testdata/responses/subscribe_680.response.xml
	ref, err := time.Parse(time.RFC3339Nano, "2019-09-23T16:01:50.576+00:00")
	if err != nil {
		t.Fatalf("parsing reference time: %v", err)
	}
	got := roundTrip(t, xmlda.NewDateTime(ref))
	gotT, err := got.Time()
	if err != nil {
		t.Fatalf("Time: %v", err)
	}
	if !gotT.Equal(ref) {
		t.Fatalf("got %v, want %v", gotT, ref)
	}
}

func TestValue_TimeAndDateRoundTrip(t *testing.T) {
	// xsd:time and xsd:date each carry only one of the two components —
	// the wire literal never carries the other (REQ-... see value.go's
	// formatScalar), so round-tripping a time.Time with both set must
	// correctly *drop* whichever component the declared type doesn't
	// carry on the wire, not silently preserve it.
	ref := time.Date(2024, 3, 15, 13, 45, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		v    xmlda.Value
		want time.Time
	}{
		{"time", xmlda.NewTime(ref), time.Date(0, 1, 1, 13, 45, 0, 0, time.UTC)},
		{"date", xmlda.NewDate(ref), time.Date(2024, 3, 15, 0, 0, 0, 0, time.UTC)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := roundTrip(t, tc.v)
			if got.Type() != tc.v.Type() {
				t.Fatalf("got type %s, want %s", got.Type(), tc.v.Type())
			}
			gotT, err := got.Time()
			if err != nil {
				t.Fatalf("Time: %v", err)
			}
			if !gotT.Equal(tc.want) {
				t.Fatalf("got %v, want %v", gotT, tc.want)
			}
		})
	}
}

// TestValue_TimeAndDate_ExternalLexicalForms decodes standalone xsd:time/
// xsd:date literals in every legal XSD lexical shape, not just this
// library's own (now-corrected) encoder output — the gap that let a
// prior bug (accepting only full dateTime-shaped strings) go unnoticed,
// since every other test only round-trips through this library's own
// encoder.
func TestValue_TimeAndDate_ExternalLexicalForms(t *testing.T) {
	cases := []struct {
		typ  xmlda.ScalarType
		text string
		want time.Time
	}{
		{xmlda.TypeTime, "13:45:00", time.Date(0, 1, 1, 13, 45, 0, 0, time.UTC)},
		{xmlda.TypeTime, "13:45:00.576", time.Date(0, 1, 1, 13, 45, 0, 576000000, time.UTC)},
		{xmlda.TypeTime, "13:45:00Z", time.Date(0, 1, 1, 13, 45, 0, 0, time.UTC)},
		{xmlda.TypeTime, "13:45:00+00:00", time.Date(0, 1, 1, 13, 45, 0, 0, time.UTC)},
		{xmlda.TypeDate, "2019-09-23", time.Date(2019, 9, 23, 0, 0, 0, 0, time.UTC)},
		{xmlda.TypeDate, "2019-09-23Z", time.Date(2019, 9, 23, 0, 0, 0, 0, time.UTC)},
		{xmlda.TypeDate, "2019-09-23+01:00", time.Date(2019, 9, 23, 0, 0, 0, 0, time.FixedZone("", 3600))},
	}
	for _, tc := range cases {
		t.Run(string(tc.typ)+"/"+tc.text, func(t *testing.T) {
			got, err := parseScalar(tc.typ, tc.text)
			if err != nil {
				t.Fatalf("parseScalar(%s, %q): %v", tc.typ, tc.text, err)
			}
			gotT, ok := got.(time.Time)
			if !ok {
				t.Fatalf("parseScalar(%s, %q) returned %T, want time.Time", tc.typ, tc.text, got)
			}
			if !gotT.Equal(tc.want) {
				t.Fatalf("parseScalar(%s, %q) = %v, want %v", tc.typ, tc.text, gotT, tc.want)
			}
		})
	}
}

func TestValue_DurationRoundTrip(t *testing.T) {
	got := roundTrip(t, duration("P1D"))
	d, err := got.Duration()
	if err != nil {
		t.Fatalf("Duration: %v", err)
	}
	if d != "P1D" {
		t.Fatalf("got %q, want %q", d, "P1D")
	}
}

func TestValue_QNameRoundTrip(t *testing.T) {
	cases := []xmlda.QName{
		{Space: xmlda.Namespace, Local: "SomeType"},
		{Space: xmlda.XSDNamespace, Local: "int"},
		{Local: "NoNamespace"},
	}
	for _, qn := range cases {
		got := roundTrip(t, xmlda.NewQNameValue(qn))
		gotQN, err := got.QNameValue()
		if err != nil {
			t.Fatalf("QNameValue: %v", err)
		}
		if gotQN != qn {
			t.Fatalf("got %+v, want %+v", gotQN, qn)
		}
	}
}

func TestValue_Nil(t *testing.T) {
	v := xmlda.NewNil(xmlda.QName{Space: xmlda.XSDNamespace, Local: "int"})
	got := roundTrip(t, v)
	if !got.IsNil() {
		t.Fatalf("expected IsNil() true")
	}
	if got.TypeName() != v.TypeName() {
		t.Fatalf("got type %+v, want %+v", got.TypeName(), v.TypeName())
	}
	if _, err := got.Int32(); err == nil {
		t.Fatalf("expected typed accessor to fail on a nil value")
	} else if te := (*xmlda.TypeError)(nil); !errors.As(err, &te) || !te.Nil {
		t.Fatalf("expected *TypeError with Nil=true, got %v (%T)", err, err)
	}
}

func TestValue_UnknownTypePassthrough(t *testing.T) {
	// A vendor-specific type this library has never heard of must not
	// crash decoding, and must round-trip unmodified (ADR-003).
	doc := []byte(`<Value xmlns:vendor="http://example.com/vendor" xsi:type="vendor:WeirdThing" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance"><a>1</a><b>2</b></Value>`)
	v := unmarshalValue(t, doc)
	if !v.IsUnknown() {
		t.Fatalf("expected IsUnknown() true, got Kind=%s", v.Kind())
	}
	want := xmlda.QName{Space: "http://example.com/vendor", Local: "WeirdThing"}
	if v.TypeName() != want {
		t.Fatalf("got type %+v, want %+v", v.TypeName(), want)
	}
	raw, err := v.Raw()
	if err != nil {
		t.Fatalf("Raw: %v", err)
	}
	if string(raw.InnerXML) != "<a>1</a><b>2</b>" {
		t.Fatalf("got inner XML %q", raw.InnerXML)
	}

	// Round-trip: re-encode and re-decode, expect semantic equivalence.
	out := marshalValue(t, v)
	v2 := unmarshalValue(t, out)
	if !v2.IsUnknown() || v2.TypeName() != want {
		t.Fatalf("round-trip mismatch: %+v", v2)
	}
	raw2, _ := v2.Raw()
	if string(raw2.InnerXML) != string(raw.InnerXML) {
		t.Fatalf("inner XML changed on round-trip: got %q, want %q", raw2.InnerXML, raw.InnerXML)
	}

	// Every typed accessor must fail cleanly, never panic.
	if _, err := v.Int32(); err == nil {
		t.Fatalf("expected Int32() to fail on an unknown-type value")
	}
	if _, err := v.StringValue(); err == nil {
		t.Fatalf("expected String() to fail on an unknown-type value")
	}
}

// TestValue_ArrayOfUnsignedShort_RealFixture decodes the exact array value
// observed in testdata/responses/subscribe_680.response.xml and confirms
// it decodes to []uint16{0,0,3,11,0,0}, then round-trips.
func TestValue_ArrayOfUnsignedShort_RealFixture(t *testing.T) {
	doc := []byte(`<Value xmlns:xsi="` + XSINamespace + `" xmlns:ns1="` + xmlda.Namespace + `" xsi:type="ns1:ArrayOfUnsignedShort"><unsignedShort>0</unsignedShort><unsignedShort>0</unsignedShort><unsignedShort>3</unsignedShort><unsignedShort>11</unsignedShort><unsignedShort>0</unsignedShort><unsignedShort>0</unsignedShort></Value>`)
	v := unmarshalValue(t, doc)
	if v.Kind() != xmlda.KindArray {
		t.Fatalf("got Kind=%s, want array", v.Kind())
	}
	arr, err := v.Array()
	if err != nil {
		t.Fatalf("Array: %v", err)
	}
	got, err := arr.Uint16s()
	if err != nil {
		t.Fatalf("Uint16s: %v", err)
	}
	want := []uint16{0, 0, 3, 11, 0, 0}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("element %d: got %d, want %d", i, got[i], want[i])
		}
	}

	// Round-trip
	v2 := roundTrip(t, v)
	arr2, err := v2.Array()
	if err != nil {
		t.Fatalf("Array (round-trip): %v", err)
	}
	got2, err := arr2.Uint16s()
	if err != nil {
		t.Fatalf("Uint16s (round-trip): %v", err)
	}
	for i := range want {
		if got2[i] != want[i] {
			t.Fatalf("round-trip element %d: got %d, want %d", i, got2[i], want[i])
		}
	}
}

func TestValue_ArrayRoundTrip_AllTypes(t *testing.T) {
	cases := []struct {
		name string
		arr  xmlda.Array
	}{
		{"empty int32 array", xmlda.NewInt32Array(nil)},
		{"int8 array", xmlda.NewInt8Array([]int8{-128, 0, 127})},
		{"int16 array", xmlda.NewInt16Array([]int16{-32768, 0, 32767})},
		{"uint16 array", xmlda.NewUint16Array([]uint16{0, 3, 11})},
		{"int32 array", xmlda.NewInt32Array([]int32{1, 2, 3})},
		{"uint32 array", xmlda.NewUint32Array([]uint32{0, 4294967295})},
		{"int64 array", xmlda.NewInt64Array([]int64{-1, 0, 1})},
		{"uint64 array", xmlda.NewUint64Array([]uint64{0, 18446744073709551615})},
		{"float32 array", xmlda.NewFloat32Array([]float32{1.5, -2.5})},
		{"decimal array", xmlda.NewDecimalArray([]xmlda.Decimal{"1.5", "-2.5"})},
		{"float64 array", xmlda.NewFloat64Array([]float64{1.5, -2.5})},
		{"bool array", xmlda.NewBoolArray([]bool{true, false, true})},
		{"string array", xmlda.NewStringArray([]string{"a", "", "c"})},
		{"dateTime array", xmlda.NewDateTimeArray([]time.Time{time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)})},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := xmlda.NewArrayValue(tc.arr)
			got := roundTrip(t, v)
			arr, err := got.Array()
			if err != nil {
				t.Fatalf("Array: %v", err)
			}
			if arr.ElemType() != tc.arr.ElemType() {
				t.Fatalf("got elem type %s, want %s", arr.ElemType(), tc.arr.ElemType())
			}
			if arr.Len() != tc.arr.Len() {
				t.Fatalf("got len %d, want %d", arr.Len(), tc.arr.Len())
			}
			// Content, not just count/type: a decode bug that scrambles
			// element values (a copy-paste error, an off-by-one) while
			// preserving Len()/ElemType() would otherwise go undetected —
			// every typed accessor is exercised, not just the three
			// (Uint16s/Int32s/Float64s) already covered by other fixtures.
			if !got.Equal(v) {
				wantElems, wantErr := arrayElements(t, tc.arr)
				gotElems, gotErr := arrayElements(t, arr)
				t.Fatalf("round-tripped array content mismatch: got %v (err %v), want %v (err %v)", gotElems, gotErr, wantElems, wantErr)
			}
		})
	}
}

// arrayElements returns arr's elements as a plain []any via its typed
// accessor, for use in a test failure message.
func arrayElements(t *testing.T, arr xmlda.Array) (any, error) {
	t.Helper()
	switch arr.ElemType() {
	case xmlda.TypeByte:
		return arr.Int8s()
	case xmlda.TypeShort:
		return arr.Int16s()
	case xmlda.TypeUnsignedShort:
		return arr.Uint16s()
	case xmlda.TypeInt:
		return arr.Int32s()
	case xmlda.TypeUnsignedInt:
		return arr.Uint32s()
	case xmlda.TypeLong:
		return arr.Int64s()
	case xmlda.TypeUnsignedLong:
		return arr.Uint64s()
	case xmlda.TypeFloat:
		return arr.Float32s()
	case xmlda.TypeDecimal:
		return arr.Decimals()
	case xmlda.TypeDouble:
		return arr.Float64s()
	case xmlda.TypeBoolean:
		return arr.Bools()
	case xmlda.TypeString:
		return arr.Strings()
	case xmlda.TypeDateTime:
		return arr.DateTimes()
	default:
		return nil, fmt.Errorf("arrayElements: unhandled elem type %s", arr.ElemType())
	}
}

// nestedAnyTypeValue wraps leaf in depth levels of ArrayOfAnyType, each
// containing exactly the one Value beneath it.
func nestedAnyTypeValue(depth int, leaf xmlda.Value) xmlda.Value {
	v := leaf
	for range depth {
		v = xmlda.NewArrayValue(xmlda.NewAnyArray([]xmlda.Value{v}))
	}
	return v
}

// TestValue_ArrayOfAnyType_ExceedsMaxDepth_ErrorsCleanly reproduces
// decoding a small but deeply nested ArrayOfAnyType payload (an
// ArrayOfAnyType containing an ArrayOfAnyType containing...) — without a
// depth limit, decodeAnyTypeArray recurses back into ValueElement.UnmarshalXML
// once per level with no bound, so a document this small could otherwise
// drive stack usage proportional to attacker-chosen nesting depth. It
// must fail cleanly (a decode error), never panic or hang.
func TestValue_ArrayOfAnyType_ExceedsMaxDepth_ErrorsCleanly(t *testing.T) {
	doc := marshalValue(t, nestedAnyTypeValue(maxAnyTypeArrayDepth+10, xmlda.NewInt32(1)))

	var v xmlda.Value
	err := Decode(doc, into(&v))
	if err == nil {
		t.Fatalf("expected a decode error for nesting exceeding maxAnyTypeArrayDepth (%d), got none", maxAnyTypeArrayDepth)
	}
}

// TestValue_ArrayOfAnyType_WithinMaxDepth_RoundTrips is the companion
// sanity check: nesting comfortably within the limit must still decode
// successfully — the limit must not be so tight it rejects legitimate
// (if unusual) nested structures.
func TestValue_ArrayOfAnyType_WithinMaxDepth_RoundTrips(t *testing.T) {
	const depth = maxAnyTypeArrayDepth - 5
	got := roundTrip(t, nestedAnyTypeValue(depth, xmlda.NewInt32(7)))

	// Unwrap `depth` levels of ArrayOfAnyType to reach the original leaf.
	cur := got
	for i := range depth {
		arr, err := cur.Array()
		if err != nil {
			t.Fatalf("level %d: Array: %v", i, err)
		}
		elems, err := arr.Any()
		if err != nil {
			t.Fatalf("level %d: Any: %v", i, err)
		}
		if len(elems) != 1 {
			t.Fatalf("level %d: got %d elements, want 1", i, len(elems))
		}
		cur = elems[0]
	}
	i32, err := cur.Int32()
	if err != nil || i32 != 7 {
		t.Fatalf("got (%d, %v), want (7, nil)", i32, err)
	}
}

func TestValue_ArrayOfAnyType_NestedAndHeterogeneous(t *testing.T) {
	inner := xmlda.NewInt32Array([]int32{1, 2, 3})
	nested := xmlda.NewArrayValue(inner)
	elems := []xmlda.Value{
		xmlda.NewInt32(42),
		xmlda.NewString("hello"),
		nested,
	}
	v := xmlda.NewArrayValue(xmlda.NewAnyArray(elems))

	got := roundTrip(t, v)
	arr, err := got.Array()
	if err != nil {
		t.Fatalf("Array: %v", err)
	}
	any_, err := arr.Any()
	if err != nil {
		t.Fatalf("Any: %v", err)
	}
	if len(any_) != 3 {
		t.Fatalf("got %d elements, want 3", len(any_))
	}
	i32, err := any_[0].Int32()
	if err != nil || i32 != 42 {
		t.Fatalf("element 0: got (%d, %v), want (42, nil)", i32, err)
	}
	s, err := any_[1].StringValue()
	if err != nil || s != "hello" {
		t.Fatalf("element 1: got (%q, %v), want (\"hello\", nil)", s, err)
	}
	if any_[2].Kind() != xmlda.KindArray {
		t.Fatalf("element 2: got Kind=%s, want array (nested array)", any_[2].Kind())
	}
	nestedArr, err := any_[2].Array()
	if err != nil {
		t.Fatalf("nested Array: %v", err)
	}
	nestedInts, err := nestedArr.Int32s()
	if err != nil {
		t.Fatalf("nested Int32s: %v", err)
	}
	if len(nestedInts) != 3 || nestedInts[0] != 1 || nestedInts[2] != 3 {
		t.Fatalf("got %v, want [1 2 3]", nestedInts)
	}
}

func TestValue_ArrayMismatchedElementName(t *testing.T) {
	// An ArrayOfInt whose actual child element name doesn't match "int"
	// must produce a decode error, never silently succeed with garbage.
	doc := []byte(`<Value xmlns:xsi="` + XSINamespace + `" xmlns:ns1="` + xmlda.Namespace + `" xsi:type="ns1:ArrayOfInt"><wrongName>1</wrongName></Value>`)
	var v xmlda.Value
	if err := Decode(doc, into(&v)); err == nil {
		t.Fatalf("expected a decode error for mismatched array child element name")
	}
}

func TestValue_MissingXsiType(t *testing.T) {
	doc := []byte(`<Value>4.5</Value>`)
	var v xmlda.Value
	if err := Decode(doc, into(&v)); err == nil {
		t.Fatalf("expected a decode error for a Value with no xsi:type")
	}
}

func TestValue_EmptyStringIsAPresentValue(t *testing.T) {
	// An empty string is a legitimate value, distinct from "no value at
	// all" (which is represented by a nil *Value at the ItemValue level,
	// not by any Value constructed here).
	got := roundTrip(t, xmlda.NewString(""))
	s, err := got.StringValue()
	if err != nil {
		t.Fatalf("String: %v", err)
	}
	if s != "" {
		t.Fatalf("got %q, want empty string", s)
	}
	if got.IsNil() {
		t.Fatalf("an empty string must not be IsNil")
	}
}

func assertValueEqual(t *testing.T, want, got xmlda.Value) {
	t.Helper()
	if want.Kind() != got.Kind() {
		t.Fatalf("Kind: got %s, want %s", got.Kind(), want.Kind())
	}
	if want.Type() != got.Type() {
		t.Fatalf("Type: got %s, want %s", got.Type(), want.Type())
	}
	// Compare via the appropriate typed accessor.
	switch want.Type() {
	case xmlda.TypeString:
		w, _ := want.StringValue()
		g, _ := got.StringValue()
		if w != g {
			t.Fatalf("String: got %q, want %q", g, w)
		}
	case xmlda.TypeBoolean:
		w, _ := want.Bool()
		g, _ := got.Bool()
		if w != g {
			t.Fatalf("Bool: got %v, want %v", g, w)
		}
	case xmlda.TypeFloat:
		w, _ := want.Float32()
		g, _ := got.Float32()
		if !floatEqual64(float64(w), float64(g)) {
			t.Fatalf("Float32: got %v, want %v", g, w)
		}
	case xmlda.TypeDouble:
		w, _ := want.Float64()
		g, _ := got.Float64()
		if !floatEqual64(w, g) {
			t.Fatalf("Float64: got %v, want %v", g, w)
		}
	case xmlda.TypeLong:
		w, _ := want.Int64()
		g, _ := got.Int64()
		if w != g {
			t.Fatalf("Int64: got %v, want %v", g, w)
		}
	case xmlda.TypeInt:
		w, _ := want.Int32()
		g, _ := got.Int32()
		if w != g {
			t.Fatalf("Int32: got %v, want %v", g, w)
		}
	case xmlda.TypeShort:
		w, _ := want.Int16()
		g, _ := got.Int16()
		if w != g {
			t.Fatalf("Int16: got %v, want %v", g, w)
		}
	case xmlda.TypeByte:
		w, _ := want.Int8()
		g, _ := got.Int8()
		if w != g {
			t.Fatalf("Int8: got %v, want %v", g, w)
		}
	case xmlda.TypeUnsignedLong:
		w, _ := want.Uint64()
		g, _ := got.Uint64()
		if w != g {
			t.Fatalf("Uint64: got %v, want %v", g, w)
		}
	case xmlda.TypeUnsignedInt:
		w, _ := want.Uint32()
		g, _ := got.Uint32()
		if w != g {
			t.Fatalf("Uint32: got %v, want %v", g, w)
		}
	case xmlda.TypeUnsignedShort:
		w, _ := want.Uint16()
		g, _ := got.Uint16()
		if w != g {
			t.Fatalf("Uint16: got %v, want %v", g, w)
		}
	case xmlda.TypeUnsignedByte:
		w, _ := want.Uint8()
		g, _ := got.Uint8()
		if w != g {
			t.Fatalf("Uint8: got %v, want %v", g, w)
		}
	case xmlda.TypeBase64Binary:
		w, _ := want.Bytes()
		g, _ := got.Bytes()
		if string(w) != string(g) {
			t.Fatalf("Bytes: got %v, want %v", g, w)
		}
	default:
		t.Fatalf("assertValueEqual: unhandled type %s", want.Type())
	}
}

func floatEqual64(a, b float64) bool {
	if math.IsNaN(a) && math.IsNaN(b) {
		return true
	}
	return a == b
}

// TestNewNil_ArrayTypedValue_ReportsArrayKind guards against NewNil (and
// the xsi:nil decode path) hardcoding KindScalar regardless of what the
// declared xsi:type actually denotes: a nil value declared as an
// ArrayOf<X> type must still report Kind() == KindArray.
func TestNewNil_ArrayTypedValue_ReportsArrayKind(t *testing.T) {
	arrayTypeName := xmlda.QName{Space: xmlda.Namespace, Local: "ArrayOfInt"}
	v := xmlda.NewNil(arrayTypeName)
	if !v.IsNil() {
		t.Fatalf("expected IsNil() true")
	}
	if v.Kind() != xmlda.KindArray {
		t.Fatalf("Kind() = %s, want %s", v.Kind(), xmlda.KindArray)
	}
	if v.Type() != xmlda.TypeInt {
		t.Fatalf("Type() = %s, want %s", v.Type(), xmlda.TypeInt)
	}

	got := roundTrip(t, v)
	if !got.IsNil() {
		t.Fatalf("round-tripped value: expected IsNil() true")
	}
	if got.Kind() != xmlda.KindArray {
		t.Fatalf("round-tripped value: Kind() = %s, want %s", got.Kind(), xmlda.KindArray)
	}
	if got.TypeName() != arrayTypeName {
		t.Fatalf("round-tripped value: TypeName() = %+v, want %+v", got.TypeName(), arrayTypeName)
	}

	// A scalar-typed nil value must still report KindScalar (unchanged
	// behavior), and an unrecognized type must report KindUnknown.
	scalarNil := xmlda.NewNil(xmlda.QName{Space: xmlda.XSDNamespace, Local: "int"})
	if scalarNil.Kind() != xmlda.KindScalar {
		t.Fatalf("scalar-typed nil: Kind() = %s, want %s", scalarNil.Kind(), xmlda.KindScalar)
	}
	vendorNil := xmlda.NewNil(xmlda.QName{Space: "http://example.com/vendor", Local: "WeirdThing"})
	if vendorNil.Kind() != xmlda.KindUnknown {
		t.Fatalf("unrecognized-type nil: Kind() = %s, want %s", vendorNil.Kind(), xmlda.KindUnknown)
	}
}

// // --- xsd:dateTime's lexical space is wider than RFC 3339 ---

// TestValue_UnmarshalAlwaysConsumesItsElement pins the invariant the
// per-item recovery rests on directly: whatever ValueElement.UnmarshalXML
// returns, the decoder is left just past the element's end tag, so the
// caller's own loop can continue.
func TestValue_UnmarshalAlwaysConsumesItsElement(t *testing.T) {
	bodies := []string{
		`<Value xsi:type="xsd:int">nope</Value>`,                                // bad literal (element already consumed)
		`<Value>7</Value>`,                                                      // no xsi:type (nothing consumed)
		`<Value xsi:type="unbound:thing">7</Value>`,                             // unbound prefix (nothing consumed)
		`<Value xsi:type="opc:ArrayOfInt"><int>1</int><int>x</int></Value>`,     // fails mid-array
		`<Value xsi:type="opc:ArrayOfInt"><int>1</int><wrong>2</wrong></Value>`, // unexpected child mid-array
		`<Value xsi:type="xsd:dateTime">not-a-date</Value>`,                     // bad dateTime literal
		`<Value xsi:type="xsd:QName">unbound:name</Value>`,                      // unresolvable QName content
	}
	for _, body := range bodies {
		doc := `<Wrap xmlns:xsi="` + XSINamespace + `" xmlns:xsd="` + xmlda.XSDNamespace + `" xmlns:opc="` + xmlda.Namespace + `">` +
			body + `<After/></Wrap>`
		// Decoding through a struct-tag shadow would abort on the field
		// error, leaving the stream mid-element — which is exactly the
		// failure mode this invariant exists to prevent. So the check is
		// direct: decode <Value>, then assert the very next element is the
		// <After> sibling.
		if err := checkConsumesElement(t, doc); err != nil {
			t.Errorf("%s: %v", body, err)
		}
	}
}

// checkConsumesElement decodes doc's first <Value> child via
// ValueElement.UnmarshalXML and verifies the following token is the <After>
// sibling — i.e. that the failing decode consumed exactly its own
// element and no more.
func checkConsumesElement(t *testing.T, doc string) error {
	t.Helper()
	d, cleanup, err := newScopedDecoder([]byte(doc))
	if err != nil {
		return err
	}
	defer cleanup()

	// Advance to <Value>.
	for {
		tok, err := d.Token()
		if err != nil {
			return err
		}
		se, ok := tok.(xml.StartElement)
		if !ok || se.Name.Local != "Value" {
			continue
		}
		var v ValueElement
		if err := v.UnmarshalXML(d, se); err == nil {
			return errors.New("expected a decode error for this input")
		}
		break
	}
	// The next start element must be <After>: not a leftover child of
	// <Value>, and not nothing at all.
	for {
		tok, err := d.Token()
		if err != nil {
			return errors.New("nothing left after <Value>: the decode over-consumed")
		}
		switch se := tok.(type) {
		case xml.StartElement:
			if se.Name.Local != "After" {
				return errors.New("next element is <" + se.Name.Local + ">, want <After>: the decode under-consumed")
			}
			return nil
		case xml.EndElement:
			if se.Name.Local == "Wrap" {
				return errors.New("reached </Wrap> without seeing <After>: the decode over-consumed")
			}
		}
	}
}

// newScopedDecoder builds a decoder over raw with raw's own prefix table
// registered, the way xmlda's entry points do.
func newScopedDecoder(raw []byte) (*xml.Decoder, func(), error) {
	table, _, err := buildPrefixTable(raw, DocumentLimits{MaxElementDepth: DefaultMaxElementDepth})
	if err != nil {
		return nil, nil, err
	}
	d := xml.NewDecoder(strings.NewReader(string(raw)))
	return d, withScope(d, table), nil
}

// Regression tests for the xmlda-layer defects found in the wire-format
// review.

// --- K3: an array can be turned into a Value ---

// TestNewArrayValue_RoundTrip pins the fix for there having been no way
// at all to construct an array-typed Value through the public API. The
// NewXArray constructors return an Array, backend.ItemSample.Value takes
// a Value, and Value's fields are unexported — so a backend simply could
// not report an ArrayOf<X> item, even though the decode path had
// supported them from the start and the repository's own captured
// fixtures contain one.
func TestNewArrayValue_RoundTrip(t *testing.T) {
	cases := []struct {
		name     string
		value    xmlda.Value
		typeName xmlda.QName
		wantXML  string
	}{
		{"double", xmlda.NewArrayValue(xmlda.NewFloat64Array([]float64{1.5, -2})),
			xmlda.QName{Space: xmlda.Namespace, Local: "ArrayOfDouble"}, "<double>1.5</double><double>-2</double>"},
		{"int", xmlda.NewArrayValue(xmlda.NewInt32Array([]int32{7})),
			xmlda.QName{Space: xmlda.Namespace, Local: "ArrayOfInt"}, "<int>7</int>"},
		{"string", xmlda.NewArrayValue(xmlda.NewStringArray([]string{"a", "b"})),
			xmlda.QName{Space: xmlda.Namespace, Local: "ArrayOfString"}, "<string>a</string><string>b</string>"},
		{"boolean", xmlda.NewArrayValue(xmlda.NewBoolArray([]bool{true, false})),
			xmlda.QName{Space: xmlda.Namespace, Local: "ArrayOfBoolean"}, "<boolean>true</boolean><boolean>false</boolean>"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.value.Kind() != xmlda.KindArray {
				t.Fatalf("got Kind %v, want KindArray", tc.value.Kind())
			}
			if tc.value.TypeName() != tc.typeName {
				t.Fatalf("got TypeName %v, want %v", tc.value.TypeName(), tc.typeName)
			}
			if !tc.value.IsValid() {
				t.Fatal("a constructed array Value reports IsValid() == false")
			}

			out, err := xmlMarshalNamed(t, "Value", ValueElement{Value: tc.value})
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			if !strings.Contains(string(out), tc.wantXML) {
				t.Fatalf("got %s,\nwant it to contain %s", out, tc.wantXML)
			}

			// And it decodes back to an equal Value.
			wrapped := `<Wrap xmlns:opc="` + xmlda.Namespace + `" xmlns:xsi="` + XSINamespace + `">` +
				string(out) + `</Wrap>`
			var outer struct {
				XMLName xml.Name     `xml:"Wrap"`
				V       ValueElement `xml:"Value"`
			}
			if err := decodeFragment([]byte(wrapped), &outer); err != nil {
				t.Fatalf("decode: %v\ndoc: %s", err, wrapped)
			}
			if !outer.V.Value.Equal(tc.value) {
				t.Fatalf("round trip changed the value:\ngot  %+v\nwant %+v", outer.V.Value, tc.value)
			}
		})
	}
}

// --- an unknown value's inner XML is content-only on the way back ---

// TestUnknownValue_DropsNonContentTokens pins the fix for
// writeRawInnerXML having relayed every token it found, including
// directives and processing instructions. That inner XML arrives verbatim
// from a peer (ADR-003 preserves an unrecognized xsi:type's bytes), and a
// Write with ReturnValuesOnReply echoes it straight back into a response —
// so a directive in the request became a directive in the middle of the
// response document, making it invalid with no error to signal it, since
// the encode itself succeeds.
func TestUnknownValue_DropsNonContentTokens(t *testing.T) {
	body := `<Value xmlns:v="http://example.com/vendor" xmlns:xsi="` + XSINamespace + `" ` +
		`xsi:type="v:WeirdType">text<!-- a comment --><?pi target?><child>kept</child></Value>`

	var v xmlda.Value
	doc, err := NewDocument([]byte(body))
	if err != nil {
		t.Fatalf("NewDocument: %v", err)
	}
	if err := doc.Decode(into(&v)); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !v.IsUnknown() {
		t.Fatalf("got Kind %v, want KindUnknown for an unrecognized xsi:type", v.Kind())
	}

	out, err := xmlMarshalNamed(t, "Value", ValueElement{Value: v})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	got := string(out)
	if strings.Contains(got, "<!--") || strings.Contains(got, "<?") {
		t.Errorf("a comment or processing instruction was relayed from peer input into the response: %s", got)
	}
	// The actual content still round-trips.
	if !strings.Contains(got, "text") || !strings.Contains(got, "kept") {
		t.Errorf("content was lost along with the non-content tokens: %s", got)
	}
}

// --- xsd:duration is validated on both paths ---

// TestDuration_Validated pins the fix for xsd:duration having been the
// one scalar type accepted without any lexical check — any string at all
// decoded as a duration and was echoed straight back onto the wire, while
// xsd:decimal right beside it had been validated all along.
func TestDuration_Validated(t *testing.T) {
	valid := []string{"P1D", "PT1H30M", "-P1Y2M3DT4H5M6.7S", "P1Y", "PT0.5S", "P10675199DT2H48M5.4775807S"}
	invalid := []string{"", "P", "PT", "1D", "P1X", "hello", "P1DT", "-P", "1 day"}

	for _, s := range valid {
		if !xmlda.ValidDuration(s) {
			t.Errorf("ValidDuration(%q) = false, want true", s)
		}
	}
	for _, s := range invalid {
		if xmlda.ValidDuration(s) {
			t.Errorf("ValidDuration(%q) = true, want false", s)
		}
	}

	// Decode rejects a malformed literal instead of storing it.
	body := `<Value xmlns:xsd="` + xmlda.XSDNamespace + `" xmlns:xsi="` + XSINamespace + `" xsi:type="xsd:duration">not a duration</Value>`
	var v xmlda.Value
	doc, err := NewDocument([]byte(body))
	if err != nil {
		t.Fatalf("NewDocument: %v", err)
	}
	if err := doc.Decode(into(&v)); err == nil {
		t.Error("decoding a malformed xsd:duration succeeded; want an error")
	}

	// NewDuration does not return one, and if there is one all the same, it
	// is caught on the way out.
	for _, s := range valid {
		if v, err := xmlda.NewDuration(s); err != nil || sentAs(t, v) != s {
			t.Errorf("NewDuration(%q): %+v, %v", s, v, err)
		}
	}
	for _, s := range invalid {
		if v, err := xmlda.NewDuration(s); err == nil || v.IsValid() {
			t.Errorf("NewDuration(%q): %+v, %v; want an error", s, v, err)
		}
	}
	if _, err := xmlMarshalNamed(t, "Value", ValueElement{Value: duration("nonsense")}); err == nil {
		t.Error("marshaling a malformed xsd:duration succeeded; want an error")
	}
	if _, err := xmlMarshalNamed(t, "Value", ValueElement{Value: duration("P1D")}); err != nil {
		t.Errorf("marshaling a valid duration failed: %v", err)
	}
}

// --- a mistyped Value reports an error rather than panicking ---

// TestFormatScalar_MistypedValueErrors pins the fix for formatScalar's
// eighteen unchecked type assertions. A Value whose declared ScalarType
// and stored payload disagree is an internal inconsistency no constructor
// produces — but a panic is the wrong way to say so: it unwinds through
// the encoder into ServeHTTP's recover and reaches the client as a bare
// E_FAIL, with the actual cause visible only in a stack trace.
func TestFormatScalar_MistypedValueErrors(t *testing.T) {
	cases := []struct {
		name string
		typ  xmlda.ScalarType
		val  any
	}{
		{"int declared, string stored", xmlda.TypeInt, "not an int"},
		{"double declared, int stored", xmlda.TypeDouble, int32(1)},
		{"dateTime declared, string stored", xmlda.TypeDateTime, "2026-01-01"},
		{"base64Binary declared, string stored", xmlda.TypeBase64Binary, "abc"},
		{"boolean declared, nil stored", xmlda.TypeBoolean, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("formatScalar panicked instead of returning an error: %v", r)
				}
			}()
			if _, err := formatScalar(tc.typ, tc.val); err == nil {
				t.Error("got nil error, want an internal-inconsistency error")
			}
		})
	}
}

// TestValue_AcceptedMeansEncodable pins that a literal is refused on the
// way in if it could not be sent back out: what a client writes may be
// stored and end up in the responses to others.
func TestValue_AcceptedMeansEncodable(t *testing.T) {
	for _, body := range []string{
		`<Value xsi:type="xsd:dateTime">0000-06-01T00:00:00Z</Value>`,
		`<Value xsi:type="xsd:date">0000-06-01</Value>`,
		`<Value xsi:type="xsd:QName">opc:no name</Value>`,
		`<Value xsi:type="opc:OPCQuality" QualityField="bogus"/>`,
		`<Value xsi:type="opc:ArrayOfAnyType"><anyType xsi:type="xsd:QName">opc:1a</anyType></Value>`,
	} {
		doc := `<Wrap xmlns:xsi="` + XSINamespace + `" xmlns:xsd="` + xmlda.XSDNamespace + `" xmlns:opc="` + xmlda.Namespace + `">` +
			`<Items>` + body + `</Items><Items><Value xsi:type="xsd:int">1</Value></Items></Wrap>`
		var got scopedItems
		if err := decodeFragment([]byte(doc), &got); err != nil {
			t.Fatalf("%s: %v", body, err)
		}
		if err := got.Items[0].DecodeErr; err == nil || ItemResultIDFor(err) != xmlda.ErrBadType || got.Items[0].Value != nil {
			t.Errorf("%s: DecodeErr = %v, want E_BADTYPE", body, err)
		}
		if got.Items[1].DecodeErr != nil || got.Items[1].Value == nil {
			t.Errorf("%s: the item after it was lost: %v", body, got.Items[1].DecodeErr)
		}
	}
}

// TestStringArray_NullElements pins that a missing string in an
// ArrayOfString stays one. The schema declares the elements nillable
// (Appendix B p. 88), and a string that is not there is not an empty one.
func TestStringArray_NullElements(t *testing.T) {
	a, empty := "a", ""
	doc := `<Wrap xmlns:xsi="` + XSINamespace + `" xmlns:xsd="` + xmlda.XSDNamespace + `" xmlns:opc="` + xmlda.Namespace + `">` +
		`<Items><Value xsi:type="opc:ArrayOfString"><string>a</string><string xsi:nil="true"/><string/>` +
		`<string xsi:nil="1"></string><string xsi:nil="false">a</string></Value></Items>` +
		`<Items><Value xsi:type="opc:ArrayOfInt"><int xsi:nil="true"/></Value></Items></Wrap>`
	var got scopedItems
	if err := decodeFragment([]byte(doc), &got); err != nil {
		t.Fatal(err)
	}
	if got.Items[0].Value == nil {
		t.Fatalf("the array was refused: %v", got.Items[0].DecodeErr)
	}
	if got.Items[1].Value != nil || ItemResultIDFor(got.Items[1].DecodeErr) != xmlda.ErrBadType {
		t.Errorf("a null in an ArrayOfInt, which the schema does not allow, gave %v", got.Items[1].DecodeErr)
	}
	want := xmlda.NewArrayValue(xmlda.NewNullableStringArray([]*string{&a, nil, &empty, nil, &a}))
	check := func(name string, v xmlda.Value) {
		t.Helper()
		if !v.Equal(want) {
			t.Errorf("%s: got %+v, want %+v", name, v, want)
		}
		arr, err := v.Array()
		if err != nil {
			t.Fatal(err)
		}
		nullable, err := arr.NullableStrings()
		if err != nil || len(nullable) != 5 || nullable[1] != nil || nullable[2] == nil || nullable[3] != nil || *nullable[4] != "a" {
			t.Errorf("%s: NullableStrings = %v, %v", name, nullable, err)
		}
		if plain, err := arr.Strings(); err != nil || !slices.Equal(plain, []string{"a", "", "", "", "a"}) {
			t.Errorf("%s: Strings = %q, %v", name, plain, err)
		}
		if arr.Len() != 5 || arr.ElemType() != xmlda.TypeString {
			t.Errorf("%s: %d elements of type %s", name, arr.Len(), arr.ElemType())
		}
	}
	check("decoded", *got.Items[0].Value)

	inResponse := encodeInResponse(t, *got.Items[0].Value)
	if !strings.Contains(inResponse, `<string xsi:nil="true"></string><string></string>`) {
		t.Errorf("the null is not written as one:\n%s", inResponse)
	}
	standalone, err := xmlMarshalNamed(t, "Value", ValueElement{Value: want})
	if err != nil {
		t.Fatal(err)
	}
	for name, out := range map[string]string{"in a response": inResponse, "standalone": "<W>" + string(standalone) + "</W>"} {
		if err := checkNamespaceWellFormed([]byte(out)); err != nil {
			t.Errorf("%s: %v:\n%s", name, err, out)
		}
		var back struct {
			Value ValueElement `xml:"Value"`
		}
		if err := decodeFragment([]byte(out), &back); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		check(name, back.Value.Value)
	}

	// Without a null both constructors make the same array.
	plain := xmlda.NewArrayValue(xmlda.NewStringArray([]string{"a", ""}))
	if !plain.Equal(xmlda.NewArrayValue(xmlda.NewNullableStringArray([]*string{&a, &empty}))) {
		t.Error("an array without nulls differs by constructor")
	}
	if plain.Equal(xmlda.NewArrayValue(xmlda.NewNullableStringArray([]*string{&a, nil}))) {
		t.Error("a null equals an empty string")
	}
	arr, _ := plain.Array()
	if s, err := arr.NullableStrings(); err != nil || len(s) != 2 || s[1] == nil {
		t.Errorf("NullableStrings without nulls = %v, %v", s, err)
	}
	if _, err := xmlda.NewInt32Array(nil).NullableStrings(); err == nil {
		t.Error("NullableStrings of an ArrayOfInt succeeded")
	}
}

// TestValue_NilWithoutType: <Value xsi:nil="true"/>, what the
// specification calls a value whose "type will be xsi:nil" (§3.3.2, p.49),
// is written in the form it is read from. A nil of a real type keeps it.
func TestValue_NilWithoutType(t *testing.T) {
	type doc struct {
		Value ValueElement
	}
	for name, tc := range map[string]struct {
		v    xmlda.Value
		want string
	}{
		"no type": {xmlda.NewNil(xmlda.QName{Space: xmlda.XSDNamespace, Local: "anyType"}), `<Value xsi:nil="true"></Value>`},
		"int":     {xmlda.NewNil(xmlda.QName{Space: xmlda.XSDNamespace, Local: "int"}), `<Value xmlns:xsd="` + xmlda.XSDNamespace + `" xsi:type="xsd:int" xsi:nil="true"></Value>`},
	} {
		t.Run(name, func(t *testing.T) {
			const xsi = ` xmlns:xsi="` + XSINamespace + `"`
			raw, err := xml.Marshal(doc{ValueElement{Value: tc.v}})
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Replace(string(raw), xsi, "", 1); got != `<doc>`+tc.want+`</doc>` {
				t.Errorf("got %s, want %s", got, tc.want)
			}
			var back doc
			if err := Decode([]byte(strings.Replace(strings.Replace(string(raw), xsi, "", 1), `<doc>`, `<doc`+xsi+`>`, 1)), &back); err != nil || !back.Value.Value.Equal(tc.v) {
				t.Errorf("read back as %+v (%v), want the same", back.Value.Value, err)
			}
			if !strings.Contains(string(raw), xsi) {
				t.Errorf("xsi is not declared: %s", raw)
			}
		})
	}
}

func TestValue_Equal_UnknownType(t *testing.T) {
	doc := []byte(`<Value xmlns:vendor="http://example.com/vendor" xsi:type="vendor:Weird" xmlns:xsi="` + XSINamespace + `"><a>1</a></Value>`)
	v1 := unmarshalValue(t, doc)
	v2 := unmarshalValue(t, doc)
	if !v1.Equal(v2) {
		t.Fatalf("expected two decodes of the same unknown-type value to compare equal")
	}
}
