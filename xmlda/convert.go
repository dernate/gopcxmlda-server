package xmlda

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// The two reasons for which ConvertTo fails, for use with errors.Is. A
// server reports the first as ErrBadType and the second as ErrRange.
var (
	// ErrNotConvertible means that there is no conversion between the two
	// types, or that a string is no literal of the wanted type.
	ErrNotConvertible = errors.New("not convertible")
	// ErrValueOutOfRange means that the types convert, but that the wanted
	// type has no counterpart for this particular value.
	ErrValueOutOfRange = errors.New("value out of range")
)

// ConversionError is the error of ConvertTo. It does not contain the value,
// which is process data and must not end up in a log.
type ConversionError struct {
	// From is the type the value has.
	From QName
	// To is the type it was to be converted to.
	To ScalarType
	// Err is ErrNotConvertible or ErrValueOutOfRange.
	Err error
}

// Error implements the error interface.
func (e *ConversionError) Error() string {
	return fmt.Sprintf("xmlda: cannot convert a value of type %s to %s: %v", e.From, e.To, e.Err)
}

// Unwrap returns e.Err, so that errors.Is finds the reason.
func (e *ConversionError) Unwrap() error { return e.Err }

// ConvertTo returns v as a value of the scalar type t. The server uses it for
// a client's ReqType (§3.1.3 p.29). A backend can use it for the opposite
// direction: "The server will attempt to convert the client's supplied value
// to the server's canonical representation of the data else return an
// E_BADTYPE error" (§3.4.1 p.53).
//
//	v, err := item.Value.ConvertTo(xmlda.TypeDouble) // the type of the item
//	switch {
//	case errors.Is(err, xmlda.ErrValueOutOfRange):
//		result.ResultID = xmlda.ErrRange
//	case err != nil:
//		result.ResultID = xmlda.ErrBadType
//	}
//
// A value that has the type t already is returned as it is, unless it is
// nil: a nil value is ErrNotConvertible whatever its type, so that without an
// error there always is a value. A backend for which a client's nil means
// something, such as clearing the item, has to ask IsNil first.
//
// Between different types these conversions exist, "numeric" being the
// integer types, float, double and decimal:
//
//	from \ to            numeric  boolean  string  dateTime, time, date, duration
//	numeric              yes      yes      yes     no
//	boolean              yes      -        yes     no
//	string               yes      yes      -       yes
//	dateTime, time,
//	date, duration       no       no       yes     no
//	base64Binary, QName  no       no       no      no
//
// Everything else is ErrNotConvertible: arrays, xsi:nil, qualities and
// vendor types included.
//
//   - numeric to an integer type: rounded to the nearest integer, and halfway
//     between two to the even one, so 2.5 becomes 2 and 3.5 becomes 4.
//     Whether the result fits is decided after rounding; if not, or if there
//     is no integer (NaN, INF), it is ErrValueOutOfRange.
//   - numeric to float and double: the nearest value of the type. A finite
//     number does not become INF but is ErrValueOutOfRange.
//   - float and double to decimal: the shortest number that identifies the
//     value, so the double 0.1 becomes 0.1. Going back yields the same value.
//     NaN and INF are ErrValueOutOfRange. Integers convert exactly.
//   - numeric to boolean: 0 is false and any other number true. NaN is
//     neither and therefore ErrValueOutOfRange.
//   - boolean to numeric: true is 1 and false is 0.
//   - integer and boolean to string: the digits, and "true" or "false".
//   - float and double to string: the shortest decimal number that identifies
//     the value in its own type, so 1.5, 100, and 0.1 for a float too. It has
//     an exponent only if the magnitude is less than 0.0001 or at least 1e21
//     (1.25e-07). The others are INF, -INF and NaN.
//   - decimal to string: the digits as the value holds them, so 2 stays "2"
//     and 2.50 stays "2.50".
//   - dateTime, time, date and duration to string: the literal that is sent
//     for the value. That of a dateTime is in UTC and in milliseconds.
//   - string to any of them: the string has to be a literal of the type,
//     apart from white space around it, or it is ErrNotConvertible. So "2.7"
//     does not convert to int, while "300" for byte is ErrValueOutOfRange.
//     For boolean these are "true", "false", "1" and "0". A dateTime
//     without a timezone is taken for UTC.
//
// Every string that results is a literal of the type it came from, and
// converting it back yields the same value, except that a dateTime has lost
// what is below a millisecond.
//
// Limitation: strings are the same for every locale, with a point as the
// decimal separator, whatever LocaleID a client asks for. The specification
// lets a server convert according to the locale (§3.4.1 p.53) but does not
// require it. A backend that wants to has to do so itself.
//
// The specification does not define any of this. It refers to "the OPC DA
// Custom Specification to see which conversions are supported" (§3.1.3 p.29),
// which was not available for this implementation. Where it was doubtful what
// a conversion should yield, there is none, because an error is easier to
// notice than an unexpected value.
func (v Value) ConvertTo(t ScalarType) (Value, error) {
	if v.kind == KindScalar && v.typ == t && v.IsValid() && !v.isNil {
		return v, nil
	}
	out, err := v.convertScalar(t)
	if err != nil {
		return Value{}, &ConversionError{From: v.typeName, To: t, Err: err}
	}
	return out, nil
}

