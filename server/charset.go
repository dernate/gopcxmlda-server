package server

import (
	"errors"
	"mime"
	"strings"
)

var (
	errCharsetAmbiguous  = errors.New("the Content-Type names two different charsets")
	errCharsetUnreadable = errors.New("the Content-Type has a charset parameter that cannot be read")
)

// charsetOf returns the charset the Content-Type ct names, "" if it names
// none. It refuses one that names two, or one that cannot be read: reading the
// document in another encoding than the client named would change its text.
//
// mime.ParseMediaType rejects a header as a whole for one parameter that is
// not written as MIME has it, such as an unquoted action=urn:a, which SOAP 1.2
// clients send. The charset is then looked for parameter by parameter.
func charsetOf(ct string) (string, error) {
	if _, params, err := mime.ParseMediaType(ct); err == nil {
		return params["charset"], nil
	}
	_, rest, _ := strings.Cut(ct, ";") // what precedes it is the media type
	charset := ""
	for rest != "" {
		name, value, readable, after := cutParameter(rest)
		rest = after
		switch {
		case strings.EqualFold(name, "charset"):
		case len(name) >= len("charset*") && strings.EqualFold(name[:len("charset*")], "charset*"):
			return "", errCharsetUnreadable // RFC 2231, of no use for this name
		case !readable && strings.Contains(strings.ToLower(value), "charset"):
			return "", errCharsetUnreadable // a quoted string that swallows one
		default:
			continue
		}
		switch {
		case !readable || value != "" && !isCharsetName(value):
			return "", errCharsetUnreadable
		case value == "":
		case charset != "" && !strings.EqualFold(charset, value):
			return "", errCharsetAmbiguous
		default:
			charset = value
		}
	}
	return charset, nil
}

// cutParameter splits off the first of the parameters in s, which are divided
// by ";" outside quoted strings. A quoted string is a value that begins with a
// quote; it is returned without its quotes. readable is false for one that
// does not end, or has something behind it; value is then what was found.
func cutParameter(s string) (name, value string, readable bool, rest string) {
	end := strings.IndexByte(s, ';')
	if end < 0 {
		end = len(s)
	}
	name, value, found := strings.Cut(s[:end], "=")
	name = strings.TrimSpace(name)
	after := ""
	if end < len(s) {
		after = s[end+1:]
	}
	if !found {
		return name, "", true, after
	}
	quoted, isQuoted := strings.CutPrefix(strings.TrimSpace(s[strings.IndexByte(s, '=')+1:]), `"`)
	if !isQuoted {
		return name, strings.TrimSpace(value), true, after
	}
	var text strings.Builder
	for i := 0; i < len(quoted); i++ {
		switch quoted[i] {
		case '\\':
			if i++; i < len(quoted) {
				text.WriteByte(quoted[i])
			}
		case '"':
			tail, rest, _ := strings.Cut(quoted[i+1:], ";")
			return name, text.String(), strings.TrimSpace(tail) == "", rest
		default:
			text.WriteByte(quoted[i])
		}
	}
	return name, quoted, false, ""
}

// isCharsetName reports whether s consists of what names of character sets are
// made of: the characters of a MIME token, and the ":" of ISO_8859-1:1987.
func isCharsetName(s string) bool {
	for _, c := range []byte(s) {
		if c <= ' ' || c >= 0x7f || strings.IndexByte(`()<>@,;\"/[]?=`, c) >= 0 {
			return false
		}
	}
	return true
}
