package xmlda

import (
	"errors"
	"math"
	"math/big"
	"math/rand/v2"
	"strings"
	"testing"
)

// The tests in this file hold ConvertTo against a second implementation of
// its rules in exact arithmetic (math/big), which shares no code with it. It
// comes from an independent review, so it also is a second reading of them.

// integerRanges are the bounds of the integer types (XML Schema Part 2
// §3.3.16 to §3.3.24).
var integerRanges = map[ScalarType][2]string{
	TypeByte: {"-128", "127"}, TypeShort: {"-32768", "32767"}, TypeInt: {"-2147483648", "2147483647"},
	TypeLong:         {"-9223372036854775808", "9223372036854775807"},
	TypeUnsignedByte: {"0", "255"}, TypeUnsignedShort: {"0", "65535"}, TypeUnsignedInt: {"0", "4294967295"},
	TypeUnsignedLong: {"0", "18446744073709551615"},
}

func bigInt(t *testing.T, s string) *big.Int {
	t.Helper()
	i, ok := new(big.Int).SetString(s, 10)
	if !ok {
		t.Fatalf("%q is no integer", s)
	}
	return i
}

// roundHalfEven returns the integer nearest to r, the even one of two.
func roundHalfEven(r *big.Rat) *big.Int {
	two := big.NewInt(2)
	n := new(big.Int).Mul(r.Num(), two)
	n.Add(n, r.Denom())
	d := new(big.Int).Mul(r.Denom(), two)
	q, m := new(big.Int), new(big.Int)
	q.DivMod(n, d, m) // floor(r + 1/2), as d > 0
	if m.Sign() == 0 && q.Bit(0) == 1 {
		q.Sub(q, big.NewInt(1))
	}
	return q
}

// exactNumber is the number v stands for: r, unless v is NaN or infinite.
func exactNumber(t *testing.T, v Value) (r *big.Rat, special float64) {
	t.Helper()
	switch x := v.scalar.(type) {
	case float32:
		return exactNumber(t, NewFloat64(float64(x)))
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return nil, x
		}
		return new(big.Rat).SetFloat64(x), 0
	case bool:
		if x {
			return big.NewRat(1, 1), 0
		}
		return new(big.Rat), 0
	}
	r, ok := new(big.Rat).SetString(literalOf(t, v))
	if !ok {
		t.Fatalf("%s %q is no number", v.typ, literalOf(t, v))
	}
	return r, 0
}

// checkConversion compares src.ConvertTo(target) with the oracle. src is a
// number or a boolean.
func checkConversion(t *testing.T, src Value, target ScalarType) {
	t.Helper()
	got, err := src.ConvertTo(target)
	fail := func(want string) {
		t.Helper()
		t.Errorf("%s %.80s to %s: got %v, %v; want %s", src.typ, literalOf(t, src), target, got.scalar, err, want)
	}
	wantError := func(reason error) {
		t.Helper()
		var ce *ConversionError
		if !errors.Is(err, reason) || !errors.As(err, &ce) || got.IsValid() {
			fail(reason.Error())
		}
	}
	if src.typ == target {
		if err != nil || !got.Equal(src) {
			fail("the value itself")
		}
		return
	}

	r, special := exactNumber(t, src)
	bounds, integer := integerRanges[target]
	switch {
	case integer:
		if r == nil {
			wantError(ErrValueOutOfRange)
			return
		}
		want := roundHalfEven(r)
		if want.Cmp(bigInt(t, bounds[0])) < 0 || want.Cmp(bigInt(t, bounds[1])) > 0 {
			wantError(ErrValueOutOfRange)
		} else if err != nil || got.typ != target || literalOf(t, got) != want.String() {
			fail(want.String())
		}
	case target == TypeFloat || target == TypeDouble:
		want := special
		if r != nil {
			if target == TypeFloat {
				f, _ := r.Float32()
				want = float64(f)
			} else {
				want, _ = r.Float64()
			}
			if math.IsInf(want, 0) {
				wantError(ErrValueOutOfRange)
				return
			}
		}
		f, ok := got.NumericAsFloat64()
		if err != nil || !ok || got.typ != target || f != want && !(math.IsNaN(f) && math.IsNaN(want)) {
			fail(literalOf(t, NewFloat64(want)))
		}
	case target == TypeBoolean:
		if math.IsNaN(special) {
			wantError(ErrValueOutOfRange)
		} else if b, e := got.Bool(); err != nil || e != nil || b != (r == nil || r.Sign() != 0) {
			fail("whether it is not 0")
		}
	case target == TypeDecimal && r == nil:
		wantError(ErrValueOutOfRange)
	case target == TypeDecimal || target == TypeString:
		if err != nil || got.typ != target || got.CheckEncodable() != nil {
			fail("a " + string(target))
		} else if back, e := got.ConvertTo(src.typ); e != nil || !back.Equal(src) {
			fail("one that converts back")
		}
	default:
		wantError(ErrNotConvertible)
	}
}

