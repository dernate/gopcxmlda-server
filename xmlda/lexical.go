package xmlda

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/dernate/gopcxmlda-server/internal/valuecheck"
)

// This file says which literals the built-in types of XML Schema have that
// this package passes through without understanding them (otherBuiltInTypes).
// The sections are those of XML Schema Part 2: Datatypes, second edition.
//
// A value that is none of its type makes the response it is in invalid, for a
// client that validates also the other items in it. The value is only looked
// at here: what is passed on is what was received.

// The types it does understand are in understoodTypes. A value of one goes to
// the backend as a Go value, so what is no literal of the type has to be found
// here: Go's parsers take 0x1p-2 for 0.25, 1_0 for 10 and T for true.

// understoodTypes are the types that parseScalar parses, each with the check
// for its literals, in which there is no more whitespace around them. What is a
// literal but beyond the range of the Go type, such as 300 as a byte or a year
// after 9999, is for the parser to refuse. Every text is a string.
var understoodTypes = map[ScalarType]func(literal string) bool{
	TypeString:  nil,
	TypeBoolean: isBoolean,
	TypeFloat:   isFloatLiteral, TypeDouble: isFloatLiteral,
	TypeDecimal: isDecimalLiteral,
	TypeLong:    isIntegerLiteral, TypeInt: isIntegerLiteral, TypeShort: isIntegerLiteral, TypeByte: isIntegerLiteral,
	TypeUnsignedLong: isIntegerLiteral, TypeUnsignedInt: isIntegerLiteral, TypeUnsignedShort: isIntegerLiteral, TypeUnsignedByte: isIntegerLiteral,
	TypeBase64Binary: isBase64Binary,
	TypeDateTime:     calendar(dateTimeForm), TypeTime: calendar(timeForm), TypeDate: calendar(dateForm),
	TypeDuration: ValidDuration,
	TypeQName:    isQNameLiteral,
}

// toleratedLiterals are NOT literals of XML Schema, but accepted from a client in
// any letter case, each for the literal it stands for. The keys are in lower
// case. This is a deliberate deviation, decided by the owner of this library on
// 2026-12-28, because known client libraries write them with their language's
// own means:
//
//   - pyopcxmlda 0.1.3, client.py:862, puts Python's str(value) into <Value>:
//     True, False, nan, inf, -inf
//   - zeep 4.3.1, zeep/xsd/types/builtins.py:118 (double, str(value)) and :105
//     (float, the same in upper case): nan, inf, -inf, NAN
//   - opc-xml-da-client (Haskell, 2f92644),
//     library/OpcXmlDaClient/Protocol/XmlConstruction.hs:421-425, uses show:
//     Infinity, -Infinity
//
// Each has only one possible meaning, so no value is guessed. Nothing else is
// accepted: not T or 0x1p-2, which Go's parsers would take. What the server
// sends are always the literals of XML Schema.
var toleratedLiterals = map[ScalarType]map[string]string{
	TypeBoolean: {"true": "true", "false": "false"},
	TypeFloat:   toleratedFloats,
	TypeDouble:  toleratedFloats,
}

var toleratedFloats = map[string]string{
	"nan": "NaN",
	"inf": "INF", "+inf": "INF", "-inf": "-INF",
	"infinity": "INF", "+infinity": "INF", "-infinity": "-INF",
}

// tolerated returns the literal that text stands for, if it is one of
// toleratedLiterals.
func tolerated(st ScalarType, text string) (literal string, ok bool) {
	const longest = len("-infinity")
	if len(text) > longest {
		return "", false
	}
	var lower [longest]byte
	for i := range len(text) {
		c := text[i]
		if 'A' <= c && c <= 'Z' { // only these: strings.ToLower makes an i of the Turkish İ
			c += 'a' - 'A'
		}
		lower[i] = c
	}
	literal, ok = toleratedLiterals[st][string(lower[:len(text)])]
	return literal, ok
}

