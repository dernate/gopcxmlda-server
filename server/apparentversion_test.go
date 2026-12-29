package server

import (
	"encoding/binary"
	"net/http"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/dernate/gopcxmlda-server/internal/soap"
)

// TestRefusalBeforeReading_SOAPVersion: a request that is refused without
// being read, here for its header or its XML declaration, is answered in the
// SOAP version of its root element, as a reader of XML finds it. If that
// cannot be found, the media type decides.
func TestRefusalBeforeReading_SOAPVersion(t *testing.T) {
	wide := func(order binary.AppendByteOrder, mark, doc string) string {
		out := []byte(mark)
		for _, u := range utf16.Encode([]rune(doc)) {
			out = order.AppendUint16(out, u)
		}
		return string(out)
	}
	long := strings.Repeat("x", 10_000)
	encodings := map[string]func(string) string{
		"UTF-8":              func(s string) string { return s },
		"UTF-8 with a mark":  func(s string) string { return "\xef\xbb\xbf" + s },
		"UTF-16LE":           func(s string) string { return wide(binary.LittleEndian, "\xff\xfe", s) },
		"UTF-16BE":           func(s string) string { return wide(binary.BigEndian, "\xfe\xff", s) },
		"UTF-16LE, no mark":  func(s string) string { return wide(binary.LittleEndian, "", s) },
		"UTF-16BE, no mark":  func(s string) string { return wide(binary.BigEndian, "", s) },
		"a long prolog":      func(s string) string { return "\r\n <!--" + long + "--> <?p " + long + "?>\n" + s },
		"ISO-8859-1 in root": func(s string) string { return strings.Replace(s, "Envelope ", "Envelope a=\"\xfc\" ", 1) },
	}
	other := map[string]string{soap.NS11: soap.NS12, soap.NS12: soap.NS11}
	media := map[string]string{soap.NS11: "text/xml", soap.NS12: "application/soap+xml"}
	check := func(name, doc, contentType, want string) {
		t.Helper()
		status, reply, written := postWritten(t, doc, contentType)
		code := ":Client<"
		if want == soap.NS12 {
			code = ":Sender<"
		}
		if status != http.StatusInternalServerError || written != nil || !strings.Contains(reply, `="`+want+`"`) || !strings.Contains(reply, code) {
			t.Errorf("%s, as %s: status %d, want a fault of the sender in %s\n%.700s", name, contentType, status, want, reply)
		}
	}
	for _, ns := range []string{soap.NS11, soap.NS12} {
		envelope := utf8Request(ns, "", "", "v", "")
		comment := "<!-- " + other[ns] + " --><?pi " + other[ns] + " ?>"
		// The media type of the other version, so that it cannot give the answer.
		contentType := media[other[ns]]
		for name, encode := range encodings {
			check(name+", header", encode(envelope), contentType+"; charset*=utf-8''utf-8", ns)
			if name != "a long prolog" { // before which no declaration can stand
				check(name+", declaration", encode(`<?xml version="1.0" encoding=x?>`+envelope), contentType, ns)
			}
			check(name+", comment", encode(comment+envelope), contentType+`; charset="utf-8`, ns)
		}
		// Where no root of SOAP is to be found, the media type decides.
		for name, doc := range map[string]string{
			"no element":                   "<!-- " + ns + " -->",
			"another root":                 `<a xmlns:s="` + ns + `">` + envelope + "</a>",
			"a root beyond the bound":      "<!--" + strings.Repeat("x", 100_000) + "-->" + envelope,
			"a comment that does not end":  "<!-- " + envelope,
			"a root tag that does not end": `<s:Envelope xmlns:s="` + ns + `"`,
		} {
			for _, named := range []string{soap.NS11, soap.NS12} {
				check(name+" ("+ns+")", doc, media[named]+"; charset*=utf-8''utf-8", named)
			}
		}
	}
}
