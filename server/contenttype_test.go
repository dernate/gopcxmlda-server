package server

import (
	"net/http"
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/internal/soap"
)

// TestContentTypeCharset_ReadFromAHeaderThatDoesNotParse: an unquoted action,
// which mime does not take, does not take the charset with it.
func TestContentTypeCharset_ReadFromAHeaderThatDoesNotParse(t *testing.T) {
	for _, contentType := range []string{
		`application/soap+xml; charset=ISO-8859-1; action=urn:a`,
		`application/soap+xml; action=urn:a; charset=iso-8859-1`,
		"application/soap+xml;action=urn:a \t;CHARSET=\"ISO-8859-1\" ;",
		`text/xml; a="x; charset=utf-8"; b=urn:b; charset=ISO-8859-1`,
		`text/xml; a="\"; charset=utf-8"; b=urn:b; charset=ISO-8859-1`,
		`text/xml; charset=iso-8859-1; charset=latin1; x=y:z`,
	} {
		ns := soap.NS11
		if strings.HasPrefix(contentType, "application") {
			ns = soap.NS12
		}
		// Bytes that are UTF-8 as well, and bytes that are not.
		for sent, want := range map[string]string{"\xc3\xbc": "\u00c3\u00bc", "\xfc": "ü"} {
			for _, declaration := range []string{"", `<?xml version="1.0" encoding="ISO-8859-1"?>`} {
				status, reply, written := postWritten(t, declaration+utf8Request(ns, "", "", sent, ""), contentType)
				if status != http.StatusOK || written == nil || *written != want {
					t.Errorf("%q, %q: status %d, the backend got %s, want %q\n%s", contentType, sent, status, quoted(written), want, reply)
				}
			}
		}
	}
}

// TestContentType_UnreadableIsRefused: a header whose charset cannot be read
// is a fault of the sender, in the SOAP version of the request, and nothing
// reaches the backend.
func TestContentType_UnreadableIsRefused(t *testing.T) {
	for _, parameters := range []string{
		// A quoted value that ends in a backslash does not end.
		`charset="l1\`,
		`a=b:c; charset="\`,
		`charset="ISO-8859-1`,
		`charset="ISO-8859-1"x`,
		`charset=ISO 8859-1`,
		`charset=ISO-8859-1, action="a"`,
		`charset=="ISO-8859-1"`,
		`action="urn:a; charset=ISO-8859-1`,
		// The extended and continued forms of RFC 2231, alone, over a plain
		// charset and under one: never read.
		`charset*=utf-8''utf-8`,
		`charset=iso-8859-1; charset*=utf-8''utf-8`,
		`charset*=utf-8''utf-8; charset=iso-8859-1`,
		`charset=iso-8859-1; charset*0=utf-8`,
		`charset=koi8-r; charset*=utf-8''utf-8`,
		`charset=utf-8; charset*=utf-8''koi8-r`,
		`charset=utf-8; charset*=koi8-r''iso-8859-1`,
		`charset=utf-8; charset*`,
		`charset=utf-8; charset*1=iso-8859-1`,
		`charset*0=utf-8; charset*1=""`,
		`charset*0*=utf-8''utf; charset*1=-8`,
		`CharSet*=utf-8''utf-8; charset=utf-8`,
		"charset*\u00a0=utf-8''utf-8",
		`a="x\"y"; charset*=utf-8''utf-8`,
		`a=b:c; charset*=utf-8''utf-8`,
		// Empty parameters change nothing about these.
		`; charset*=utf-8''utf-8`,
		`charset=utf-8;; charset*=utf-8''utf-8`,
		`charset*=utf-8''utf-8;;`,
		`;; charset="utf-8`,
	} {
		for ns, mediaType := range map[string]string{soap.NS11: "text/xml", soap.NS12: "application/soap+xml"} {
			checkRefused(t, ns, mediaType+"; "+parameters, "malformed request: the Content-Type")
		}
	}
}

// checkRefused sends a request in the SOAP version ns under contentType and
// fails unless it is answered with a fault of the sender in that version whose
// text has want, without a call of the backend.
func checkRefused(t *testing.T, ns, contentType, want string) {
	t.Helper()
	status, reply, written := postWritten(t, utf8Request(ns, "", "", "v", ""), contentType)
	code := ":Client<"
	if ns == soap.NS12 {
		code = ":Sender<"
	}
	if status != http.StatusInternalServerError || written != nil || !strings.Contains(reply, ns) ||
		!strings.Contains(reply, code) || !strings.Contains(reply, want) {
		t.Errorf("%q: status %d, the backend got %s; want a fault of the sender with %q\n%s", contentType, status, quoted(written), want, reply)
	}
}

