package xmlda

import (
	"errors"
	"math"
	"strings"
	"testing"
)

// TestArray_NumericFloat64s covers every element type the deadband
// comparison can meet. It is exercised through float64 arrays elsewhere;
// the integer widths are the ones a real PLC actually sends, and each has
// its own case in the conversion.
func TestArray_NumericFloat64s(t *testing.T) {
	for name, a := range map[string]Array{
		"byte":          NewInt8Array([]int8{-1, 2}),
		"short":         NewInt16Array([]int16{-300, 300}),
		"unsignedShort": NewUint16Array([]uint16{0, 65535}),
		"int":           NewInt32Array([]int32{-70000, 70000}),
		"unsignedInt":   NewUint32Array([]uint32{0, 4000000000}),
		"long":          NewInt64Array([]int64{-5, 5}),
		"unsignedLong":  NewUint64Array([]uint64{0, 9}),
		"float":         NewFloat32Array([]float32{1.5, -2.5}),
		"double":        NewFloat64Array([]float64{1.5, -2.5}),
		"decimal":       NewDecimalArray([]Decimal{"1.5", "-2.50"}),
	} {
		got, ok := a.NumericFloat64s()
		if !ok {
			t.Errorf("%s array reported no numeric reading", name)
			continue
		}
		if len(got) != a.Len() {
			t.Errorf("%s array: got %d values for %d elements", name, len(got), a.Len())
		}
	}

	// Types with no numeric reading must say so rather than guess, so the
	// deadband comparison falls back to plain equality for them.
	for name, a := range map[string]Array{
		"string":  NewStringArray([]string{"a"}),
		"boolean": NewBoolArray([]bool{true}),
		"anyType": NewAnyArray([]Value{NewInt32(1)}),
	} {
		if _, ok := a.NumericFloat64s(); ok {
			t.Errorf("%s array claimed a numeric reading", name)
		}
	}

	// The values must be the values, not merely the right count.
	got, _ := NewInt32Array([]int32{-70000, 70000}).NumericFloat64s()
	if len(got) != 2 || got[0] != -70000 || got[1] != 70000 {
		t.Errorf("int array converted to %v, want [-70000 70000]", got)
	}
}

// TestValue_NumericAsFloat64 is the scalar counterpart, and the reason
// the deadband can compare a percentage at all.
func TestValue_NumericAsFloat64(t *testing.T) {
	for name, tc := range map[string]struct {
		v    Value
		want float64
		ok   bool
	}{
		"int32":   {NewInt32(42), 42, true},
		"uint64":  {NewUint64(7), 7, true},
		"float32": {NewFloat32(1.5), 1.5, true},
		"float64": {NewFloat64(-2.5), -2.5, true},
		"string":  {NewString("42"), 0, false},
		"bool":    {NewBool(true), 0, false},
		"array":   {NewArrayValue(NewInt32Array([]int32{1})), 0, false},
	} {
		got, ok := tc.v.NumericAsFloat64()
		if ok != tc.ok {
			t.Errorf("%s: ok = %v, want %v", name, ok, tc.ok)
			continue
		}
		if ok && got != tc.want {
			t.Errorf("%s: got %v, want %v", name, got, tc.want)
		}
	}
	nan, ok := NewFloat64(math.NaN()).NumericAsFloat64()
	if !ok || !math.IsNaN(nan) {
		t.Errorf("NaN did not survive the numeric reading: %v (ok=%v)", nan, ok)
	}
}