// inboundLiteral returns the literal of type st that text is, or stands for
// (toleratedLiterals), which a client sent, without the whitespace around it,
// except for a string. The error quotes the
// beginning of the text: it is for the client, see ClientErrorText.
func inboundLiteral(st ScalarType, text string) (string, error) {
	isLiteral, ok := understoodTypes[st]
	if !ok {
		return "", fmt.Errorf("xmlda: unsupported scalar type %q", st)
	}
	if isLiteral == nil {
		return text, nil
	}
	text = collapse(text)
	if literal, ok := tolerated(st, text); ok {
		return literal, nil
	}
	if !isLiteral(text) {
		reason := "not in the format XML Schema defines"
		switch {
		case st == TypeBoolean:
			reason = "not a boolean"
		case st == TypeFloat || st == TypeDouble || st == TypeDecimal:
			reason = "not a number"
		case isInteger(st):
			reason = "not an integer"
		case st == TypeDateTime || st == TypeDate || st == TypeTime:
			reason += ", or there is no such date or time"
		}
		return "", fmt.Errorf("xmlda: invalid xsd:%s literal %q: %s", st, shortened(text), reason)
	}
	return text, nil
}

// The checks are written by hand, not as regular expressions, because a client
// chooses how long a literal is and how often a backend has to return it. They
// look at each byte once or twice, at about a nanosecond each. Package regexp
// takes 20 to 40. For a text of more than a few thousand bytes it also has to
// follow all the ways in which a pattern can go on side by side, instead of one
// after the other. A year or a duration has several at every digit, which made
// that 130 to 170 nanoseconds.

// checkedBytes tells a test how many bytes of a value are looked at.
func checkedBytes(n int) {
	if f := valuecheck.Counter.Load(); f != nil {
		(*f)(n)
	}
}

// simpleContent returns the text of raw, the content of a value of a simple
// type; ok is false if there is an element in it, which no simple type allows
// (XML Schema Part 1, §3.3.4, cvc-type 3.1.2).
func simpleContent(raw []byte) (text string, ok bool) {
	checkedBytes(len(raw))
	if !hasMarkup(raw) {
		// Without markup it is the text itself, if it is one at all.
		text = string(raw)
		return text, ValidText(text)
	}
	var sb strings.Builder
	d := xml.NewDecoder(bytes.NewReader(raw))
	for {
		tok, err := d.RawToken()
		if err != nil {
			return sb.String(), errors.Is(err, io.EOF)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			return "", false
		case xml.CharData:
			sb.Write(t)
		}
	}
}

// hasMarkup reports whether raw, the content of an element, may be something
// else than the text it stands for.
func hasMarkup(raw []byte) bool {
	return bytes.IndexByte(raw, '<') >= 0 || bytes.IndexByte(raw, '&') >= 0 ||
		bytes.IndexByte(raw, '>') >= 0 || bytes.IndexByte(raw, '\r') >= 0
}

// collapse removes the whitespace around s that does not count for any type
// but xsd:string and xsd:normalizedString (§4.3.6). Whitespace within s, which
// becomes one space each, is allowed in the literals of NMTOKENS and
// base64Binary only.
func collapse(s string) string { return strings.Trim(s, xmlSpace) }

// xmlSpace is what XML 1.0 calls whitespace (§2.3), which is less than what
// strings.TrimSpace removes.
const xmlSpace = " \t\r\n"

// isAnyText is for the types for which every text is a literal, once its
// whitespace has been replaced or collapsed: normalizedString (§3.3.1) and
// token (§3.3.2), and anySimpleType, which has the literals of all types.
func isAnyText(string) bool { return true }

// digits returns how many digits s begins with.
func digits(s string) int {
	n := 0
	for n < len(s) && '0' <= s[n] && s[n] <= '9' {
		n++
	}
	return n
}

// cutSign removes the sign that a number may have.
func cutSign(s string) (rest string, negative bool) {
	if s != "" && (s[0] == '-' || s[0] == '+') {
		return s[1:], s[0] == '-'
	}
	return s, false
}