// TestContentType_Statuses: which media types are answered 415, and what
// becomes of the other headers, for a document in ASCII, which is the same
// text in every encoding but UTF-16.
func TestContentType_Statuses(t *testing.T) {
	const ok, no, refused = http.StatusOK, http.StatusUnsupportedMediaType, http.StatusInternalServerError
	for contentType, want := range map[string]int{
		"": ok, "text/xml": ok, "TEXT/XML": ok, " text/xml ": ok, "text/xml;": ok, "application/soap+xml": ok,
		"application/xml": ok, "Application/XML; q=1": ok,
		"TEXT/XML; CHARSET=ISO-8859-1": ok, "text/xml;charset=iso-8859-1": ok, `text/xml; charset="iso-8859-1"`: ok,
		"text/xml; charset = iso-8859-1": ok, "text/xml ;charset=iso-8859-1 ;": ok, "text/xml; charset =\t\"iso-8859-1\" ": ok,
		"text/xml; charset=windows-1252": ok, "text/xml; charset=utf-8": ok, "text/xml; charset=us-ascii": ok,
		"text/xml; charset=latin1": ok, "text/xml; charset=l1": ok, "text/xml; charset=cp1252": ok,
		"text/xml; charset=ISO_8859-1": ok, "text/xml; charset=ISO_8859-1:1987": ok, `text/xml; charset="ISO_8859-1:1987"`: ok,
		"text/xml; charset=iso-ir-100": ok, "text/xml; charset=csISOLatin1": ok,
		"text/xml; charset=utf-8; charset=UTF-8": ok, "text/xml; charset=utf-8; charset=iso-8859-1": ok,
		"text/xml; charset=iso-8859-1; charset=latin1": ok,
		`text/xml; action="a;charset=utf-16"`:          ok, `text/xml; action="a;charset=iso-8859-1"; x=y:z`: ok,
		`text/xml; action="a\";charset=utf-8"; charset=iso-8859-1; x=y:z`: ok,
		"text/xml; xcharset=iso-8859-1":                                   ok, "text/xml; xcharset=iso-8859-1; y=a:b": ok,
		"text/xml; action=urn:a; charset=iso-8859-1": ok, "application/soap+xml; charset=iso-8859-1; action=urn:a": ok,
		"text/xml; charset\u00a0=iso-8859-1": ok, // A parameter may be empty (RFC 9110 §5.6.6).
		"text/xml;;":                         ok, "text/xml;; charset=iso-8859-1": ok, "application/soap+xml;;charset=utf-8": ok,
		"text/xml; charset=utf-8;;": ok, "text/xml; ;\t; charset=utf-8 ; ;": ok, "text/xml;; action=urn:a;;": ok,
		// Only the names of parameters count, not what stands in a value.
		`text/xml; action="urn:charset*"`: ok, `text/xml; action="charset*=x"`: ok, `text/xml; action="charset=x"`: ok,
		`text/xml; action="a; charset*=x"; charset=utf-8`: ok, `text/xml; action="a\"; charset*=x"`: ok,
		`text/xml; action="urn:charset*"; x=y:z`: ok, "text/xml; action=urn:charset*": ok,
		"text/xml; foo": ok, "text/xml; =x": ok, "text/xml; a=1; a=2": ok,
		"text/xml; charsét=iso-8859-1": ok,
		// No charset can be hiding behind this backslash.
		`text/xml; a=b:c; x="\`: ok,
		// UTF-16 of a document that is not in it.
		"text/xml; charset=utf-16": refused,
		// Names that are not known, or are none.
		"text/xml; charset=iso-8859-15": refused, "text/xml; charset=koi8-r": refused, "text/xml; charset=utf-7": refused,
		"text/xml; charset=shift_jis": refused, "text/xml; charset=nonsense": refused,
		"text/xml; charset='iso-8859-1'": refused, `text/xml; charset=""`: refused, "text/xml; charset=": refused,
		`text/xml; charset=" iso-8859-1 "`: refused, "text/xml; charset=; charset=iso-8859-1": refused,
		"text/xml; charset*=koi8-r''iso-8859-1": refused, "text/xml; charset*=utf-8''iso-8859-1; x=a:b": refused,
		"text/xml; charset*=utf-8''iso-8859-1": refused, "text/xml; charset*0=iso-8859; charset*1=-1": refused,
		// Headers that could name one the server cannot read.
		"text/xml; charset": refused, "text/xml; action=urn:a charset=iso-8859-1": refused, "text/xml; action=urn:a, charset=iso-8859-1": refused,
		`text/xml; action="urn:a" charset=iso-8859-1`: refused, `text/xml; action="urn:a", charset=iso-8859-1`: refused,
		`text/xml; action="urn:a"charset=iso-8859-1`: refused, "text/xml; charset=iso-8859-1 (Latin)": refused,
		"text/xml; (c) charset=iso-8859-1": refused, "text/xml; charset=(c) iso-8859-1": refused,
		`text/xml; charset="iso-8859-1" (c)`: refused, `text/xml; "charset"=iso-8859-1`: refused,
		"text/xml; charset:iso-8859-1": refused, "text/xml; char set=iso-8859-1": ok, "text/xml; charset=iso-8859-1é": refused,
		`text/xml; charset="iso-8859-1`: refused, `text/xml; charset="iso-8859-1"x`: refused,
		`text/xml; x="; charset=iso-8859-1`: refused,
		// Not a media type the server reads, whatever else the header says.
		"application/json": no, "text/plain": no, "text/html; charset=utf-8": no, `multipart/related; type="text/xml"`: no,
		"application/x-www-form-urlencoded": no, "text/xml, application/json": no, "text/xml charset=iso-8859-1": no,
		"text/xml, charset=iso-8859-1": no, "text /xml": no, "; charset=utf-8": no, ";": no, "garbage": no,
		"application/octet-stream; charset=utf-8": no, "text/plain; charset=iso-8859-1": no,
		"text/plain; " + strings.Repeat("a=b; ", 1000): no,
	} {
		if want == refused {
			// Every refusal: the SOAP version of the request, a text that
			// says why, no call of the backend.
			for _, ns := range []string{soap.NS11, soap.NS12} {
				checkRefused(t, ns, contentType, "malformed request: ")
			}
			continue
		}
		status, reply, _ := postWritten(t, utf8Request(soap.NS11, "", "", "v", ""), contentType)
		if status != want {
			t.Errorf("%q: status %d, want %d\n%s", contentType, status, want, reply)
		}
	}
}