// convertScalar is ConvertTo for a t that is not v's own type. Its error is
// ErrNotConvertible or ErrValueOutOfRange.
func (v Value) convertScalar(t ScalarType) (Value, error) {
	if v.kind != KindScalar || v.isNil || !v.IsValid() || unencodableScalar(v.scalar, v.typ) != "" {
		return Value{}, ErrNotConvertible
	}
	switch val := v.scalar.(type) {
	case string: // a string or a duration
		switch {
		case v.typ == TypeString:
			return stringTo(val, t)
		case t == TypeString:
			return NewString(val), nil
		}
	case time.Time:
		if t == TypeString {
			text, err := formatScalar(v.typ, val)
			if err != nil {
				return Value{}, ErrNotConvertible
			}
			return NewString(text), nil
		}
	case bool:
		switch {
		case t == TypeString:
			return NewString(strconv.FormatBool(val)), nil
		case val:
			return integerTo(false, 1, t)
		default:
			return integerTo(false, 0, t)
		}
	case Decimal:
		return decimalTo(val, t)
	case float32:
		return floatTo(float64(val), 32, t)
	case float64:
		return floatTo(val, 64, t)
	case int8:
		return signedTo(int64(val), t)
	case int16:
		return signedTo(int64(val), t)
	case int32:
		return signedTo(int64(val), t)
	case int64:
		return signedTo(val, t)
	case uint8:
		return integerTo(false, uint64(val), t)
	case uint16:
		return integerTo(false, uint64(val), t)
	case uint32:
		return integerTo(false, uint64(val), t)
	case uint64:
		return integerTo(false, val, t)
	}
	return Value{}, ErrNotConvertible
}

func signedTo(i int64, t ScalarType) (Value, error) {
	if i < 0 {
		return integerTo(true, -uint64(i), t) // also right for -2^63
	}
	return integerTo(false, uint64(i), t)
}

