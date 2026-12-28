package xmlda

import (
	"encoding/base64"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/internal/lexical"
)

var conversionTargets = []ScalarType{
	TypeByte, TypeShort, TypeInt, TypeLong, TypeUnsignedByte, TypeUnsignedShort, TypeUnsignedInt, TypeUnsignedLong,
	TypeFloat, TypeDouble, TypeDecimal, TypeBoolean, TypeString,
	TypeDateTime, TypeTime, TypeDate, TypeDuration, TypeBase64Binary, TypeQName,
}

// literalOf is what is sent for v, for a readable comparison.
func literalOf(t *testing.T, v Value) string {
	t.Helper()
	if v.Type() == TypeQName || v.Kind() != KindScalar {
		return "?"
	}
	switch val := v.scalar.(type) {
	case string:
		return val
	case Decimal:
		return string(val)
	case float32:
		return lexical.FormatFloat(float64(val), 32)
	case float64:
		return lexical.FormatFloat(val, 64)
	case []byte:
		return base64.StdEncoding.EncodeToString(val)
	case time.Time:
		switch v.typ {
		case TypeTime:
			return lexical.FormatTime(val)
		case TypeDate:
			return lexical.FormatDate(val)
		}
		return lexical.FormatDateTime(val)
	}
	return fmt.Sprint(v.scalar) // a boolean or an integer
}

