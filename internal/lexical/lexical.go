// Package lexical says which texts are literals of the types of XML Schema, and
// reads and writes those of dates, times and floats. It is what packages xmlda
// and wire have in common of that; it knows only strings and neither values nor
// XML documents.
//
// The sections it names are those of XML Schema Part 2: Datatypes, second
// edition, which has all the types here.
//
// A value that is none of its type makes the response it is in invalid, for a
// client that validates also the other items in it. The value is only looked
// at here: what is passed on is what was received.
package lexical

import (
	"bytes"
	"errors"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// The checks are written by hand, not as regular expressions, because a client
// chooses how long a literal is and how often a backend has to return it. They
// look at each byte once or twice, at about a nanosecond each. Package regexp
// takes 20 to 40. For a text of more than a few thousand bytes it also has to
// follow all the ways in which a pattern can go on side by side, instead of one
// after the other. A year or a duration has several at every digit, which made
// that 130 to 170 nanoseconds.

// HasMarkup reports whether raw, the content of an element, may be something
// else than the text it stands for.
func HasMarkup(raw []byte) bool {
	return bytes.IndexByte(raw, '<') >= 0 || bytes.IndexByte(raw, '&') >= 0 ||
		bytes.IndexByte(raw, '>') >= 0 || bytes.IndexByte(raw, '\r') >= 0
}

// Collapse removes the whitespace around s that does not count for any type
// but xsd:string and xsd:normalizedString (§4.3.6). Whitespace within s, which
// becomes one space each, is allowed in the literals of NMTOKENS and
// base64Binary only.
func Collapse(s string) string { return strings.Trim(s, Space) }

// Space is what XML 1.0 calls whitespace (§2.3), which is less than what
// strings.TrimSpace removes.
const Space = " \t\r\n"

// IsAnyText is for the types for which every text is a literal, once its
// whitespace has been replaced or collapsed: normalizedString (§3.3.1) and
// token (§3.3.2), and anySimpleType, which has the literals of all types.
func IsAnyText(string) bool { return true }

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
	s, negative = cutSign(Collapse(s))
	zero = strings.Trim(s, "0") == ""
	return negative && !zero, zero, s != "" && digits(s) == len(s)
}

// IsInteger: §3.3.13.
func IsInteger(s string) bool {
	_, _, ok := integerLiteral(s)
	return ok
}

// IsNonPositiveInteger and the next three: §3.3.14, 3.3.15, 3.3.20 and 3.3.25.
func IsNonPositiveInteger(s string) bool {
	negative, zero, ok := integerLiteral(s)
	return ok && (negative || zero)
}

func IsNegativeInteger(s string) bool {
	negative, _, ok := integerLiteral(s)
	return ok && negative
}

func IsNonNegativeInteger(s string) bool {
	negative, _, ok := integerLiteral(s)
	return ok && !negative
}

