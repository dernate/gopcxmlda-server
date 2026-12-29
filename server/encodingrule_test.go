package server

import (
	"context"
	"encoding/binary"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/internal/soap"
)

// TestEncodingRule: up to three things name the encoding of a request, a
// byte-order mark (or the first bytes of UTF-16), the charset of the
// Content-Type and the XML declaration. The document is processed if every
// name is known and it is the same text under each; else the request is
// refused and nothing reaches the backend.
func TestEncodingRule(t *testing.T) {
	const bom = "\xef\xbb\xbf"
	const ue, latin = "\xc3\xbc", "\xfc" // ü in UTF-8 and in ISO-8859-1
	const asLatin = "\u00c3\u00bc"       // what the two bytes of UTF-8 are in ISO-8859-1
	const unknown, differ = "unsupported character encoding", "not the same text"
	const invalid, not16 = "is not valid", "is not encoded in UTF-16"
	wide := func(order binary.AppendByteOrder, mark bool) func(string) string {
		return func(s string) string {
			if mark {
				s = "\ufeff" + s
			}
			var out []byte
			for _, u := range utf16.Encode([]rune(s)) {
				out = order.AppendUint16(out, u)
			}
			return string(out)
		}
	}
	le, be := wide(binary.LittleEndian, true), wide(binary.BigEndian, true)
	bareLE, bareBE := wide(binary.LittleEndian, false), wide(binary.BigEndian, false)
	for name, c := range map[string]struct {
		mark, charset, declared, value string
		encode                         func(string) string
		want, refused                  string
	}{
		"nothing named":                      {value: ue, want: "ü"},
		"nothing named, not UTF-8":           {value: latin, refused: invalid},
		"mark":                               {mark: bom, value: ue, want: "ü"},
		"mark, UTF-8 twice":                  {mark: bom, charset: "utf8", declared: "UTF-8", value: ue, want: "ü"},
		"mark against charset":               {mark: bom, charset: "iso-8859-1", value: "a", refused: differ},
		"mark against declaration":           {mark: bom, declared: "ISO-8859-1", value: "a", refused: differ},
		"mark against Windows-1252":          {mark: bom, declared: "Windows-1252", value: "a", refused: differ},
		"mark against US-ASCII":              {mark: bom, declared: "US-ASCII", value: "a", refused: invalid},
		"mark against UTF-16":                {mark: bom, declared: "UTF-16", value: "a", refused: not16},
		"mark against an unknown name":       {mark: bom, declared: "EBCDIC", value: "a", refused: unknown},
		"declaration":                        {declared: "latin1", value: ue, want: asLatin},
		"charset":                            {charset: "cp819", value: ue, want: asLatin},
		"charset Windows-1252":               {charset: "cp1252", value: "\x80", want: "€"},
		"declaration and charset agree":      {charset: "latin1", declared: "IBM819", value: latin, want: "ü"},
		"ASCII is the same in both":          {charset: "utf-8", declared: "ISO-8859-1", value: "a", want: "a"},
		"declaration against charset":        {charset: "utf-8", declared: "ISO-8859-1", value: ue, refused: differ},
		"charset against declaration":        {charset: "iso-8859-1", declared: "UTF-8", value: ue, refused: differ},
		"bytes illegal in one of them":       {charset: "utf-8", declared: "ISO-8859-1", value: latin, refused: invalid},
		"US-ASCII":                           {charset: "US-ASCII", value: "a", want: "a"},
		"a byte that US-ASCII does not have": {charset: "us", value: ue, refused: invalid},
		"Latin-1 and Windows-1252 apart":     {charset: "latin1", declared: "windows-1252", value: "\x80", refused: differ},
		"and together":                       {charset: "latin1", declared: "windows-1252", value: latin, want: "ü"},
		"unknown charset":                    {charset: "koi8-r", value: "a", refused: unknown},
		"unknown declaration":                {declared: "koi8-r", value: "a", refused: unknown},
		"unknown charset beside a known one": {charset: "shift_jis", declared: "UTF-8", value: "a", refused: unknown},
		"charset UTF-16 of a UTF-8 document": {charset: "utf-16", value: "a", refused: not16},
		// Every one of several charsets counts, wherever it stands.
		"a second charset that differs":                  {charset: "utf-8; charset=iso-8859-1", value: ue, refused: differ},
		"charsets that differ around an empty parameter": {charset: "utf-8;; charset=iso-8859-1", value: ue, refused: differ},
		"a first charset that differs":                   {charset: "iso-8859-1; charset=utf-8", value: ue, refused: differ},
		"a second charset unknown":                       {charset: "utf-8; charset=koi8-r", value: "a", refused: unknown},

		"UTF-16LE":                {encode: le, value: "ü€", want: "ü€"},
		"UTF-16BE":                {encode: be, value: "ü€", want: "ü€"},
		"UTF-16 without a mark":   {encode: bareLE, value: "ü€", want: "ü€"},
		"UTF-16, all named":       {encode: le, charset: "utf-16", declared: "UTF-16", value: "ü", want: "ü"},
		"UTF-16LE, order named":   {encode: le, charset: "UTF-16LE", declared: "utf-16le", value: "ü", want: "ü"},
		"UTF-16BE, order named":   {encode: bareBE, charset: "utf-16be", value: "ü", want: "ü"},
		"the other order":         {encode: le, charset: "utf-16be", value: "a", refused: differ},
		"the other order, bare":   {encode: bareBE, declared: "UTF-16LE", value: "a", refused: differ},
		"UTF-16 declaring UTF-8":  {encode: le, declared: "UTF-8", value: "a", refused: invalid},
		"UTF-16 declaring latin1": {encode: bareLE, declared: "ISO-8859-1", value: "a", refused: differ},
		"UTF-16 and charset utf8": {encode: bareLE, charset: "utf-8", value: "a", refused: differ},
	} {
		for ns, mediaType := range map[string]string{soap.NS11: "text/xml", soap.NS12: "application/soap+xml"} {
			doc := utf8Request(ns, "", "", c.value, "")
			if c.declared != "" {
				doc = `<?xml version="1.0" encoding="` + c.declared + `"?>` + doc
			}
			doc = c.mark + doc
			if c.encode != nil {
				doc = c.encode(doc)
			}
			contentType := mediaType
			if c.charset != "" {
				contentType += "; charset=" + c.charset
			}
			status, reply, written := postWritten(t, doc, contentType)
			switch {
			case c.refused == "":
				if status != http.StatusOK || written == nil || *written != c.want {
					t.Errorf("%s: status %d, the backend got %s, want %q\n%s", name, status, quoted(written), c.want, reply)
				}
			case status != http.StatusInternalServerError || written != nil || !strings.Contains(reply, "malformed request: ") ||
				!strings.Contains(reply, c.refused) || !strings.Contains(reply, ns):
				t.Errorf("%s: status %d, the backend got %s, want a refusal (%s) in %s\n%s", name, status, quoted(written),
					c.refused, ns, reply)
			}
		}
	}
}