// TestConvertTo_Matrix has every source type of §2.7.1 and, for each target
// type, the literal it becomes, "range" or, if a target is not listed, that
// there is no conversion.
func TestConvertTo_Matrix(t *testing.T) {
	const rng = "range"
	numbers := func(want string, except map[ScalarType]string) map[ScalarType]string {
		out := map[ScalarType]string{}
		for _, target := range conversionTargets[:11] {
			out[target] = want
		}
		for k, v := range except {
			out[k] = v
		}
		return out
	}
	at := time.Date(2026, 3, 14, 15, 9, 26, 500_000_000, time.UTC)
	for name, tc := range map[string]struct {
		in   Value
		want map[ScalarType]string
	}{
		"byte": {NewInt8(-7), numbers("-7", map[ScalarType]string{
			TypeUnsignedByte: rng, TypeUnsignedShort: rng, TypeUnsignedInt: rng, TypeUnsignedLong: rng, TypeBoolean: "true", TypeString: "-7"})},
		"short":         {NewInt16(7), numbers("7", map[ScalarType]string{TypeBoolean: "true", TypeString: "7"})},
		"int":           {NewInt32(300), numbers("300", map[ScalarType]string{TypeByte: rng, TypeUnsignedByte: rng, TypeBoolean: "true", TypeString: "300"})},
		"long":          {NewInt64(0), numbers("0", map[ScalarType]string{TypeBoolean: "false", TypeString: "0"})},
		"unsignedByte":  {NewUint8(200), numbers("200", map[ScalarType]string{TypeByte: rng, TypeBoolean: "true", TypeString: "200"})},
		"unsignedShort": {NewUint16(1), numbers("1", map[ScalarType]string{TypeBoolean: "true", TypeString: "1"})},
		"unsignedInt":   {NewUint32(1), numbers("1", map[ScalarType]string{TypeBoolean: "true", TypeString: "1"})},
		"unsignedLong": {NewUint64(math.MaxUint64), map[ScalarType]string{
			TypeByte: rng, TypeShort: rng, TypeInt: rng, TypeLong: rng, TypeUnsignedByte: rng, TypeUnsignedShort: rng, TypeUnsignedInt: rng,
			TypeUnsignedLong: "18446744073709551615", TypeFloat: "1.8446744e+19", TypeDouble: "1.8446744073709552e+19",
			TypeDecimal: "18446744073709551615", TypeBoolean: "true", TypeString: "18446744073709551615"}},
		"float": {NewFloat32(2.5), numbers("2", map[ScalarType]string{
			TypeFloat: "2.5", TypeDouble: "2.5", TypeDecimal: "2.5", TypeBoolean: "true", TypeString: "2.5"})},
		"double": {NewFloat64(-1.5), map[ScalarType]string{
			TypeByte: "-2", TypeShort: "-2", TypeInt: "-2", TypeLong: "-2",
			TypeUnsignedByte: rng, TypeUnsignedShort: rng, TypeUnsignedInt: rng, TypeUnsignedLong: rng,
			TypeFloat: "-1.5", TypeDouble: "-1.5", TypeDecimal: "-1.5", TypeBoolean: "true", TypeString: "-1.5"}},
		"NaN": {NewFloat64(math.NaN()), numbers(rng, map[ScalarType]string{
			TypeFloat: "NaN", TypeDouble: "NaN", TypeBoolean: rng, TypeString: "NaN"})},
		"INF": {NewFloat32(float32(math.Inf(1))), numbers(rng, map[ScalarType]string{
			TypeFloat: "INF", TypeDouble: "INF", TypeBoolean: "true", TypeString: "INF"})},
		"decimal": {NewDecimalValue("+03.50"), numbers("4", map[ScalarType]string{
			TypeFloat: "3.5", TypeDouble: "3.5", TypeDecimal: "+03.50", TypeBoolean: "true", TypeString: "+03.50"})},
		"boolean": {NewBool(true), numbers("1", map[ScalarType]string{TypeBoolean: "true", TypeString: "true"})},
		"string with a number": {NewString(" 12\n"), numbers("12", map[ScalarType]string{
			TypeString: " 12\n"})},
		"string with a boolean":  {NewString("true"), map[ScalarType]string{TypeBoolean: "true", TypeString: "true"}},
		"string with a dateTime": {NewString("2026-03-14T15:09:26"), map[ScalarType]string{TypeDateTime: "2026-03-14T15:09:26.000Z", TypeString: "2026-03-14T15:09:26"}},
		"string with a time":     {NewString("15:09:26"), map[ScalarType]string{TypeTime: "15:09:26", TypeString: "15:09:26"}},
		"string with a date":     {NewString("2026-03-14+01:00"), map[ScalarType]string{TypeDate: "2026-03-14+01:00", TypeString: "2026-03-14+01:00"}},
		"string with a duration": {NewString("P1D"), map[ScalarType]string{TypeDuration: "P1D", TypeString: "P1D"}},
		"empty string":           {NewString(""), map[ScalarType]string{TypeString: ""}},
		"dateTime":               {NewDateTime(at), map[ScalarType]string{TypeDateTime: "2026-03-14T15:09:26.500Z", TypeString: "2026-03-14T15:09:26.500Z"}},
		"time":                   {NewTime(at), map[ScalarType]string{TypeTime: "15:09:26.5Z", TypeString: "15:09:26.5Z"}},
		"date":                   {NewDate(at.In(NoTimezone)), map[ScalarType]string{TypeDate: "2026-03-14", TypeString: "2026-03-14"}},
		"duration":               {durationValue("PT1H"), map[ScalarType]string{TypeDuration: "PT1H", TypeString: "PT1H"}},
		"base64Binary":           {NewBytes([]byte("1")), map[ScalarType]string{TypeBase64Binary: "MQ=="}},
		"QName":                  {NewQNameValue(QName{"urn:v", "a"}), map[ScalarType]string{TypeQName: "?"}},
		"array":                  {NewArrayValue(NewInt32Array([]int32{1})), nil},
		"quality":                {NewQualityValue(NewGoodQuality()), nil},
		"never constructed":      {Value{}, nil},
		"no decimal":             {NewDecimalValue("x"), map[ScalarType]string{TypeDecimal: "x"}},
	} {
		for _, target := range append(conversionTargets, TypeAnyType, "unknown", "") {
			want, convertible := tc.want[target]
			got, err := tc.in.ConvertTo(target)
			switch {
			case !convertible || want == rng:
				reason := map[bool]error{true: ErrValueOutOfRange, false: ErrNotConvertible}[convertible]
				var ce *ConversionError
				if !errors.Is(err, reason) || !errors.As(err, &ce) || ce.From != tc.in.TypeName() || ce.To != target || got.IsValid() {
					t.Errorf("%s to %q: got %+v, %v; want %v", name, target, got, err, reason)
				}
			case err != nil:
				t.Errorf("%s to %s: %v, want %s", name, target, err, want)
			case got.Type() != target || got.TypeName().Local != string(target) || literalOf(t, got) != want:
				t.Errorf("%s to %s: got %s %q, want %q", name, target, got.TypeName(), literalOf(t, got), want)
			case got.CheckEncodable() != nil && name != "no decimal":
				t.Errorf("%s to %s cannot be sent: %v", name, target, got.CheckEncodable())
			}
		}
	}
}