// integerLiteral reports whether s is an integer (§3.3.13), which has any
// number of digits, and on which side of zero it is. Zero may have either
// sign, so -0 is a nonNegativeInteger.
func integerLiteral(s string) (negative, zero, ok bool) {
	s, negative = cutSign(collapse(s))
	zero = strings.Trim(s, "0") == ""
	return negative && !zero, zero, s != "" && digits(s) == len(s)
}

func isIntegerLiteral(s string) bool {
	_, _, ok := integerLiteral(s)
	return ok
}

// isNonPositiveInteger and the next three: §3.3.14, 3.3.15, 3.3.20 and 3.3.25.
func isNonPositiveInteger(s string) bool {
	negative, zero, ok := integerLiteral(s)
	return ok && (negative || zero)
}

func isNegativeInteger(s string) bool {
	negative, _, ok := integerLiteral(s)
	return ok && negative
}

func isNonNegativeInteger(s string) bool {
	negative, _, ok := integerLiteral(s)
	return ok && !negative
}

func isPositiveInteger(s string) bool {
	negative, zero, ok := integerLiteral(s)
	return ok && !negative && !zero
}

// cutDecimal removes the decimal number that s begins with (§3.2.3.1): digits
// with an optional point, on one side of which there may be none.
func cutDecimal(s string) (rest string, ok bool) {
	s, _ = cutSign(s)
	before, after := digits(s), 0
	s = s[before:]
	if s != "" && s[0] == '.' {
		after = digits(s[1:])
		s = s[1+after:]
	}
	return s, before+after > 0
}

// isDecimalLiteral is for text without whitespace around it.
func isDecimalLiteral(s string) bool {
	rest, ok := cutDecimal(s)
	return ok && rest == ""
}

// isFloatNumber: a literal of float or double (§3.2.4.1), without whitespace
// around it, which is not one of INF, -INF and NaN.
func isFloatNumber(s string) bool {
	rest, ok := cutDecimal(s)
	if !ok || rest == "" {
		return ok
	}
	if rest[0] != 'e' && rest[0] != 'E' {
		return false
	}
	exponent, _ := cutSign(rest[1:])
	return exponent != "" && digits(exponent) == len(exponent)
}

// isFloatLiteral: §3.2.4.1 and §3.2.5.1.
func isFloatLiteral(s string) bool {
	return s == "INF" || s == "-INF" || s == "NaN" || isFloatNumber(s)
}

// isBoolean: §3.2.2.1.
func isBoolean(s string) bool { return s == "true" || s == "false" || s == "1" || s == "0" }

// isBase64Binary: four characters for every three bytes, with padding at the
// end, and with whitespace anywhere (§3.2.16). If there is padding, the bits of
// the last character that belong to no byte are zero.
func isBase64Binary(s string) bool {
	characters, padding, last := 0, 0, 0
	for i := range len(s) {
		c, value := s[i], 0
		switch {
		case strings.IndexByte(xmlSpace, c) >= 0:
			continue
		case c == '=':
			padding++
			continue
		case 'A' <= c && c <= 'Z':
			value = int(c - 'A')
		case 'a' <= c && c <= 'z':
			value = int(c-'a') + 26
		case '0' <= c && c <= '9':
			value = int(c-'0') + 52
		case c == '+':
			value = 62
		case c == '/':
			value = 63
		default:
			return false
		}
		if padding > 0 {
			return false
		}
		characters, last = characters+1, value
	}
	switch padding {
	case 0:
		return characters%4 == 0
	case 1:
		return characters%4 == 3 && last%4 == 0
	case 2:
		return characters%4 == 2 && last%16 == 0
	}
	return false
}

// isQNameLiteral: a name that may have a prefix (§3.2.18). Whether the prefix is
// bound is another matter.
func isQNameLiteral(s string) bool {
	prefix, local, ok := strings.Cut(s, ":")
	return isNCName(prefix) && (!ok || isNCName(local))
}

// The forms of isCalendar.
const (
	dateForm     = "Y-M-D"
	timeForm     = "h:m:s"
	dateTimeForm = dateForm + "T" + timeForm
)

