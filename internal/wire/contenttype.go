package wire

import (
	"errors"
	"fmt"
	"mime"
	"strings"
	"unicode"
)

// MaxContentTypeLen bounds the Content-Type of a request. That of a SOAP 1.2
// client with the action of an OPC XML-DA operation has about 120 bytes.
const MaxContentTypeLen = 1024

var errContentTypeCharset = errors.New("xmlda: the Content-Type has a charset that cannot be read")

// CharsetsOfContentType returns the charset parameters of a request's
// Content-Type; values are the values of that header, one per header line.
// The field takes one value, so lines that differ are refused, as is a value
// longer than MaxContentTypeLen.
//
// A parameter in the extended form of RFC 2231 (charset*, charset*0,
// charset*0*) is refused, never read: mime.ParseMediaType would give it in
// place of the plain charset beside it, and a name would have been chosen.
// No SOAP client sends one.
//
// A value is read by mime.ParseMediaType. One that it rejects, for an unquoted
// action=urn:a for example, which SOAP 1.2 clients send, is read by
// splitContentType, which also passes over empty parameters, as in
// "text/xml;; charset=utf-8" (RFC 9110 §5.6.6). A header that neither reads is
// refused if it contains "charset", which could be a parameter that cannot be
// read, as in "text/xml; charset: utf-8". Without that word no charset is named, and
// the request is judged by its media type as any other: "text/xml; foo"
// passes.
func CharsetsOfContentType(values []string) ([]string, error) {
	if len(values) == 0 {
		return nil, nil
	}
	ct := values[0]
	for _, v := range values[1:] {
		if v != ct {
			return nil, errors.New("xmlda: the request has Content-Type headers that differ")
		}
	}
	if len(ct) > MaxContentTypeLen {
		return nil, fmt.Errorf("xmlda: the Content-Type is longer than %d bytes", MaxContentTypeLen)
	}
	if hasExtendedCharset(ct) {
		return nil, errContentTypeCharset
	}
	if _, params, err := mime.ParseMediaType(ct); err == nil {
		if charset, found := params["charset"]; found {
			return []string{charset}, nil
		}
		return nil, nil
	}
	params, ok := splitContentType(ct)
	if !ok {
		if strings.Contains(strings.ToLower(ct), "charset") {
			return nil, errContentTypeCharset
		}
		return nil, nil
	}
	var charsets []string
	for _, p := range params {
		if strings.EqualFold(p[0], "charset") {
			charsets = append(charsets, p[1])
		}
	}
	return charsets, nil
}

// splitContentType returns the parameters, as name and value, of a ct that is
// as a whole
//
//	type "/" subtype *( OWS ";" OWS [ name "=" ( quoted-string | run ) ] ) OWS
//
// where type, subtype and name are tokens, OWS is spaces and tabs, and run is
// any number of characters other than ";", '"' and white space. ok is false
// for any other ct.
func splitContentType(ct string) (params [][2]string, ok bool) {
	s := strings.Trim(ct, " \t")
	token := func() string {
		n := 0
		for n < len(s) && s[n] > ' ' && s[n] < 0x7f && !strings.ContainsRune(`()<>@,;:\"/[]?=`, rune(s[n])) {
			n++
		}
		t := s[:n]
		s = s[n:]
		return t
	}
	take := func(c byte) bool {
		if s == "" || s[0] != c {
			return false
		}
		s = s[1:]
		return true
	}
	if token() == "" || !take('/') || token() == "" {
		return nil, false
	}
	for {
		s = strings.TrimLeft(s, " \t")
		if s == "" {
			return params, true
		}
		if !take(';') {
			return nil, false
		}
		s = strings.TrimLeft(s, " \t")
		if s == "" {
			return params, true
		}
		if s[0] == ';' {
			continue // an empty parameter (RFC 9110 §5.6.6)
		}
		name := token()
		if name == "" || !take('=') {
			return nil, false
		}
		if !take('"') {
			n := strings.IndexAny(s, ";\" \t\r\n")
			if n < 0 {
				n = len(s)
			}
			params = append(params, [2]string{name, s[:n]})
			s = s[n:]
			continue
		}
		var value strings.Builder
		for {
			switch {
			case s == "" || s == `\`:
				return nil, false // the quoted string does not end
			case take('"'):
			case take('\\') && s != "":
				value.WriteByte(s[0])
				s = s[1:]
				continue
			default:
				value.WriteByte(s[0])
				s = s[1:]
				continue
			}
			break
		}
		params = append(params, [2]string{name, value.String()})
	}
}

// hasExtendedCharset reports whether a parameter of ct has a name that begins
// with "charset*". It looks at names only, not into values, and at ct as it
// was sent, whether or not anything can read it. A quoted string begins where
// a value does, after "=".
func hasExtendedCharset(ct string) bool {
	_, rest, more := strings.Cut(ct, ";")
	for more {
		end := strings.IndexAny(rest, "=;")
		name := rest
		if end >= 0 {
			name = rest[:end]
		}
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(name)), "charset*") {
			return true
		}
		switch {
		case end < 0:
			return false
		case rest[end] == ';':
			rest = rest[end+1:]
			continue
		}
		value := strings.TrimLeftFunc(rest[end+1:], unicode.IsSpace)
		if quoted, ok := strings.CutPrefix(value, `"`); ok {
			value = afterQuoted(quoted)
		}
		_, rest, more = strings.Cut(value, ";")
	}
	return false
}

// afterQuoted returns what follows the quoted string that s is inside of, ""
// if it does not end.
func afterQuoted(s string) string {
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '"':
			return s[i+1:]
		}
	}
	return ""
}