// integerTo converts an integer, given by its sign and its magnitude. It
// must not take a detour through float64, which is exact only up to 2^53.
func integerTo(negative bool, magnitude uint64, t ScalarType) (Value, error) {
	digits := func() string {
		s := strconv.FormatUint(magnitude, 10)
		if negative && magnitude != 0 {
			s = "-" + s
		}
		return s
	}
	sign := 1.0
	if negative {
		sign = -1
	}
	switch t {
	case TypeString:
		return NewString(digits()), nil
	case TypeDecimal:
		return NewDecimalValue(Decimal(digits())), nil
	case TypeBoolean:
		return NewBool(magnitude != 0), nil
	case TypeFloat:
		return NewFloat32(float32(sign) * float32(magnitude)), nil
	case TypeDouble:
		return NewFloat64(sign * float64(magnitude)), nil
	}

	var limit uint64 // of the magnitude
	switch t {
	case TypeByte:
		limit = math.MaxInt8
	case TypeShort:
		limit = math.MaxInt16
	case TypeInt:
		limit = math.MaxInt32
	case TypeLong:
		limit = math.MaxInt64
	case TypeUnsignedByte:
		limit = math.MaxUint8
	case TypeUnsignedShort:
		limit = math.MaxUint16
	case TypeUnsignedInt:
		limit = math.MaxUint32
	case TypeUnsignedLong:
		limit = math.MaxUint64
	default:
		return Value{}, ErrNotConvertible
	}
	if negative {
		switch t {
		case TypeByte, TypeShort, TypeInt, TypeLong:
			limit++ // there is one more negative number
		default:
			limit = 0
		}
	}
	if magnitude > limit {
		return Value{}, ErrValueOutOfRange
	}
	signed := int64(magnitude) // 2^63 becomes -2^63, which is its own negative
	if negative {
		signed = -signed
	}
	switch t {
	case TypeByte:
		return NewInt8(int8(signed)), nil
	case TypeShort:
		return NewInt16(int16(signed)), nil
	case TypeInt:
		return NewInt32(int32(signed)), nil
	case TypeLong:
		return NewInt64(signed), nil
	case TypeUnsignedByte:
		return NewUint8(uint8(magnitude)), nil
	case TypeUnsignedShort:
		return NewUint16(uint16(magnitude)), nil
	case TypeUnsignedInt:
		return NewUint32(uint32(magnitude)), nil
	default:
		return NewUint64(magnitude), nil
	}
}

func isInteger(t ScalarType) bool {
	switch t {
	case TypeByte, TypeShort, TypeInt, TypeLong,
		TypeUnsignedByte, TypeUnsignedShort, TypeUnsignedInt, TypeUnsignedLong:
		return true
	}
	return false
}

// floatTo converts a float (bitSize 32) or a double (64).
func floatTo(f float64, bitSize int, t ScalarType) (Value, error) {
	switch {
	case t == TypeString:
		return NewString(floatText(f, bitSize)), nil
	case t == TypeDouble:
		return NewFloat64(f), nil
	case t == TypeFloat:
		g := float32(f)
		if math.IsInf(float64(g), 0) && !math.IsInf(f, 0) {
			return Value{}, ErrValueOutOfRange
		}
		return NewFloat32(g), nil
	case t != TypeBoolean && t != TypeDecimal && !isInteger(t):
		return Value{}, ErrNotConvertible
	case math.IsNaN(f):
		return Value{}, ErrValueOutOfRange
	case t == TypeBoolean:
		return NewBool(f != 0), nil
	case math.IsInf(f, 0):
		return Value{}, ErrValueOutOfRange
	case t == TypeDecimal:
		return NewDecimalValue(Decimal(strconv.FormatFloat(f, 'f', -1, bitSize))), nil
	}
	f = math.RoundToEven(f)
	// The limit is 2^64, which float64 represents exactly, unlike 2^64-1.
	if math.Abs(f) >= 1<<64 {
		return Value{}, ErrValueOutOfRange
	}
	return integerTo(f < 0, uint64(math.Abs(f)), t)
}

// decimalTo converts d from its digits: a float64 in between would round to
// 53 bits, and a second rounding can yield another number.
func decimalTo(d Decimal, t ScalarType) (Value, error) {
	digits := strings.TrimPrefix(string(d), "+")
	digits, negative := strings.CutPrefix(digits, "-")
	integer, fraction, _ := strings.Cut(digits, ".")
	integer = strings.TrimLeft(integer, "0")
	fraction = strings.TrimRight(fraction, "0")
	zero := integer == "" && fraction == ""

	switch t {
	case TypeString:
		return NewString(string(d)), nil
	case TypeBoolean:
		return NewBool(!zero), nil
	case TypeFloat, TypeDouble:
		return parseFloatTo(string(d), t)
	}
	if !isInteger(t) {
		return Value{}, ErrNotConvertible
	}
	magnitude, err := strconv.ParseUint(cmp.Or(integer, "0"), 10, 64)
	if err != nil {
		return Value{}, ErrValueOutOfRange
	}
	// Digits compare like the numbers they stand for if both are fractions
	// without trailing zeros.
	if fraction > "5" || fraction == "5" && magnitude%2 == 1 {
		if magnitude++; magnitude == 0 {
			return Value{}, ErrValueOutOfRange
		}
	}
	return integerTo(negative, magnitude, t)
}