func IsPositiveInteger(s string) bool {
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

// IsDecimal is for text without whitespace around it.
func IsDecimal(s string) bool {
	rest, ok := cutDecimal(s)
	return ok && rest == ""
}

// IsFloatNumber: a literal of float or double (§3.2.4.1), without whitespace
// around it, which is not one of INF, -INF and NaN.
func IsFloatNumber(s string) bool {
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

// IsFloat: §3.2.4.1 and §3.2.5.1.
func IsFloat(s string) bool {
	return s == "INF" || s == "-INF" || s == "NaN" || IsFloatNumber(s)
}

// IsBoolean: §3.2.2.1.
func IsBoolean(s string) bool { return s == "true" || s == "false" || s == "1" || s == "0" }

// IsBase64Binary: four characters for every three bytes, with padding at the
// end, and with whitespace anywhere (§3.2.16). If there is padding, the bits of
// the last character that belong to no byte are zero.
func IsBase64Binary(s string) bool {
	characters, padding, last := 0, 0, 0
	for i := range len(s) {
		c, value := s[i], 0
		switch {
		case strings.IndexByte(Space, c) >= 0:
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

// IsQName: a name that may have a prefix (§3.2.18). Whether the prefix is
// bound is another matter.
func IsQName(s string) bool {
	prefix, local, ok := strings.Cut(s, ":")
	return IsNCName(prefix) && (!ok || IsNCName(local))
}

// The forms of IsCalendar.
const (
	DateForm     = "Y-M-D"
	TimeForm     = "h:m:s"
	DateTimeForm = DateForm + "T" + TimeForm
)

// Calendar returns a check for the literals that consist of parts of a date
// and time (§3.2.7 to 3.2.14), each part with a letter in form, and of an
// optional timezone.
func Calendar(form string) func(string) bool {
	return func(s string) bool { return IsCalendar(form, Collapse(s)) }
}

func IsCalendar(form, s string) bool {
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

// IsHexBinary: two digits for each byte, of which there may be none (§3.2.15).
func IsHexBinary(s string) bool {
	s = Collapse(s)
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

// IsLanguage: the pattern of the type is [a-zA-Z]{1,8}(-[a-zA-Z0-9]{1,8})*
// (§3.3.3).
func IsLanguage(s string) bool {
	s = Collapse(s)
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

// IsNMTOKEN: one or more characters that a name can have, in any order
// (§3.3.4; XML 1.0 §2.3).
func IsNMTOKEN(s string) bool {
	s = Collapse(s)
	for _, r := range s {
		if !isNameChar(r) {
			return false
		}
	}
	return s != ""
}

func isNameChar(r rune) bool { return r == ':' || isNameStartChar(r) || isLaterNameChar(r) }

// IsNMTOKENS: at least one NMTOKEN, with whitespace between them
// (§3.3.5).
func IsNMTOKENS(s string) bool {
	s = Collapse(s)
	for _, r := range s {
		if !isNameChar(r) && !strings.ContainsRune(Space, r) {
			return false
		}
	}
	return s != ""
}

// IsName: an NCName that may have colons, also as its first character
// (§3.3.6; XML 1.0 §2.3).
func IsName(s string) bool {
	s = Collapse(s)
	for i, r := range s {
		if !isNameChar(r) || i == 0 && r != ':' && !isNameStartChar(r) {
			return false
		}
	}
	return s != ""
}

// IsNCNameLiteral: a name without a colon (§3.3.7).
func IsNCNameLiteral(s string) bool { return IsNCName(Collapse(s)) }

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

// IsAnyURI: what is a URI reference (RFC 2396, amended by RFC 2732) once the
// characters that a URI cannot have are escaped (§3.2.17). These are blanks,
// quotes, brackets like < and {, and all that are not ASCII, so what is left to
// check is where %, #, : and square brackets are. The latter are reserved
// characters since RFC 2732 (§3), which a query and a fragment can have, and
// what follows the scheme if that is no path (opaque_part), except as its first
// character. An authority has them around an IPv6 address, and a path not at
// all. As in later RFCs a scheme can stand alone.
func IsAnyURI(s string) bool {
	s = Collapse(s)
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

// IsNamespaceURI reports whether s can be the name of a namespace that every
// client can read: a URI reference (Namespaces in XML 1.0 §2.3), and neither with a
// }, at which Python's ElementTree ends the namespace of a name, so that it
// refuses the document, nor with U+FFFD, which stands for what was no text.
func IsNamespaceURI(s string) bool { return !strings.ContainsAny(s, "}\uFFFD") && IsAnyURI(s) }

// IsNCName reports whether s is a name without colon, which is what each
// half of a qualified name has to be (Namespaces in XML 1.0 §4; the
// character classes are those of XML 1.0, fifth edition, §2.3).
func IsNCName(s string) bool {
	for i, r := range s {
		if !isNameStartChar(r) && (i == 0 || !isLaterNameChar(r)) {
			return false
		}
	}
	return s != ""
}

func isNameStartChar(r rune) bool {
	switch {
	case 'a' <= r && r <= 'z', 'A' <= r && r <= 'Z', r == '_',
		0xC0 <= r && r <= 0x2FF && r != 0xD7 && r != 0xF7,
		0x370 <= r && r <= 0x1FFF && r != 0x37E,
		0x200C <= r && r <= 0x200D, 0x2070 <= r && r <= 0x218F,
		0x2C00 <= r && r <= 0x2FEF, 0x3001 <= r && r <= 0xD7FF,
		0xF900 <= r && r <= 0xFDCF, 0xFDF0 <= r && r < 0xFFFD,
		0x10000 <= r && r <= 0xEFFFF:
		return true
	}
	return false
}

func isLaterNameChar(r rune) bool {
	return '0' <= r && r <= '9' || r == '-' || r == '.' || r == 0xB7 ||
		0x300 <= r && r <= 0x36F || 0x203F <= r && r <= 0x2040
}

// ValidText reports whether an XML document can contain s: whether it is
// valid UTF-8 and has only characters of XML 1.0 (§2.2), which leaves out
// most control characters. The encoder would write U+FFFD in place of
// anything else, so that a client gets another string than the one meant.
// Text from devices often is in another encoding, such as ISO-8859-1, and has
// to be converted, or is no text but bytes, for which there is NewBytes.
func ValidText(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for i := 0; i < len(s); {
		// Eight bytes at a time as long as they are ASCII without control
		// characters, which nearly all text is.
		if i+8 <= len(s) {
			const each, high = 0x0101010101010101, 0x8080808080808080
			w := uint64(s[i]) | uint64(s[i+1])<<8 | uint64(s[i+2])<<16 | uint64(s[i+3])<<24 |
				uint64(s[i+4])<<32 | uint64(s[i+5])<<40 | uint64(s[i+6])<<48 | uint64(s[i+7])<<56
			if w&high == 0 && (w-0x20*each)&high == 0 {
				i += 8
				continue
			}
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		i += size
		if r < 0x20 && r != '\t' && r != '\n' && r != '\r' || r == 0xFFFE || r == 0xFFFF {
			return false
		}
	}
	return true
}

// Shortened returns the beginning of s, of at most 256 bytes.
func Shortened(s string) string {
	const limit = 256
	if len(s) <= limit {
		return s
	}
	return strings.ToValidUTF8(s[:limit], "") + "..."
}

// ShortenedCause returns err, the error of a parser of the standard library,
// with the text it quotes Shortened. It is of the same type and wraps the same
// error.
func ShortenedCause(err error) error {
	var num *strconv.NumError
	var date *time.ParseError
	switch {
	case errors.As(err, &num):
		return &strconv.NumError{Func: num.Func, Num: Shortened(num.Num), Err: num.Err}
	case errors.As(err, &date):
		return &time.ParseError{Layout: date.Layout, Value: Shortened(date.Value), LayoutElem: date.LayoutElem,
			ValueElem: Shortened(date.ValueElem), Message: Shortened(date.Message)}
	}
	return err
}

// IsDuration: an optional sign, a mandatory "P", at least one component, in
// their order, and a "T" if and only if a time component follows (§3.2.6.1).
func IsDuration(s string) bool {
	s, ok := strings.CutPrefix(strings.TrimPrefix(s, "-"), "P")
	if !ok {
		return false
	}
	units, inTime, found := "YMD", false, false // the units that can still come
	for s != "" {
		if s[0] == 'T' && !inTime {
			units, inTime, found = "HMS", true, false
			s = s[1:]
			continue
		}
		n := digits(s)
		if n == 0 || n == len(s) {
			return false
		}
		if s[n] == '.' { // only seconds have a fraction
			fraction := digits(s[n+1:])
			n += 1 + fraction
			if fraction == 0 || !inTime || n == len(s) || s[n] != 'S' {
				return false
			}
		}
		i := strings.IndexByte(units, s[n])
		if i < 0 {
			return false
		}
		units, found = units[i+1:], true
		s = s[n+1:]
	}
	return found
}

// XMLNSNamespace is the namespace of the xmlns attributes themselves. It
// must not be declared, neither for a prefix nor as the default (Namespaces
// in XML 1.0 §3), so no name in it can be written.
const XMLNSNamespace = "http://www.w3.org/2000/xmlns/"

// NoNamespaceURI is what is wrong with a QName whose namespace could be
// written, but not be part of a value: "an anyURI and an NCName" (XML Schema
// Part 2 §3.2.18).
const NoNamespaceURI = "its namespace is not a URI"
