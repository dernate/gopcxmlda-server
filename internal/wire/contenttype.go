package wire

import (
	"errors"
	"fmt"
	"mime"
	"strings"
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
// A value is read by mime.ParseMediaType. One that it rejects, for an unquoted
// action=urn:a for example, which SOAP 1.2 clients send, is read by
// splitContentType. What neither reads is not guessed at: if it could name a
// charset, it is refused.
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
	// Whether ct has the charset in the extended form of RFC 2231, of no use
	// for a name of an encoding.
	extended := strings.Contains(strings.ToLower(ct), "charset*")
	if _, params, err := mime.ParseMediaType(ct); err == nil {
		charset, found := params["charset"]
		switch {
		case found:
			return []string{charset}, nil
		case extended: // ParseMediaType drops one it cannot decode
			return nil, errContentTypeCharset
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
		switch name := strings.ToLower(p[0]); {
		case name == "charset":
			charsets = append(charsets, p[1])
		case strings.HasPrefix(name, "charset*"):
			return nil, errContentTypeCharset
		}
	}
	return charsets, nil
}

// splitContentType returns the parameters, as name and value, of a ct that is
// as a whole
//
//	type "/" subtype *( OWS ";" OWS name "=" ( quoted-string | run ) ) OWS [ ";" ]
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