// The lexical forms that strconv does not check the way XML Schema Part 2
// defines them: it also accepts hexadecimal numbers, underscores and other
// spellings of infinity.
var (
	integerPattern  = regexp.MustCompile(`^[+-]?[0-9]+$`)
	floatPattern    = regexp.MustCompile(`^[+-]?([0-9]+(\.[0-9]*)?|\.[0-9]+)([eE][+-]?[0-9]+)?$`)
	dateTimePattern = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]+)?` + timezonePattern + `$`)
	timePattern     = regexp.MustCompile(`^[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]+)?` + timezonePattern + `$`)
	datePattern     = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}` + timezonePattern + `$`)
)

// timezonePattern is the optional timezone at the end of such a literal: at
// most 14 hours, and minutes below 60 (XML Schema Part 2 §3.2.7.3). The
// time package accepts more.
const timezonePattern = `(Z|[+-](0[0-9]|1[0-3]):[0-5][0-9]|[+-]14:00)?`

// xmlWhiteSpace is what XML calls white space, which is less than Unicode.
const xmlWhiteSpace = " \t\r\n"

// stringTo converts a string, which has to be a literal of type t.
func stringTo(s string, t ScalarType) (Value, error) {
	s = strings.Trim(s, xmlWhiteSpace)
	var out Value
	var pattern *regexp.Regexp
	switch t {
	case TypeBoolean:
		switch s {
		case "true", "1":
			return NewBool(true), nil
		case "false", "0":
			return NewBool(false), nil
		}
		return Value{}, ErrNotConvertible
	case TypeFloat, TypeDouble:
		switch s {
		case "INF":
			return floatTo(math.Inf(1), 64, t)
		case "-INF":
			return floatTo(math.Inf(-1), 64, t)
		case "NaN":
			return floatTo(math.NaN(), 64, t)
		}
		if !floatPattern.MatchString(s) {
			return Value{}, ErrNotConvertible
		}
		return parseFloatTo(s, t)
	case TypeDecimal:
		d, err := NewDecimal(s)
		if err != nil {
			return Value{}, ErrNotConvertible
		}
		return NewDecimalValue(d), nil
	case TypeDuration:
		out = NewDuration(s)
	case TypeDateTime:
		out, pattern = Value{kind: KindScalar, typ: t, typeName: QName{XSDNamespace, string(t)}}, dateTimePattern
	case TypeTime:
		out, pattern = Value{kind: KindScalar, typ: t, typeName: QName{XSDNamespace, string(t)}}, timePattern
	case TypeDate:
		out, pattern = Value{kind: KindScalar, typ: t, typeName: QName{XSDNamespace, string(t)}}, datePattern
	default:
		if !isInteger(t) || !integerPattern.MatchString(s) {
			return Value{}, ErrNotConvertible
		}
		magnitude, err := strconv.ParseUint(strings.TrimLeft(s, "+-"), 10, 64)
		if err != nil {
			return Value{}, ErrValueOutOfRange
		}
		return integerTo(s[0] == '-', magnitude, t)
	}
	if pattern != nil {
		parsed, err := parseScalar(t, s)
		if err != nil || !pattern.MatchString(s) {
			return Value{}, ErrNotConvertible
		}
		out.scalar = parsed
	}
	if out.CheckEncodable() != nil {
		return Value{}, ErrNotConvertible
	}
	return out, nil
}

// parseFloatTo returns the float or double nearest to the literal s, which
// is known to be a decimal number.
func parseFloatTo(s string, t ScalarType) (Value, error) {
	if t == TypeFloat {
		f, err := strconv.ParseFloat(s, 32)
		if err != nil {
			return Value{}, ErrValueOutOfRange
		}
		return NewFloat32(float32(f)), nil
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return Value{}, ErrValueOutOfRange
	}
	return NewFloat64(f), nil
}

// floatText writes f for a reader, see ConvertTo.
func floatText(f float64, bitSize int) string {
	if abs := math.Abs(f); f == 0 || 1e-4 <= abs && abs < 1e21 {
		return strconv.FormatFloat(f, 'f', -1, bitSize)
	}
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return formatXSDFloat(f, bitSize)
	}
	return strconv.FormatFloat(f, 'e', -1, bitSize)
}
