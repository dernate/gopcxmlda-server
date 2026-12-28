package xmlda

import (
	"errors"
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"
)

func TestNewDecimal_Invalid(t *testing.T) {
	for _, s := range []string{"not-a-number", "", ".", "+", "-", "1.2.3", "1e5"} {
		if _, err := NewDecimal(s); err == nil {
			t.Fatalf("NewDecimal(%q): expected error for invalid decimal literal", s)
		}
	}
}

// TestNewDecimal_ValidEdgeForms covers the XSD Part 2 grammar's edge-legal
// lexical forms — a digit is only required on one side of the decimal
// point, not both. "210." is one of the specification's own worked
// examples of a legal xsd:decimal.
func TestNewDecimal_ValidEdgeForms(t *testing.T) {
	for _, s := range []string{"210.", ".5", "-.5", "+5.", "0", "-0.0"} {
		d, err := NewDecimal(s)
		if err != nil {
			t.Fatalf("NewDecimal(%q): unexpected error: %v", s, err)
		}
		if d.String() != s {
			t.Fatalf("NewDecimal(%q).String() = %q, want %q", s, d.String(), s)
		}
	}
}

// TestNewDecimalFromFloat64 pins the invariant that makes the constructor
// safe to use at all: whatever it hands back must be text NewDecimal would
// have accepted. Nothing downstream revalidates a Decimal — marshalScalar
// stringifies it verbatim — so this constructor is the only gate between a
// float64 and the xsd:decimal element content on the wire.
func TestNewDecimalFromFloat64(t *testing.T) {
	for _, f := range []float64{0, 1, -1, 0.5, -0.125, 123.45, 1e21, -1e21, math.SmallestNonzeroFloat64, math.MaxFloat64} {
		d, err := NewDecimalFromFloat64(f)
		if err != nil {
			t.Fatalf("NewDecimalFromFloat64(%v): unexpected error: %v", f, err)
		}
		if _, err := NewDecimal(d.String()); err != nil {
			t.Errorf("NewDecimalFromFloat64(%v) produced %q, which NewDecimal rejects: %v", f, d, err)
		}
	}
}

// TestNewDecimalFromFloat64_NonFinite covers the three float64 values with
// no xsd:decimal lexical form at all. strconv.FormatFloat spells them
// "NaN", "+Inf" and "-Inf"; xsd:decimal's grammar admits none of the
// three, so they have to be refused here rather than silently emitted.
func TestNewDecimalFromFloat64_NonFinite(t *testing.T) {
	for _, f := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		d, err := NewDecimalFromFloat64(f)
		if err == nil {
			t.Fatalf("NewDecimalFromFloat64(%v) = %q, want an error: no such xsd:decimal literal exists", f, d)
		}
		if d != "" {
			t.Errorf("NewDecimalFromFloat64(%v) returned %q alongside its error, want the zero Decimal", f, d)
		}
	}
}

// TestArray_TypedAccessors_ReturnCorrectElements is a regression test: 8 of
// Array's typed accessors (Int8s, Int16s, Uint32s, Int64s, Uint64s,
// Float32s, Decimals, Bools) were previously called only via
// arrayElements above, itself only reached from TestValue_ArrayRoundTrip_
// AllTypes's failure branch — which never runs while arr.equal succeeds.
// A bug scrambling one accessor's own returned slice (e.g. a copy-pasted
// switch case, a wrong type assertion) would ship with the full test
// suite green. Call each directly and compare its actual returned
// content, not just length/type/round-trip equality.
func TestArray_TypedAccessors_ReturnCorrectElements(t *testing.T) {
	cases := []struct {
		name string
		got  any
		want any
	}{
		{"Int8s", mustCall(NewInt8Array([]int8{-128, 0, 127}).Int8s), []int8{-128, 0, 127}},
		{"Int16s", mustCall(NewInt16Array([]int16{-32768, 0, 32767}).Int16s), []int16{-32768, 0, 32767}},
		{"Uint32s", mustCall(NewUint32Array([]uint32{0, 1, 4294967295}).Uint32s), []uint32{0, 1, 4294967295}},
		{"Int64s", mustCall(NewInt64Array([]int64{-1, 0, 1}).Int64s), []int64{-1, 0, 1}},
		{"Uint64s", mustCall(NewUint64Array([]uint64{0, 1, 18446744073709551615}).Uint64s), []uint64{0, 1, 18446744073709551615}},
		{"Float32s", mustCall(NewFloat32Array([]float32{1.5, -2.5}).Float32s), []float32{1.5, -2.5}},
		{"Decimals", mustCall(NewDecimalArray([]Decimal{"1.5", "-2.5"}).Decimals), []Decimal{"1.5", "-2.5"}},
		{"Bools", mustCall(NewBoolArray([]bool{true, false, true}).Bools), []bool{true, false, true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if !reflect.DeepEqual(tc.got, tc.want) {
				t.Fatalf("%s() = %v, want %v", tc.name, tc.got, tc.want)
			}
		})
	}
}

