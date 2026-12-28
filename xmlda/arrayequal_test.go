package xmlda

import (
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/internal/valuecheck"
)

// arraysOfEveryType returns for each element type two arrays with the same
// elements, each with a slice of its own, and one in which the last is another.
func arraysOfEveryType(t *testing.T) map[string][3]Value {
	t.Helper()
	a, b, c := "a", "a", "c"
	at := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	out := map[string][3]Value{}
	add := func(name string, make func(last bool) Array) {
		out[name] = [3]Value{NewArrayValue(make(false)), NewArrayValue(make(false)), NewArrayValue(make(true))}
	}
	add("byte", func(l bool) Array { return NewInt8Array([]int8{1, pick[int8](l, 3, 2)}) })
	add("short", func(l bool) Array { return NewInt16Array([]int16{1, pick[int16](l, 3, 2)}) })
	add("unsignedShort", func(l bool) Array { return NewUint16Array([]uint16{1, pick[uint16](l, 3, 2)}) })
	add("int", func(l bool) Array { return NewInt32Array([]int32{1, pick[int32](l, 3, 2)}) })
	add("unsignedInt", func(l bool) Array { return NewUint32Array([]uint32{1, pick[uint32](l, 3, 2)}) })
	add("long", func(l bool) Array { return NewInt64Array([]int64{1, pick[int64](l, 3, 2)}) })
	add("unsignedLong", func(l bool) Array { return NewUint64Array([]uint64{1, pick[uint64](l, 3, 2)}) })
	add("float", func(l bool) Array { return NewFloat32Array([]float32{1, pick[float32](l, 3, 2)}) })
	add("double", func(l bool) Array { return NewFloat64Array([]float64{1, pick[float64](l, 3, 2)}) })
	add("decimal", func(l bool) Array { return NewDecimalArray([]Decimal{"1", pick[Decimal](l, "3", "2")}) })
	add("boolean", func(l bool) Array { return NewBoolArray([]bool{true, l}) })
	add("string", func(l bool) Array { return NewStringArray([]string{"a", pick(l, "c", "b")}) })
	add("nullable string", func(l bool) Array { return NewNullableStringArray([]*string{nil, pick(l, &c, &a)}) })
	add("dateTime", func(l bool) Array { return NewDateTimeArray([]time.Time{at, pick(l, at.Add(1), at)}) })
	add("anyType", func(l bool) Array {
		return NewAnyArray([]Value{NewInt32(1), NewArrayValue(NewStringArray([]string{pick(l, c, b)}))})
	})
	return out
}

func pick[T any](first bool, a, b T) T {
	if first {
		return a
	}
	return b
}

// TestArrayEqual_CopiesNothing: the subscription engine compares each item's
// value at every poll. A copy of both arrays took 94 ms and 22 MB for 50,000
// elements of any type.
func TestArrayEqual_CopiesNothing(t *testing.T) {
	for name, v := range arraysOfEveryType(t) {
		if !v[0].Equal(v[1]) || !v[1].Equal(v[0]) {
			t.Errorf("%s: arrays with the same elements are not equal", name)
		}
		if v[0].Equal(v[2]) || v[2].Equal(v[0]) {
			t.Errorf("%s: arrays with another last element are equal", name)
		}
		if n := testing.AllocsPerRun(10, func() { v[0].Equal(v[1]) }); n > 0 {
			t.Errorf("%s: comparing takes %v allocations", name, n)
		}
	}
}

// TestArrayEqual_SameElements: what a backend keeps and returns again and again
// is not looked at again. ElementsOf must tell that apart from everything else.
func TestArrayEqual_SameElements(t *testing.T) {
	compared := 0
	count := func(n int) { compared += n }
	valuecheck.Compared.Store(&count)
	defer valuecheck.Compared.Store(nil)
	for name, v := range arraysOfEveryType(t) {
		compared = 0
		same := v[0]
		if !v[0].Equal(same) || compared != 0 {
			t.Errorf("%s: a value compared with itself: %d elements were looked at", name, compared)
		}
		if of := valuecheck.ElementsOf(&v[0]); of == nil || of != valuecheck.ElementsOf(&same) || of == valuecheck.ElementsOf(&v[1]) {
			t.Errorf("%s: ElementsOf does not identify the elements", name)
		}
	}
	for name, v := range map[string]Value{"int": NewInt32(1), "empty": NewArrayValue(NewInt32Array(nil)), "zero": {}} {
		if of := valuecheck.ElementsOf(&v); of != nil {
			t.Errorf("%s: ElementsOf = %v, want nil", name, of)
		}
	}
}

func TestNumericFloat64s_EveryType(t *testing.T) {
	numbers := map[string]bool{"byte": true, "short": true, "unsignedShort": true, "int": true, "unsignedInt": true, "long": true,
		"unsignedLong": true, "float": true, "double": true, "decimal": true}
	for name, v := range arraysOfEveryType(t) {
		a, err := v[0].Array()
		if err != nil {
			t.Fatal(err)
		}
		got, ok := a.NumericFloat64s()
		if ok != numbers[name] || ok && (len(got) != 2 || got[0] != 1 || got[1] != 2) || !ok && got != nil {
			t.Errorf("%s: %v, %v", name, got, ok)
		}
	}
	if _, ok := NewDecimalArray([]Decimal{"x"}).NumericFloat64s(); ok {
		t.Error("a decimal that is none was converted")
	}
	if got, ok := NewStringArray(nil).NumericFloat64s(); !ok || len(got) != 0 {
		t.Errorf("an empty array: %v, %v", got, ok)
	}
}