// calendar returns a check for the literals that consist of parts of a date
// and time (§3.2.7 to 3.2.14), each part with a letter in form, and of an
// optional timezone.
func calendar(form string) func(string) bool {
	return func(s string) bool { return isCalendar(form, collapse(s)) }
}

func isCalendar(form, s string) bool {
	month, day, hour, late := 0, 0, 0, false
	leap := true // February has 29 days if no year is named
	for i := range len(form) {
		ok := true
		switch form[i] {
		case 'Y':
			// At least four digits, more only without leading zeros, and there
			// is no year 0 (§3.2.7.1).
			s = strings.TrimPrefix(s, "-")
			n := digits(s)
			if n < 4 || n > 4 && s[0] == '0' || s[:n] == "0000" {
				return false
			}
			y, _ := strconv.Atoi(s[n-4 : n])
			leap = y%4 == 0 && (y%100 != 0 || y%400 == 0)
			s = s[n:]
		case 'M':
			month, s, ok = cutTwoDigits(s, 1, 12)
		case 'D':
			day, s, ok = cutTwoDigits(s, 1, 31)
		case 'h':
			hour, s, ok = cutTwoDigits(s, 0, 24)
		case 'm':
			var minute int
			minute, s, ok = cutTwoDigits(s, 0, 59)
			late = late || minute > 0
		case 's':
			var second int
			second, s, ok = cutTwoDigits(s, 0, 59)
			late = late || second > 0
			if fraction, found := strings.CutPrefix(s, "."); found {
				n := digits(fraction)
				late = late || strings.Trim(fraction[:n], "0") != ""
				s, ok = fraction[n:], ok && n > 0
			}
		default:
			if s == "" || s[0] != form[i] {
				return false
			}
			s = s[1:]
		}
		if !ok {
			return false
		}
	}
	switch {
	case hour == 24 && late: // 24:00:00 is the end of the day
		return false
	case day == 31 && (month == 4 || month == 6 || month == 9 || month == 11),
		month == 2 && (day > 29 || day == 29 && !leap):
		return false
	}
	return isTimezone(s)
}

// cutTwoDigits removes a number of two digits, which must be in the given
// range.
func cutTwoDigits(s string, least, most int) (n int, rest string, ok bool) {
	if len(s) < 2 || digits(s[:2]) < 2 {
		return 0, s, false
	}
	n = int(s[0]-'0')*10 + int(s[1]-'0')
	return n, s[2:], least <= n && n <= most
}

// isTimezone: there may be none, and at most 14 hours (§3.2.7.3).
func isTimezone(s string) bool {
	if s == "" || s == "Z" {
		return true
	}
	if len(s) != len("+hh:mm") || s[0] != '+' && s[0] != '-' || s[3] != ':' {
		return false
	}
	hours, _, okHours := cutTwoDigits(s[1:3], 0, 14)
	minutes, _, okMinutes := cutTwoDigits(s[4:], 0, 59)
	return okHours && okMinutes && (hours < 14 || minutes == 0)
}

// isHexBinary: two digits for each byte, of which there may be none (§3.2.15).
func isHexBinary(s string) bool {
	s = collapse(s)
	for i := range len(s) {
		if !isHexDigit(s[i]) {
			return false
		}
	}
	return len(s)%2 == 0
}

func isHexDigit(c byte) bool {
	return '0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F'
}