// TestContentType_HeaderLines: the field takes one value.
func TestContentType_HeaderLines(t *testing.T) {
	for name, c := range map[string]struct {
		lines []string
		want  int
	}{
		"twice the same":   {[]string{"text/xml; charset=utf-8", "text/xml; charset=utf-8"}, http.StatusOK},
		"a second charset": {[]string{"text/xml", "text/xml; charset=iso-8859-1"}, http.StatusInternalServerError},
		"two charsets":     {[]string{"text/xml; charset=utf-8", "text/xml; charset=iso-8859-1"}, http.StatusInternalServerError},
		"an empty first":   {[]string{"", "text/xml"}, http.StatusInternalServerError},
		"415 as before":    {[]string{"text/plain", "text/xml"}, http.StatusUnsupportedMediaType},
	} {
		for ns, code := range map[string]string{soap.NS11: ":Client<", soap.NS12: ":Sender<"} {
			calls := 0
			h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: newTestReader(),
				Writer: funcWriter(func(_ context.Context, items []backend.WriteRequestItem) (writeResults, error) {
					calls++
					return make(writeResults, len(items)), nil
				})}, Config{}, nil)
			r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(utf8Request(ns, "", "", "v", "")))
			r.Header["Content-Type"] = c.lines
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			reply := w.Body.String()
			if w.Code != c.want {
				t.Errorf("%s: status %d, want %d\n%s", name, w.Code, c.want, reply)
			}
			if c.want == http.StatusInternalServerError && (calls != 0 || !strings.Contains(reply, ns) ||
				!strings.Contains(reply, code) || !strings.Contains(reply, "malformed request: ")) {
				t.Errorf("%s: %d calls of the backend; want none and a fault of the sender in %s\n%s", name, calls, ns, reply)
			}
		}
	}
}

