package server

import (
	"encoding/binary"
	"net/http"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/dernate/gopcxmlda-server/internal/soap"
)

// TestXMLDeclaration_TheDeclaredEncodingIsApplied: however the declaration is
// written that XML 1.0 allows ([23]-[26], [80], [81]), the backend receives the
// characters that were sent in the encoding it names.
func TestXMLDeclaration_TheDeclaredEncodingIsApplied(t *testing.T) {
	utf16LE := func(s string) string {
		var out []byte
		for _, u := range utf16.Encode([]rune("\ufeff" + s)) {
			out = binary.LittleEndian.AppendUint16(out, u)
		}
		return string(out)
	}
	for _, enc := range []struct {
		name, sent, want string // want "": refused
		encode           func(string) string
	}{
		{"UTF-8", "a\xc3\xbc", "aü", nil},
		{"ISO-8859-1", "a\xc3\xbc", "a\u00c3\u00bc", nil},
		{"Windows-1252", "a\x80\xbc", "a€¼", nil},
		{"US-ASCII", "abc", "abc", nil},
		{"US-ASCII", "a\xc3\xbc", "", nil},
		{"UTF-16", "aü€", "aü€", utf16LE},
	} {
		for _, eq := range []string{"=", " =", "= ", "  =  ", "\t=\t", "\n=\n", "\r\n=\r\n"} {
			for _, q := range []string{`"`, `'`} {
				for _, name := range []string{strings.ToUpper(enc.name), strings.ToLower(enc.name), mixedCase(enc.name)} {
					declaration := "<?xml version" + eq + q + "1.0" + q + " encoding" + eq + q + name + q + " standalone" + eq + q + "yes" + q + " ?>"
					doc := declaration + utf8Request(soap.NS11, "", "", enc.sent, "")
					if enc.encode != nil {
						doc = enc.encode(doc)
					}
					status, reply, written := postWritten(t, doc, "text/xml")
					switch {
					case enc.want != "":
						if status != http.StatusOK || written == nil || *written != enc.want {
							t.Errorf("%q: status %d, the backend got %s, want %q\n%s", declaration, status, quoted(written), enc.want, reply)
						}
					case status != http.StatusInternalServerError || written != nil:
						t.Errorf("%q: status %d, the backend got %s; want a refusal", declaration, status, quoted(written))
					}
				}
			}
		}
	}
}

// TestXMLDeclaration_Malformed: what begins like a declaration and is none by
// the grammar is not read as no declaration.
func TestXMLDeclaration_Malformed(t *testing.T) {
	for name, declaration := range map[string]string{
		"nothing in it":                 `<?xml?>`,
		"no version":                    `<?xml encoding="UTF-8"?>`,
		"an unknown pseudo-attribute":   `<?xml version="1.0" charset="UTF-8"?>`,
		"wrong order":                   `<?xml version="1.0" standalone="yes" encoding="UTF-8"?>`,
		"encoding before version":       `<?xml encoding="UTF-8" version="1.0"?>`,
		"an unquoted value":             `<?xml version="1.0" encoding=ISO-8859-1?>`,
		"two encodings":                 `<?xml version="1.0" encoding="UTF-8" encoding="ISO-8859-1"?>`,
		"quotes that do not match":      `<?xml version="1.0" encoding="UTF-8'?>`,
		"no space between":              `<?xml version="1.0"encoding="UTF-8"?>`,
		"a name in another case":        `<?xml version="1.0" Encoding="ISO-8859-1"?>`,
		"an empty encoding name":        `<?xml version="1.0" encoding=""?>`,
		"no encoding name by [81]":      `<?xml version="1.0" encoding="8859-1"?>`,
		"standalone neither yes nor no": `<?xml version="1.0" standalone="maybe"?>`,
		"a value without a name":        `<?xml version="1.0" ="UTF-8"?>`,
		"not at the start":              ` <?xml version="1.0"?>`,
		"a second one":                  `<?xml version="1.0"?><?xml version="1.0"?>`,
	} {
		status, reply, written := postWritten(t, declaration+utf8Request(soap.NS11, "", "", "v", ""), "text/xml")
		if status != http.StatusInternalServerError || written != nil || !strings.Contains(reply, "malformed request: ") {
			t.Errorf("%s: status %d, the backend got %s\n%s", name, status, quoted(written), reply)
		}
	}
	// What only begins with the same letters is a processing instruction.
	for _, pi := range []string{`<?xml-stylesheet href="x"?>`, `<?xmlfoo?>`} {
		status, reply, written := postWritten(t, pi+utf8Request(soap.NS11, "", "", "v", ""), "text/xml")
		if status != http.StatusOK || written == nil {
			t.Errorf("%s: status %d\n%s", pi, status, reply)
		}
	}
	// A name by the grammar that the server does not read.
	status, reply, written := postWritten(t, `<?xml version="1.0" encoding = "EBCDIC"?>`+utf8Request(soap.NS11, "", "", "v", ""), "text/xml")
	if status != http.StatusInternalServerError || written != nil || !strings.Contains(reply, "unsupported character encoding") {
		t.Errorf("EBCDIC: status %d\n%s", status, reply)
	}
}

// TestContentTypeCharset_Forms: the parameter as RFC 9110 and MIME write it.
func TestContentTypeCharset_Forms(t *testing.T) {
	for _, contentType := range []string{
		`text/xml; charset=iso-8859-1`,
		`text/xml;charset="ISO-8859-1"`,
		`text/xml; charset = "Iso-8859-1"`,
		`TEXT/XML; foo=bar; CHARSET=ISO-8859-1; x="y; charset=utf-8"`,
		`application/soap+xml; action="urn:a"; charset=iso-8859-1`,
	} {
		ns := soap.NS11
		if strings.HasPrefix(contentType, "application") {
			ns = soap.NS12
		}
		status, reply, written := postWritten(t, utf8Request(ns, "", "", "\xc3\xbc", ""), contentType)
		if status != http.StatusOK || written == nil || *written != "\u00c3\u00bc" {
			t.Errorf("%q: status %d, the backend got %s\n%s", contentType, status, quoted(written), reply)
		}
	}
}

func mixedCase(s string) string {
	out := []byte(strings.ToLower(s))
	for i := 0; i < len(out); i += 2 {
		out[i] = strings.ToUpper(string(out[i]))[0]
	}
	return string(out)
}

func quoted(s *string) string {
	if s == nil {
		return "nothing"
	}
	return "\"" + *s + "\""
}