// TestValue_TypedAccessorsRejectTheWrongType pins that an accessor for the
// wrong type reports it rather than returning a plausible zero — a
// backend reading a value it did not construct depends on that.
func TestValue_TypedAccessorsRejectTheWrongType(t *testing.T) {
	s, err := NewString("hello").StringValue()
	if err != nil || s != "hello" {
		t.Errorf("String() on a string value: %q, %v", s, err)
	}
	if _, err := NewInt32(1).StringValue(); err == nil {
		t.Error("String() accepted an int value")
	}
	f, err := NewFloat64(1.25).Float64()
	if err != nil || f != 1.25 {
		t.Errorf("Float64() on a double value: %v, %v", f, err)
	}
	if _, err := NewString("x").Float64(); err == nil {
		t.Error("Float64() accepted a string value")
	}
	var te *TypeError
	if _, err := NewString("x").Float64(); !errors.As(err, &te) {
		t.Errorf("the wrong-type error is %T, want *TypeError so callers can distinguish it", err)
	}
	if _, err := NewInt32(1).Array(); err == nil {
		t.Error("Array() accepted a scalar value")
	}
	if _, err := NewArrayValue(NewInt32Array([]int32{1})).Array(); err != nil {
		t.Errorf("Array() rejected an array value: %v", err)
	}
	if got := NewArrayValue(NewInt32Array(nil)).TypeName(); got.Local != "ArrayOfInt" {
		t.Errorf("array TypeName = %v, want ArrayOfInt", got)
	}
}

// TestKindString pins the names that appear in the errors a backend
// author actually reads when an accessor rejects a value.
func TestKindString(t *testing.T) {
	seen := map[string]bool{}
	for _, k := range []Kind{KindScalar, KindArray, KindUnknown} {
		s := k.String()
		if s == "" {
			t.Errorf("Kind(%d) has no name", k)
		}
		if seen[s] {
			t.Errorf("Kind(%d) reuses the name %q", k, s)
		}
		seen[s] = true
	}
	if got := Kind(99).String(); got == "" {
		t.Error("an unknown Kind has no name, so an error message about it would be blank")
	}
	// The name has to reach the error, or it is decoration.
	_, err := NewInt32(1).Array()
	if err == nil || !strings.Contains(err.Error(), KindScalar.String()) {
		t.Errorf("the wrong-kind error does not name the kind: %v", err)
	}
}

// TestDecimalFloat64 pins the lossy reading of xsd:decimal. The type
// keeps the literal so no precision is lost on the wire; this is the
// escape hatch for callers that want a number.
func TestDecimalFloat64(t *testing.T) {
	d, err := NewDecimal("1.25")
	if err != nil {
		t.Fatalf("NewDecimal: %v", err)
	}
	f, err := d.Float64()
	if err != nil || f != 1.25 {
		t.Errorf("Float64() = %v, %v; want 1.25", f, err)
	}
	// A Decimal built by hand from something unparseable must report it
	// rather than returning a plausible zero.
	if _, err := Decimal("not a number").Float64(); err == nil {
		t.Error("Float64() accepted a non-numeric decimal literal")
	}
	if _, err := NewDecimal("nonsense"); err == nil {
		t.Error("NewDecimal accepted a non-numeric literal")
	}
	// The literal survives the round trip through the wire form exactly,
	// which is the reason the type exists.
	big, err := NewDecimal("123456789012345678901234567890.5")
	if err != nil {
		t.Fatalf("NewDecimal(big): %v", err)
	}
	if string(big) != "123456789012345678901234567890.5" {
		t.Errorf("the literal was rewritten to %q", string(big))
	}
}

// TestArrayTypeName pins the declared ArrayOf<X> name each array reports
// — the value that becomes its xsi:type on the wire.
func TestArrayTypeName(t *testing.T) {
	for _, tc := range []struct {
		a    Array
		want string
	}{
		{NewInt32Array(nil), "ArrayOfInt"},
		{NewFloat64Array(nil), "ArrayOfDouble"},
		{NewStringArray(nil), "ArrayOfString"},
		{NewAnyArray(nil), "ArrayOfAnyType"},
	} {
		got := tc.a.TypeName()
		if got.Local != tc.want {
			t.Errorf("TypeName().Local = %q, want %q", got.Local, tc.want)
		}
		if got.Space != Namespace {
			t.Errorf("TypeName().Space = %q, want the OPC XML-DA namespace", got.Space)
		}
	}
}