// TestEncodingRule_Bounds: what takes long to read is refused before it is
// read, and a long name is not quoted whole.
func TestEncodingRule_Bounds(t *testing.T) {
	doc := utf8Request(soap.NS11, "", "", "v", "")
	for name, c := range map[string]struct{ doc, contentType, reason string }{
		// The header of the review: quadratic in the scan it had.
		"a header of 1 MiB": {doc, "text/xml; a=b:c;" + strings.Repeat("a=;", 100_000) + strings.Repeat("\u3000", 250_000),
			"Content-Type is longer than 1024 bytes"},
		"a header just too long": {doc, "text/xml; a=" + strings.Repeat("b", 1013), "Content-Type is longer"},
		"white space in the declaration": {`<?xml version="1.0"` + strings.Repeat(" ", 1<<20) + `?>` + doc, "text/xml",
			"longer than 1024 bytes"},
		"a long encoding name": {`<?xml version="1.0" encoding="` + strings.Repeat("z", 900) + `"?>` + doc, "text/xml",
			"unsupported character encoding"},
		"a long charset": {doc, "text/xml; charset=" + strings.Repeat("z", 900), "unsupported character encoding"},
	} {
		start := time.Now()
		status, reply, written := postWritten(t, c.doc, c.contentType)
		if took := time.Since(start); took > 2*time.Second {
			t.Errorf("%s: answered after %v", name, took)
		}
		if status != http.StatusInternalServerError || written != nil || !strings.Contains(reply, c.reason) ||
			strings.Contains(reply, strings.Repeat("z", 300)) {
			t.Errorf("%s: status %d\n%.600s", name, status, reply)
		}
	}
	if status, reply, _ := postWritten(t, doc, "text/xml; a="+strings.Repeat("b", 1012)); status != http.StatusOK {
		t.Errorf("a header of 1024 bytes: status %d\n%s", status, reply)
	}
}

// TestEncodingRefusals_SOAPVersion: a refusal is answered in the SOAP version
// of the Envelope. Where that cannot be read, the media type decides, as it
// does for what is refused before the request is read.
func TestEncodingRefusals_SOAPVersion(t *testing.T) {
	const badDeclaration = `<?xml version="1.0" encoding=x?>`
	for name, c := range map[string]struct {
		doc       func(ns string) string
		parameter string
		readable  bool // the Envelope's namespace can be seen
	}{
		"malformed declaration, nothing more":      {func(string) string { return badDeclaration + "<a/>" }, "", false},
		"EBCDIC":                                   {func(string) string { return "\x4c\x6f\xa7\x94\x93\x6e" }, "", false},
		"malformed declaration before an Envelope": {func(ns string) string { return badDeclaration + utf8Request(ns, "", "", "v", "") }, "", true},
		"unknown declared name": {func(ns string) string {
			return `<?xml version="1.0" encoding="koi8-r"?>` + utf8Request(ns, "", "", "v", "")
		}, "", true},
		"unknown charset":    {func(ns string) string { return utf8Request(ns, "", "", "v", "") }, "; charset=koi8-r", true},
		"two that differ":    {func(ns string) string { return utf8Request(ns, "", "", "\xc3\xbc", "") }, "; charset=utf-8; charset=latin1", true},
		"illegal bytes":      {func(ns string) string { return utf8Request(ns, "", "", "\xfc", "") }, "", true},
		"unreadable header":  {func(ns string) string { return utf8Request(ns, "", "", "v", "") }, `; charset="utf-8`, true},
		"extended parameter": {func(ns string) string { return utf8Request(ns, "", "", "v", "") }, "; charset*=utf-8''utf-8", true},
	} {
		for _, envelope := range []string{soap.NS11, soap.NS12} {
			for mediaType, named := range map[string]string{"text/xml": soap.NS11, "application/soap+xml": soap.NS12} {
				want := named
				if c.readable {
					want = envelope
				}
				status, reply, written := postWritten(t, c.doc(envelope), mediaType+c.parameter)
				if status != http.StatusInternalServerError || written != nil || !strings.Contains(reply, `="`+want+`"`) {
					t.Errorf("%s, Envelope of %s as %s: status %d, want a fault in %s\n%s", name, envelope, mediaType, status, want, reply)
				}
			}
		}
	}
}