// mustCall invokes a (value, error)-returning accessor and panics on a
// non-nil error, so a genuine accessor bug surfaces loudly in a table
// literal rather than silently comparing against a nil slice.
func mustCall[T any](fn func() (T, error)) T {
	v, err := fn()
	if err != nil {
		panic(err)
	}
	return v
}

// TestArray_TypedAccessors_WrongTypeErrors checks that each of the same
// accessors returns a *TypeError (rather than panicking on a bad type
// assertion) when called against an array of a different element type.
func TestArray_TypedAccessors_WrongTypeErrors(t *testing.T) {
	arr := NewInt32Array([]int32{1, 2, 3})
	checks := map[string]func() error{
		"Int8s":    func() error { _, err := arr.Int8s(); return err },
		"Int16s":   func() error { _, err := arr.Int16s(); return err },
		"Uint32s":  func() error { _, err := arr.Uint32s(); return err },
		"Int64s":   func() error { _, err := arr.Int64s(); return err },
		"Uint64s":  func() error { _, err := arr.Uint64s(); return err },
		"Float32s": func() error { _, err := arr.Float32s(); return err },
		"Decimals": func() error { _, err := arr.Decimals(); return err },
		"Bools":    func() error { _, err := arr.Bools(); return err },
	}
	for name, check := range checks {
		t.Run(name, func(t *testing.T) {
			err := check()
			if te := (*TypeError)(nil); !errors.As(err, &te) {
				t.Fatalf("%s() on an int32 array: got err %v (%T), want *TypeError", name, err, err)
			}
		})
	}
}

func TestTypeError_Messages(t *testing.T) {
	v := NewInt32(5)
	_, err := v.StringValue()
	if err == nil {
		t.Fatalf("expected error")
	}
	if err.Error() == "" {
		t.Fatalf("expected non-empty error message")
	}
}

// TestArray_TypeError_PopulatesTypeNameAndAttributesToArray guards against
// a *TypeError produced by an Array accessor (as opposed to a Value
// accessor) leaving TypeName unpopulated (violating TypeName's "always
// populated, for every Kind" doc comment) and mis-attributing its message
// to "Value.<method>" instead of "Array.<method>".
func TestArray_TypeError_PopulatesTypeNameAndAttributesToArray(t *testing.T) {
	arr := NewInt32Array([]int32{1, 2, 3})
	_, err := arr.Strings()
	if err == nil {
		t.Fatalf("expected an error calling Strings() on an int32 array")
	}
	var te *TypeError
	if !errors.As(err, &te) {
		t.Fatalf("expected *TypeError, got %T", err)
	}
	if te.TypeName.IsZero() {
		t.Fatalf("TypeError.TypeName was not populated for an Array-sourced error")
	}
	wantTypeName := QName{Namespace, "ArrayOfInt"}
	if te.TypeName != wantTypeName {
		t.Fatalf("TypeError.TypeName = %+v, want %+v", te.TypeName, wantTypeName)
	}
	wantMsg := "xmlda: Array.Strings: array has element type int, not the requested type"
	if te.Error() != wantMsg {
		t.Fatalf("Error() = %q, want %q", te.Error(), wantMsg)
	}
}

