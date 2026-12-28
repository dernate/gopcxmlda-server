package xmlda

import (
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"regexp"
	"strings"
)

// This file says which literals the built-in types of XML Schema have that
// this package passes through without understanding them (otherBuiltInTypes).
// The sections are those of XML Schema Part 2: Datatypes, second edition.
//
// A value that is none of its type makes the response it is in invalid, for a
// client that validates also the other items in it. The value is only looked
// at here: what is passed on is what was received.

// simpleContent returns the text of raw, the content of a value of a simple
// type; ok is false if there is an element in it, which no simple type allows
// (XML Schema Part 1, §3.3.4, cvc-type 3.1.2).
func simpleContent(raw []byte) (text string, ok bool) {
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

// collapse removes the whitespace around s that does not count for any type
// but xsd:string and xsd:normalizedString (§4.3.6). Whitespace within s, which
// becomes one space each, is allowed in none of the literals below that are
// matched against a pattern.
func collapse(s string) string { return strings.Trim(s, xmlSpace) }

// xmlSpace is what XML 1.0 calls whitespace (§2.3), which is less than what
// strings.TrimSpace removes.
const xmlSpace = " \t\r\n"

// matches returns a check for literals of the form of pattern.
func matches(pattern string) func(string) bool {
	re := regexp.MustCompile(`^(?:` + pattern + `)$`)
	return func(s string) bool { return re.MatchString(collapse(s)) }
}

// isAnyText is for the types for which every text is a literal, once its
// whitespace has been replaced or collapsed: normalizedString (§3.3.1) and
// token (§3.3.2), and anySimpleType, which has the literals of all types.
func isAnyText(string) bool { return true }

// The integers (§3.3.13 to 3.3.15, 3.3.20 and 3.3.25) have any number of
// digits. Zero may have either sign, so -0 is a nonNegativeInteger.
var (
	isIntegerLiteral     = matches(`[+-]?[0-9]+`)
	isNonPositiveInteger = matches(`-[0-9]+|\+?0+`)
	isNegativeInteger    = matches(`-0*[1-9][0-9]*`)
	isNonNegativeInteger = matches(`\+?[0-9]+|-0+`)
	isPositiveInteger    = matches(`\+?0*[1-9][0-9]*`)
)

// The parts of a date (§3.2.10 to 3.2.14), each with an optional timezone of
// up to 14 hours (§3.2.7.3). A year has at least four digits, more only
// without leading zeros, and there is no year 0 (§3.2.7.1). February has 29
// days if no year is named.
const (
	xsdTimezone = `(?:Z|[+-](?:0[0-9]|1[0-3]):[0-5][0-9]|[+-]14:00)?`
	xsdYear     = `-?(?:[1-9][0-9]{3,}|0[1-9][0-9]{2}|00[1-9][0-9]|000[1-9])`
	xsdMonth    = `(?:0[1-9]|1[0-2])`
	xsdDay      = `(?:0[1-9]|[12][0-9]|3[01])`
	xsdMonthDay = `(?:` + xsdMonth + `-(?:0[1-9]|[12][0-9])|(?:0[13-9]|1[0-2])-30|(?:0[13578]|1[02])-31)`
)

var (
	isGYearMonth = matches(xsdYear + `-` + xsdMonth + xsdTimezone)
	isGYear      = matches(xsdYear + xsdTimezone)
	isGMonthDay  = matches(`--` + xsdMonthDay + xsdTimezone)
	isGDay       = matches(`---` + xsdDay + xsdTimezone)
	isGMonth     = matches(`--` + xsdMonth + xsdTimezone)
)

// isHexBinary: two digits for each byte, of which there may be none (§3.2.15).
var isHexBinary = matches(`(?:[0-9a-fA-F]{2})*`)

// isLanguage: the pattern is that of the type (§3.3.3).
var isLanguage = matches(`[a-zA-Z]{1,8}(?:-[a-zA-Z0-9]{1,8})*`)

// isNMTOKENLiteral: one or more characters that a name can have, in any order
// (§3.3.4; XML 1.0 §2.3).
func isNMTOKENLiteral(s string) bool {
	s = collapse(s)
	for _, r := range s {
		if r != ':' && !isNameStartChar(r) && !isLaterNameChar(r) {
			return false
		}
	}
	return s != ""
}

// isNMTOKENSLiteral: at least one NMTOKEN, with whitespace between them
// (§3.3.5).
func isNMTOKENSLiteral(s string) bool {
	tokens := strings.FieldsFunc(s, func(r rune) bool { return strings.ContainsRune(xmlSpace, r) })
	for _, token := range tokens {
		if !isNMTOKENLiteral(token) {
			return false
		}
	}
	return len(tokens) > 0
}

// isNameLiteral: an NCName that may have colons, also as its first character
// (§3.3.6; XML 1.0 §2.3).
func isNameLiteral(s string) bool {
	return isNCName(strings.ReplaceAll(collapse(s), ":", "_"))
}

// isNCNameLiteral: a name without a colon (§3.3.7).
func isNCNameLiteral(s string) bool { return isNCName(collapse(s)) }

var (
	uriScheme = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*$`)
	// uriIPv6 is an authority with an IPv6 address, which is not looked at.
	uriIPv6 = regexp.MustCompile(`^(?:[^@\[\]]*@)?\[[^\[\]]*\](?::[0-9]*)?$`)
)

// isAnyURI: what is a URI reference (RFC 2396, amended by RFC 2732) once the
// characters that a URI cannot have are escaped (§3.2.17). These are blanks,
// quotes, brackets like < and {, and all that are not ASCII, so what is left to
// check is where %, #, : and square brackets are. As in later RFCs a scheme can
// stand alone, and a fragment have square brackets.
func isAnyURI(s string) bool {
	s = collapse(s)
	for rest := s; ; {
		var found bool
		if _, rest, found = strings.Cut(rest, "%"); !found {
			break
		}
		if len(rest) < 2 || !isHexBinary(rest[:2]) {
			return false
		}
	}
	s, fragment, _ := strings.Cut(s, "#")
	if strings.Contains(fragment, "#") {
		return false
	}
	// A colon in the first segment is the end of a scheme.
	if i := strings.IndexAny(s, ":/?"); i >= 0 && s[i] == ':' {
		if !uriScheme.MatchString(s[:i]) {
			return false
		}
		s = s[i+1:]
	}
	if rest, ok := strings.CutPrefix(s, "//"); ok {
		end := len(rest)
		if i := strings.IndexAny(rest, "/?"); i >= 0 {
			end = i
		}
		authority := rest[:end]
		if strings.ContainsAny(authority, "[]") && !uriIPv6.MatchString(authority) {
			return false
		}
		s = rest[end:]
	}
	return !strings.ContainsAny(s, "[]")
}
