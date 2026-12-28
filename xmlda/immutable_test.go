package xmlda

import (
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/internal/valuecheck"
)

// scribble changes everything that can be reached from v without the variable
// v itself: the elements of slices, the entries of maps and what pointers point
// to. It returns how much that was. A Value or Array in there cannot be changed
// but replaced.
func scribble(v reflect.Value) (changed int) {
	switch v.Kind() {
	case reflect.Slice:
		for i := range v.Len() {
			changed += 1 + scribble(v.Index(i))
			v.Index(i).Set(reflect.ValueOf(other(v.Index(i).Interface())).Convert(v.Type().Elem()))
		}
	case reflect.Map:
		for _, k := range v.MapKeys() {
			v.SetMapIndex(k, reflect.ValueOf(other(v.MapIndex(k).Interface())))
			changed++
		}
		if !v.IsNil() {
			v.SetMapIndex(reflect.ValueOf("bad prefix"), reflect.ValueOf("urn:x"))
		}
	case reflect.Pointer:
		if !v.IsNil() {
			v.Elem().Set(reflect.ValueOf(other(v.Elem().Interface())))
			changed++
		}
	case reflect.Struct:
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
				changed += scribble(v.Field(i))
			}
		}
	}
	return changed
}

// other returns something of the type of x that differs from it.
func other(x any) any {
	switch x := x.(type) {
	case string:
		return x + "changed"
	case *string:
		return new("changed")
	case Decimal:
		return Decimal("99")
	case bool:
		return !x
	case time.Time:
		return x.Add(time.Hour)
	case Value:
		return NewString("changed")
	}
	v := reflect.ValueOf(x)
	return reflect.ValueOf(99).Convert(v.Type()).Interface()
}

// immutableValues returns a value of every kind, and for those that are made
// from a slice or map what each was made from. Every call returns new ones.
func immutableValues() (values map[string]Value, madeFrom map[string]any) {
	values, madeFrom = map[string]Value{}, map[string]any{}
	add := func(name string, from any, v Value) { values[name], madeFrom[name] = v, from }
	array := func(from any, a Array) { add(fmt.Sprintf("%T", from), from, NewArrayValue(a)) }
	raw := func() (RawValue, Value) {
		r := RawValue{TypeName: QName{"urn:v", "T"}, InnerXML: []byte("<q:a>1</q:a>"), Namespaces: map[string]string{"q": "urn:q"}}
		// The hook takes over what it gets, as the only one: the decoder
		// has just made it.
		var v Value
		valuecheck.SetRaw(&v, r)
		return r, v
	}

	b := []byte{1, 2}
	add("base64Binary", b, NewBytes(b))
	i8, i16, u16 := []int8{1, 2}, []int16{1, 2}, []uint16{1, 2}
	i32, u32, i64, u64 := []int32{1, 2}, []uint32{1, 2}, []int64{1, 2}, []uint64{1, 2}
	array(i8, NewInt8Array(i8))
	array(i16, NewInt16Array(i16))
	array(u16, NewUint16Array(u16))
	array(i32, NewInt32Array(i32))
	array(u32, NewUint32Array(u32))
	array(i64, NewInt64Array(i64))
	array(u64, NewUint64Array(u64))
	f32, f64, dec, bools := []float32{1, 2}, []float64{1, 2}, []Decimal{"1", "2"}, []bool{true, false}
	array(f32, NewFloat32Array(f32))
	array(f64, NewFloat64Array(f64))
	array(dec, NewDecimalArray(dec))
	array(bools, NewBoolArray(bools))
	times := []time.Time{time.Unix(1, 0), time.Unix(2, 0)}
	array(times, NewDateTimeArray(times))
	texts, full, gaps := []string{"a", "b"}, []*string{new("a"), new("b")}, []*string{new("a"), nil}
	array(texts, NewStringArray(texts))
	add("full []*string", full, NewArrayValue(NewNullableStringArray(full)))
	add("[]*string with a gap", gaps, NewArrayValue(NewNullableStringArray(gaps)))
	_, vendor := raw()
	anys := []Value{NewBytes([]byte{1}), vendor, NewArrayValue(NewAnyArray([]Value{vendor}))}
	array(anys, NewAnyArray(anys))

	add("vendor's type", nil, vendor)
	add("quality", nil, NewQualityValue(NewQuality(QualityBad, LimitLow, 7)))
	add("QName", nil, NewQNameValue(QName{"urn:q", "a"}))
	add("string", nil, NewString("a"))
	return values, madeFrom
}

// TestValue_DoesNotChangeWithWhatItWasMadeFrom: a backend may go on to use the
// slice it has made a value from.
func TestValue_DoesNotChangeWithWhatItWasMadeFrom(t *testing.T) {
	values, madeFrom := immutableValues()
	want, _ := immutableValues()
	for name, v := range values {
		if !v.Equal(want[name]) {
			t.Fatalf("%s: two of the same are not equal", name)
		}
		if madeFrom[name] == nil {
			continue
		}
		if scribble(reflect.ValueOf(madeFrom[name])) == 0 {
			t.Errorf("%s: nothing changed", name)
		}
		if !v.Equal(want[name]) {
			t.Errorf("%s: changed with what it was made from", name)
		}
	}
}

// TestValue_DoesNotChangeWithWhatItHandsOut calls every accessor of Value and
// Array, also one that is added later, and changes what it returns.
func TestValue_DoesNotChangeWithWhatItHandsOut(t *testing.T) {
	handedOut := map[string]bool{}
	want, _ := immutableValues()
	values, _ := immutableValues()
	for name, v := range values {
		var check func(t *testing.T, path string, of reflect.Value)
		check = func(t *testing.T, path string, of reflect.Value) {
			for m := range of.NumMethod() {
				method := of.Type().Method(m)
				if method.Type.NumIn() != 1 {
					continue
				}
				path := path + "." + method.Name
				for _, result := range of.Method(m).Call(nil) {
					if scribble(result) > 0 {
						handedOut[path] = true
					}
					switch {
					case result.Type() == reflect.TypeFor[Array]():
						check(t, path, result)
					case result.Type() == reflect.TypeFor[[]Value]():
						again, _ := of.Interface().(Array).Any()
						for _, elem := range again {
							check(t, "Value", reflect.ValueOf(elem))
						}
					}
				}
				if !v.Equal(want[name]) {
					t.Fatalf("%s hands out what the value consists of", path)
				}
			}
		}
		t.Run(name, func(t *testing.T) { check(t, "Value", reflect.ValueOf(v)) })
	}
	t.Log(handedOut)
	for _, path := range []string{"Bytes", "Raw", "Array.Int8s", "Array.Int16s", "Array.Uint16s", "Array.Int32s", "Array.Uint32s",
		"Array.Int64s", "Array.Uint64s", "Array.Float32s", "Array.Float64s", "Array.Decimals", "Array.Bools", "Array.Strings",
		"Array.NullableStrings", "Array.DateTimes", "Array.Any", "Array.NumericFloat64s"} {
		if !handedOut["Value."+path] {
			t.Errorf("nothing that Value.%s returned was changed", path)
		}
	}
}