// TestConvertTo_Nil: a missing value has nothing to convert.
func TestConvertTo_Nil(t *testing.T) {
	null := NewNil(QName{XSDNamespace, "int"})
	for _, target := range []ScalarType{TypeInt, TypeLong, TypeString} { // its own type first
		if got, err := null.ConvertTo(target); !errors.Is(err, ErrNotConvertible) || got.IsValid() {
			t.Errorf("to %s: %+v, %v; want ErrNotConvertible", target, got, err)
		}
	}
}

// TestConvertTo_Literals covers the forms of a literal that differ between
// Go and XML Schema, and what a number looks like as a string.
func TestConvertTo_Literals(t *testing.T) {
	for _, tc := range []struct {
		in     Value
		target ScalarType
		want   any // a string, or the error
	}{
		{NewFloat64(0), TypeString, "0"},
		{NewFloat64(math.Copysign(0, -1)), TypeString, "-0"},
		{NewFloat64(1.5), TypeString, "1.5"},
		{NewFloat64(1234567.25), TypeString, "1234567.25"},
		{NewFloat64(0.0001), TypeString, "0.0001"},
		{NewFloat64(0.00001), TypeString, "1e-05"},
		{NewFloat64(123456789012345680000), TypeString, "123456789012345680000"},
		{NewFloat64(-1e21), TypeString, "-1e+21"},
		{NewFloat64(100), TypeString, "100"},
		{NewFloat64(1.25e-7), TypeString, "1.25e-07"},
		{NewFloat64(math.MaxFloat64), TypeString, "1.7976931348623157e+308"},
		{NewFloat32(0.1), TypeString, "0.1"},
		{NewFloat32(float32(math.Inf(-1))), TypeString, "-INF"},
		{NewDecimalValue("-0.00"), TypeString, "-0.00"},
		{NewDecimalValue("-012."), TypeString, "-012."},
		{NewDecimalValue("2"), TypeString, "2"},
		{NewDecimalValue("2.50"), TypeString, "2.50"},
		{NewDecimalValue("0.000"), TypeBoolean, "false"},
		{NewDecimalValue("-.001"), TypeBoolean, "true"},
		{NewFloat32(0.1), TypeDecimal, "0.1"},
		{NewFloat64(1e21), TypeDecimal, "1000000000000000000000"},
		{NewInt64(math.MinInt64), TypeDecimal, "-9223372036854775808"},
		{NewInt64(math.MinInt64), TypeDouble, "-9.223372036854776e+18"},
		// Rounded to double first, this would become 2^60.
		{NewInt64(1<<60 + 1<<36 + 1), TypeFloat, "1.1529216e+18"},
		{NewString("+5"), TypeUnsignedByte, "5"},
		{NewString("-0"), TypeUnsignedByte, "0"},
		{NewString("-1"), TypeUnsignedLong, ErrValueOutOfRange},
		{NewString("-9223372036854775808"), TypeLong, "-9223372036854775808"},
		{NewString("99999999999999999999"), TypeInt, ErrValueOutOfRange},
		{NewString("2.0"), TypeInt, ErrNotConvertible},
		{NewString("1_000"), TypeInt, ErrNotConvertible},
		{NewString("0x10"), TypeInt, ErrNotConvertible},
		{NewString("+-1"), TypeInt, ErrNotConvertible},
		{NewString("1\u00a0"), TypeInt, ErrNotConvertible},
		{NewString("0x1p4"), TypeDouble, ErrNotConvertible},
		{NewString("infinity"), TypeDouble, ErrNotConvertible},
		{NewString("+INF"), TypeDouble, ErrNotConvertible},
		{NewString("-INF"), TypeFloat, "-INF"},
		{NewString("1e39"), TypeFloat, ErrValueOutOfRange},
		{NewString("1E400"), TypeDouble, ErrValueOutOfRange},
		{NewString("1e2"), TypeDecimal, ErrNotConvertible},
		{NewString("TRUE"), TypeBoolean, ErrNotConvertible},
		{NewString("2"), TypeBoolean, ErrNotConvertible},
		{NewString("2026-03-14"), TypeDateTime, ErrNotConvertible},
		{NewString("0000-01-01T00:00:00Z"), TypeDateTime, ErrNotConvertible},
		{NewString("2026-02-30"), TypeDate, ErrNotConvertible},
		{NewString("2026-03-14+15:00"), TypeDate, ErrNotConvertible},
		{NewString("15:09:26,5"), TypeTime, ErrNotConvertible},
		{NewString("1 day"), TypeDuration, ErrNotConvertible},
	} {
		got, err := tc.in.ConvertTo(tc.target)
		if want, ok := tc.want.(error); ok {
			if !errors.Is(err, want) {
				t.Errorf("%s %q to %s: %v, want %v", tc.in.TypeName(), literalOf(t, tc.in), tc.target, err, want)
			}
		} else if err != nil || literalOf(t, got) != tc.want {
			t.Errorf("%s %q to %s: %+v, %v; want %s", tc.in.TypeName(), literalOf(t, tc.in), tc.target, got, err, tc.want)
		}
	}
	_, err := NewString("secret").ConvertTo(TypeInt)
	if strings.Contains(err.Error(), "secret") {
		t.Errorf("the error shows the value: %v", err)
	}
}

