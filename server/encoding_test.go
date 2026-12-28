package server

import (
	"context"
	"encoding/binary"
	"net/http"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/internal/soap"
)

// postWritten sends doc to a server with a backend that keeps the string of the
// one item written, and returns the status, the reply and that string, which is
// nil if nothing reached the backend.
func postWritten(t *testing.T, doc, contentType string) (int, string, *string) {
	t.Helper()
	var written *string
	h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: newTestReader(),
		Writer: funcWriter(func(_ context.Context, items []backend.WriteRequestItem) (writeResults, error) {
			s, err := items[0].Value.StringValue()
			if err != nil {
				t.Error(err)
			}
			written = &s
			return make(writeResults, len(items)), nil
		})}, Config{}, nil)
	resp := doPost(h, doc, contentType)
	return resp.StatusCode, readBody(t, resp), written
}

// TestInvalidEncoding_IsRefused: a document with a byte sequence that is not
// legal in its encoding is not processed (XML 1.0 §4.3.3), so no text other
// than the one that was sent reaches anybody: none with U+FFFD in place of what
// could not be converted, and none with something dropped.
func TestInvalidEncoding_IsRefused(t *testing.T) {
	const marker = "MARKER"
	units := func(s string) []uint16 { return utf16.Encode([]rune(s)) }
	exact := []uint16{'a', 0xd83d, 0xde00, 0xfffd, 'b'} // a, U+1F600, U+FFFD, b
	const exactText = "a\U0001F600\uFFFDb"
	cases := map[string]struct {
		value []uint16
		odd   bool
		valid bool
	}{
		"lone high surrogate":        {value: []uint16{'a', 0xd800, 'b'}},
		"high surrogate, then a tag": {value: []uint16{'a', 0xd800}},
		"lone low surrogate":         {value: []uint16{'a', 0xdc00, 'b'}},
		"surrogates the wrong way":   {value: []uint16{0xdc00, 0xd800}},
		"odd trailing byte":          {value: exact, odd: true},
		"surrogate pair and U+FFFD":  {value: exact, valid: true},
	}
	for version, ns := range map[string]string{"1.1": soap.NS11, "1.2": soap.NS12} {
		contentType := map[string]string{"1.1": "text/xml", "1.2": "application/soap+xml"}[version]
		before, after, _ := strings.Cut(utf8Request(ns, "", "", marker, ""), marker)
		for name, tc := range cases {
			for orderName, order := range map[string]binary.AppendByteOrder{"LE": binary.LittleEndian, "BE": binary.BigEndian} {
				for bomName, bom := range map[string]bool{"BOM": true, "no BOM": false} {
					t.Run(strings.Join([]string{version, name, orderName, bomName}, "/"), func(t *testing.T) {
						var all []uint16
						if bom {
							all = []uint16{0xfeff}
						}
						all = append(append(append(all, units(before)...), tc.value...), units(after)...)
						var doc []byte
						for _, u := range all {
							doc = order.AppendUint16(doc, u)
						}
						if tc.odd {
							doc = append(doc, 'x')
						}
						status, reply, written := postWritten(t, string(doc), contentType)
						if !strings.Contains(reply, ns) {
							t.Errorf("want a reply in SOAP %s:\n%s", version, reply)
						}
						if tc.valid {
							if status != http.StatusOK || written == nil || *written != exactText {
								t.Errorf("status %d, the backend got %v\n%s", status, written, reply)
							}
							return
						}
						if status != http.StatusInternalServerError || written != nil || !strings.Contains(reply, "not valid UTF-16") {
							got := "nothing"
							if written != nil {
								got = strings.ToValidUTF8(*written, "?")
							}
							t.Errorf("status %d, the backend got %q\n%s", status, got, reply)
						}
					})
				}
			}
		}
	}
}

// TestInvalidEncoding_OtherEncodings: every byte is a character of ISO-8859-1;
// US-ASCII ends at 0x7F. The five bytes that Windows-1252 does not assign stand
// for the control characters of the same value, which loses nothing.
func TestInvalidEncoding_OtherEncodings(t *testing.T) {
	for _, tc := range []struct {
		encoding, sent, want string // want "": refused
	}{
		{"ISO-8859-1", "a\x80\xfc", "a\u0080ü"},
		{"Windows-1252", "a\x80\xfc", "a€ü"},
		{"Windows-1252", "a\x81\x8d\x8f\x90\x9d", "a\u0081\u008d\u008f\u0090\u009d"},
		{"US-ASCII", "abc", "abc"},
		{"US-ASCII", "a\x80", ""},
		{"US-ASCII", "a\xc3\xbc", ""},
		{"US-ASCII", "<!--\xfc-->a", ""},
	} {
		doc := `<?xml version="1.0" encoding="` + tc.encoding + `"?>` + utf8Request(soap.NS11, "", "", tc.sent, "")
		status, reply, written := postWritten(t, doc, "text/xml")
		switch {
		case tc.want != "":
			if status != http.StatusOK || written == nil || *written != tc.want {
				t.Errorf("%s %q: status %d, the backend got %v, want %q\n%s", tc.encoding, tc.sent, status, written, tc.want, reply)
			}
		case status != http.StatusInternalServerError || written != nil || !strings.Contains(reply, "not valid US-ASCII"):
			t.Errorf("%s %q: status %d, the backend got %v; want a refusal\n%s", tc.encoding, tc.sent, status, written, reply)
		}
	}
}