// TestNewBytes_NilVsEmpty guards the nil-vs-non-nil-empty distinction
// docs/specification/type-mapping.md documents as meaningful for
// base64Binary: NewBytes(nil) and NewBytes([]byte{}) must round-trip
// through Bytes() as nil and non-nil-empty respectively, not both
// collapsing to nil.
func TestNewBytes_NilVsEmpty(t *testing.T) {
	nilGot, err := NewBytes(nil).Bytes()
	if err != nil {
		t.Fatalf("Bytes() on NewBytes(nil): %v", err)
	}
	if nilGot != nil {
		t.Fatalf("NewBytes(nil).Bytes() = %#v, want nil", nilGot)
	}

	emptyGot, err := NewBytes([]byte{}).Bytes()
	if err != nil {
		t.Fatalf("Bytes() on NewBytes([]byte{}): %v", err)
	}
	if emptyGot == nil {
		t.Fatalf("NewBytes([]byte{}).Bytes() = nil, want non-nil empty slice")
	}
	if len(emptyGot) != 0 {
		t.Fatalf("NewBytes([]byte{}).Bytes() = %#v, want empty", emptyGot)
	}
}

// TestValue_IsValid distinguishes a constructed Value from the zero one,
// which is the check the server layer uses before putting a
// backend-supplied Value on the wire.
func TestValue_IsValid(t *testing.T) {
	if (Value{}).IsValid() {
		t.Error("the zero Value reports IsValid() == true")
	}
	if !NewInt32(1).IsValid() {
		t.Error("a constructed scalar reports IsValid() == false")
	}
	if !NewNil(QName{XSDNamespace, "int"}).IsValid() {
		t.Error("an xsi:nil Value of a declared type reports IsValid() == false")
	}
}

// TestArrayAccessors_ReturnACopy pins Value's value semantics. The
// constructors copy their input and Value.Bytes already copied, but the
// typed array accessors handed out the internal slice — so a caller could
// mutate a Value it merely read from. In the subscription engine that
// backing array is shared by an item's last reported sample, every
// buffered update referring to it, and the encoder writing the response.
func TestArrayAccessors_ReturnACopy(t *testing.T) {
	v := NewArrayValue(NewFloat64Array([]float64{1, 2, 3}))
	got, err := mustArray(t, v).Float64s()
	if err != nil {
		t.Fatal(err)
	}
	got[0] = 99
	again, err := mustArray(t, v).Float64s()
	if err != nil {
		t.Fatal(err)
	}
	if again[0] != 1 {
		t.Errorf("mutating an accessor's result changed the Value: got %v, want [1 2 3]", again)
	}

	// Same for the other element shapes a subscription actually carries.
	sv := NewArrayValue(NewStringArray([]string{"a", "b"}))
	ss, _ := mustArray(t, sv).Strings()
	ss[0] = "mutated"
	ss2, _ := mustArray(t, sv).Strings()
	if ss2[0] != "a" {
		t.Errorf("Strings() aliases internal storage: %v", ss2)
	}

	av := NewArrayValue(NewAnyArray([]Value{NewInt32(1)}))
	as, _ := mustArray(t, av).Any()
	as[0] = NewInt32(42)
	as2, _ := mustArray(t, av).Any()
	if n, err := as2[0].Int32(); err != nil || n != 1 {
		t.Errorf("Any() aliases internal storage: got %v (err=%v), want 1", n, err)
	}
}

func mustArray(t *testing.T, v Value) Array {
	t.Helper()
	a, err := v.Array()
	if err != nil {
		t.Fatalf("Array(): %v", err)
	}
	return a
}

func TestNewDuration(t *testing.T) {
	if _, err := NewDuration(strings.Repeat("x", 4096)); err == nil || len(err.Error()) > 400 {
		t.Errorf("want an error that quotes no more than the beginning of a long literal, got %d bytes", len(fmt.Sprint(err)))
	}
	v, err := NewDuration("-P1Y2M3DT4H5M6.7S")
	if got, gerr := v.Duration(); err != nil || gerr != nil || got != "-P1Y2M3DT4H5M6.7S" || v.Type() != TypeDuration {
		t.Errorf("got %s %q, %v, %v", v.Type(), got, err, gerr)
	}
	if v, err := NewDuration("1 day"); err == nil || v.IsValid() {
		t.Errorf("got %+v, %v; want an error", v, err)
	}
}