// TestConvertTo_RoundTrip: every value that converts to a string or, if it
// is a number, to a decimal comes back unchanged.
func TestConvertTo_RoundTrip(t *testing.T) {
	at := time.Date(2026, 3, 14, 15, 9, 26, 123_000_000, time.UTC)
	clock := time.Date(0, 1, 1, 15, 9, 26, 123_000_000, time.UTC) // as a literal without a date is read
	numbers := []Value{
		NewInt8(-128), NewInt16(-32768), NewInt32(math.MinInt32), NewInt64(math.MinInt64), NewInt64(math.MaxInt64),
		NewUint8(255), NewUint16(65535), NewUint32(math.MaxUint32), NewUint64(math.MaxUint64),
		NewFloat32(0.1), NewFloat32(math.MaxFloat32), NewFloat32(math.SmallestNonzeroFloat32), NewFloat64(-0.1), NewFloat64(1.0 / 3),
		NewFloat64(math.MaxFloat64), NewFloat64(math.SmallestNonzeroFloat64), NewDecimalValue("-123456789012345678901234567890.123"),
		NewBool(true), NewBool(false),
	}
	others := []Value{
		NewFloat64(math.NaN()), NewFloat64(math.Inf(1)), NewFloat32(float32(math.Inf(-1))),
		NewDateTime(at), NewTime(clock), NewTime(clock.In(NoTimezone)), NewDate(at.Truncate(24 * time.Hour)), durationValue("P1Y2DT3.5S"),
	}
	check := func(v Value, via ScalarType) {
		there, err := v.ConvertTo(via)
		if err != nil {
			t.Errorf("%s %q to %s: %v", v.TypeName(), literalOf(t, v), via, err)
			return
		}
		if back, err := there.ConvertTo(v.Type()); err != nil || !back.Equal(v) {
			t.Errorf("%s %q via %s %q: got %+v, %v", v.TypeName(), literalOf(t, v), via, literalOf(t, there), back, err)
		}
	}
	for _, v := range numbers {
		check(v, TypeString)
		check(v, TypeDecimal)
	}
	for _, v := range others {
		check(v, TypeString)
	}
}