// boundaryNumbers are the values next to which something changes: a type
// ends, a rounding goes the other way, or a representation switches.
func boundaryNumbers(t *testing.T) []Value {
	t.Helper()
	values := []Value{NewBool(true), NewBool(false)}
	for _, f := range []float64{0, math.Copysign(0, -1), .1, .5, 1.5, 2.5, -.5, -1.5, -2.5, 0.49999999999999994,
		1e-4, 9.99e-5, 1e20, 9.99e20, 1e21, math.MaxFloat64, -math.MaxFloat64, math.SmallestNonzeroFloat64, 5e-310,
		math.MaxFloat32, 3.4028235677973362e38, 3.4028235677973366e38, math.SmallestNonzeroFloat32,
		math.Inf(1), math.Inf(-1), math.NaN(), 1 << 53, 1<<53 + 2, 1 << 63, -(1 << 63), 1 << 64, 18446744073709549568, 9223372036854774784} {
		values = append(values, NewFloat64(f), NewFloat32(float32(f)))
	}
	for _, bounds := range integerRanges {
		for _, bound := range bounds {
			for d := int64(-1); d <= 1; d++ {
				i := new(big.Int).Add(bigInt(t, bound), big.NewInt(d))
				for _, fraction := range []string{"", ".", ".5", ".50000000000000000000000001", ".4999999999999999999999"} {
					values = append(values, NewDecimalValue(Decimal(i.String()+fraction)))
				}
				f, _ := new(big.Float).SetInt(i).Float64()
				values = append(values, NewFloat64(f), NewFloat64(f+.5), NewFloat64(f-.5), NewFloat32(float32(f)))
				if i.IsInt64() {
					n := i.Int64()
					values = append(values, NewInt64(n), NewInt32(int32(n)), NewInt16(int16(n)), NewInt8(int8(n)))
				}
				if i.IsUint64() {
					n := i.Uint64()
					values = append(values, NewUint64(n), NewUint32(uint32(n)), NewUint16(uint16(n)), NewUint8(uint8(n)))
				}
			}
		}
	}
	zeros := strings.Repeat("0", 400)
	for _, s := range []string{"-0", "+0", "0.0", "-0.0", "+5", ".5", "-.5", "5.", "2.50", "007", "1" + zeros, "0." + zeros + "1",
		"340282356779733660000000000000000000000"} {
		values = append(values, NewDecimalValue(Decimal(s)))
	}
	return values
}

func TestConvertTo_BoundaryMatrix(t *testing.T) {
	for _, v := range boundaryNumbers(t) {
		for _, target := range conversionTargets {
			checkConversion(t, v, target)
		}
	}
}

func TestConvertTo_RandomNumbers(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2)) // the same numbers every time
	for range 5000 {
		n := r.Uint64() >> (r.Uint() % 64)
		thousandths := big.NewRat(int64(n>>1), 1000).FloatString(int(r.Uint() % 6))
		for _, v := range []Value{
			NewInt64(int64(n)), NewInt32(int32(n)), NewInt16(int16(n)), NewInt8(int8(n)),
			NewUint64(n), NewUint32(uint32(n)), NewUint16(uint16(n)), NewUint8(uint8(n)),
			NewFloat64(math.Float64frombits(r.Uint64())), NewFloat32(math.Float32frombits(r.Uint32())),
			NewFloat64(float64(int64(n)) / float64(int(1)<<(r.Uint()%20))), NewDecimalValue(Decimal(thousandths)),
		} {
			checkConversion(t, v, TypeString)
			checkConversion(t, v, conversionTargets[r.IntN(len(conversionTargets))])
		}
	}
}

// TestConvertTo_ForeignNumberLiterals: spellings of a number or a boolean
// that other languages accept and XML Schema does not.
func TestConvertTo_ForeignNumberLiterals(t *testing.T) {
	numbers := []ScalarType{TypeFloat, TypeDouble, TypeDecimal, TypeBoolean}
	for target := range integerRanges {
		numbers = append(numbers, target)
	}
	for _, s := range []string{"", " ", "0x10", "0b1", "1_000", "TRUE", "True", "t", "\u0665", "\uff11", "\u00a05", "\u20035", "+", "-", ".",
		"Infinity", "inf", "+INF", "nan", "1,5", "5\x00", "1e", "e5", "--5", "5 5"} {
		for _, target := range numbers {
			if got, err := NewString(s).ConvertTo(target); !errors.Is(err, ErrNotConvertible) {
				t.Errorf("%q to %s: %v, %v; want ErrNotConvertible", s, target, got.scalar, err)
			}
		}
	}
}
