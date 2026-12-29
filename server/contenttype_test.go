package server

import (
	"net/http"
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/internal/soap"
)

// TestContentTypeCharset_ReadFromAHeaderThatDoesNotParse: one sloppy parameter,
// an unquoted action for example, does not take the charset with it. The
// document would be read in another encoding than the client named.
func TestContentTypeCharset_ReadFromAHeaderThatDoesNotParse(t *testing.T) {
	for _, contentType := range []string{
		`application/soap+xml; charset=ISO-8859-1; action=urn:a`,
		`application/soap+xml; action=urn:a; charset=iso-8859-1`,
		`application/soap+xml; action=urn:a;CHARSET = "ISO-8859-1" `,
		`text/xml; charset=Windows-1252; foo`,
		`text/xml; =x; charset=ISO-8859-1;`,
		`text/xml; a="x; charset=utf-8"; b=urn:b; charset=ISO-8859-1`,
		`text/xml; a="\"; charset=utf-8"; b=urn:b; charset=ISO-8859-1`,
		`text/xml; action=urn:a"b; charset=ISO-8859-1`,
		`text/xml; charset=iso-8859-1; charset=ISO-8859-1; x=y:z`,
		`text/xml; charset=ISO-8859-1; charset=iso-8859-1`,
		`text/xml; charset=; charset=ISO-8859-1; x=y:z`,
	} {
		ns := soap.NS11
		if strings.HasPrefix(contentType, "application") {
			ns = soap.NS12
		}
		// Bytes that are UTF-8 as well, and bytes that are not.
		for sent, want := range map[string]string{"\xc3\xbc": "\u00c3\u00bc", "\xfc": "ü"} {
			status, reply, written := postWritten(t, utf8Request(ns, "", "", sent, ""), contentType)
			if status != http.StatusOK || written == nil || *written != want {
				t.Errorf("%q, %q: status %d, the backend got %s, want %q\n%s", contentType, sent, status, quoted(written), want, reply)
			}
		}
		// The document's own declaration goes first.
		doc := `<?xml version="1.0" encoding="UTF-8"?>` + utf8Request(ns, "", "", "\xc3\xbc", "")
		status, reply, written := postWritten(t, doc, contentType)
		if status != http.StatusOK || written == nil || *written != "ü" {
			t.Errorf("%q, declared UTF-8: status %d, the backend got %s\n%s", contentType, status, quoted(written), reply)
		}
	}
}

// TestContentTypeCharset_RefusedRatherThanGuessed: two charsets, or one that
// cannot be read, in a header that parses or not.
func TestContentTypeCharset_RefusedRatherThanGuessed(t *testing.T) {
	for _, parameters := range []string{
		`charset=utf-8; charset=iso-8859-1`,
		`charset="utf-8"; charset=ISO-8859-1; action=urn:a`,
		`charset=ISO-8859-1; action=urn:a; Charset=utf-8`,
		`charset="ISO-8859-1`,
		`charset="ISO-8859-1"x`,
		`charset=ISO 8859-1`,
		`charset=ISO-8859-1, action="a"`,
		`charset=="ISO-8859-1"`,
		`charset*=utf-8''ISO-8859-1; action=urn:a`,
		`action="urn:a; charset=ISO-8859-1`,
	} {
		for ns, mediaType := range map[string]string{soap.NS11: "text/xml", soap.NS12: "application/soap+xml"} {
			contentType := mediaType + "; " + parameters
			status, reply, written := postWritten(t, utf8Request(ns, "", "", "v", ""), contentType)
			if status != http.StatusInternalServerError || written != nil || !strings.Contains(reply, ns) ||
				!strings.Contains(reply, "malformed request: the Content-Type") {
				t.Errorf("%q: status %d, the backend got %s\n%s", contentType, status, quoted(written), reply)
			}
		}
	}
}

// TestContentType_WhatIsAnswered415: reading the charset did not change which
// media types the server takes. The statuses are those of before, but for the
// two headers whose charset is ambiguous or cannot be read.
func TestContentType_WhatIsAnswered415(t *testing.T) {
	const ok, no, refused = http.StatusOK, http.StatusUnsupportedMediaType, http.StatusInternalServerError
	for contentType, want := range map[string]int{
		"": ok, "text/xml": ok, "TEXT/XML": ok, " text/xml ": ok, "text/xml;": ok,
		"text/xml; charset=utf-8": ok, `text/xml;charset="utf-8"`: ok, "application/soap+xml": ok,
		`application/soap+xml; charset=utf-8; action="urn:a"`: ok, "application/soap+xml; charset=utf-8; action=urn:a": ok,
		"application/xml": ok, "Application/XML; q=1": ok,
		"application/json": no, "text/plain": no, "text/html; charset=utf-8": no, `multipart/related; type="text/xml"`: no,
		"application/x-www-form-urlencoded": no, "text/xml, application/json": no, "text/xml charset=utf-8": no,
		"text /xml": no, "; charset=utf-8": no, ";": no, "garbage": no, "application/octet-stream; charset=utf-8": no,
		"text/plain; charset=utf-8; charset=iso-8859-1": no,
		"application/soap+xml;;charset=utf-8":           ok, "text/xml; foo": ok, "text/xml; =x": ok, "text/xml; a=1; a=2": ok,
		// No value is no name.
		"text/xml; charset": ok, "text/xml; charset=": ok, `text/xml; charset=""`: ok,
		"text/xml; charset=utf-8; charset=utf-8": ok, "text/xml; charset=utf-8; charset=UTF-8": ok,
		`text/xml; charset="utf-8`:                    refused,
		"text/xml; charset=utf-8; charset=iso-8859-1": refused,
	} {
		status, reply, _ := postWritten(t, utf8Request(soap.NS11, "", "", "v", ""), contentType)
		if status != want {
			t.Errorf("%q: status %d, want %d\n%s", contentType, status, want, reply)
		}
	}
}