func isLetter(c byte) bool { return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' }

// isLanguage: the pattern of the type is [a-zA-Z]{1,8}(-[a-zA-Z0-9]{1,8})*
// (§3.3.3).
func isLanguage(s string) bool {
	s = collapse(s)
	first, length := true, 0
	for i := range len(s) {
		c := s[i]
		switch {
		case c == '-' && length > 0:
			first, length = false, 0
		case length < 8 && (isLetter(c) || !first && '0' <= c && c <= '9'):
			length++
		default:
			return false
		}
	}
	return length > 0
}

// isNMTOKENLiteral: one or more characters that a name can have, in any order
// (§3.3.4; XML 1.0 §2.3).
func isNMTOKENLiteral(s string) bool {
	s = collapse(s)
	for _, r := range s {
		if !isNameChar(r) {
			return false
		}
	}
	return s != ""
}

func isNameChar(r rune) bool { return r == ':' || isNameStartChar(r) || isLaterNameChar(r) }

// isNMTOKENSLiteral: at least one NMTOKEN, with whitespace between them
// (§3.3.5).
func isNMTOKENSLiteral(s string) bool {
	s = collapse(s)
	for _, r := range s {
		if !isNameChar(r) && !strings.ContainsRune(xmlSpace, r) {
			return false
		}
	}
	return s != ""
}

// isNameLiteral: an NCName that may have colons, also as its first character
// (§3.3.6; XML 1.0 §2.3).
func isNameLiteral(s string) bool {
	s = collapse(s)
	for i, r := range s {
		if !isNameChar(r) || i == 0 && r != ':' && !isNameStartChar(r) {
			return false
		}
	}
	return s != ""
}

// isNCNameLiteral: a name without a colon (§3.3.7).
func isNCNameLiteral(s string) bool { return isNCName(collapse(s)) }

// isScheme: the name of a URI scheme (RFC 2396, §3.1).
func isScheme(s string) bool {
	for i := range len(s) {
		c := s[i]
		if !isLetter(c) && (i == 0 || c != '+' && c != '.' && c != '-' && (c < '0' || c > '9')) {
			return false
		}
	}
	return s != ""
}

// isIPv6Authority: an authority with an IPv6 address in brackets, which is not
// looked at, after an optional user and before an optional port (RFC 2732, §3).
func isIPv6Authority(s string) bool {
	user, address, ok := strings.Cut(s, "[")
	if !ok || user != "" && (strings.IndexByte(user, '@') != len(user)-1 || strings.Contains(user, "]")) {
		return false
	}
	address, port, ok := strings.Cut(address, "]")
	if !ok || strings.Contains(address, "[") {
		return false
	}
	port, ok = strings.CutPrefix(port, ":")
	return (ok || port == "") && digits(port) == len(port)
}

// isAnyURI: what is a URI reference (RFC 2396, amended by RFC 2732) once the
// characters that a URI cannot have are escaped (§3.2.17). These are blanks,
// quotes, brackets like < and {, and all that are not ASCII, so what is left to
// check is where %, #, : and square brackets are. The latter are reserved
// characters since RFC 2732 (§3), which a query and a fragment can have, and
// what follows the scheme if that is no path (opaque_part), except as its first
// character. An authority has them around an IPv6 address, and a path not at
// all. As in later RFCs a scheme can stand alone.
func isAnyURI(s string) bool {
	s = collapse(s)
	for rest := s; ; {
		var found bool
		if _, rest, found = strings.Cut(rest, "%"); !found {
			break
		}
		if len(rest) < 2 || !isHexDigit(rest[0]) || !isHexDigit(rest[1]) {
			return false
		}
	}
	s, fragment, _ := strings.Cut(s, "#")
	if strings.Contains(fragment, "#") {
		return false
	}
	opaque := false
	// A colon in the first segment is the end of a scheme.
	if i := strings.IndexAny(s, ":/?"); i >= 0 && s[i] == ':' {
		if !isScheme(s[:i]) {
			return false
		}
		s = s[i+1:]
		opaque = !strings.HasPrefix(s, "/")
	}
	if opaque {
		return s == "" || s[0] != '[' && s[0] != ']'
	}
	if rest, ok := strings.CutPrefix(s, "//"); ok {
		end := len(rest)
		if i := strings.IndexAny(rest, "/?"); i >= 0 {
			end = i
		}
		authority := rest[:end]
		if strings.ContainsAny(authority, "[]") && !isIPv6Authority(authority) {
			return false
		}
		s = rest[end:]
	}
	path, _, _ := strings.Cut(s, "?")
	return !strings.ContainsAny(path, "[]")
}
