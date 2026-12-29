package server

import (
	"net/http"
	"runtime"
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/clock"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

const latin1Declaration = `<?xml version="1.0" encoding="iso-8859-1"?>`

// allocatedDuring reports how many bytes f allocated, cumulatively. The
// tests in this package do not run in parallel with it, and the bounds it
// is compared with leave room for unrelated background allocation.
func allocatedDuring(f func()) uint64 {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	f()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

// TestServeHTTP_RepeatedEncodingDeclarations_ClientFault pins the fix for
// a request of 2 KB that exhausted the server's memory. encoding/xml asks
// its CharsetReader to transcode the REST of the document at every XML
// declaration it meets, wherever it stands, and each ISO-8859-1 pass
// doubles every non-ASCII byte: k declarations turned one byte into 2^k.
// An XML declaration is only legal at the very start (XML 1.0 §2.8), so a
// second one makes the document malformed.
func TestServeHTTP_RepeatedEncodingDeclarations_ClientFault(t *testing.T) {
	be, _, _ := newMinimalBackend()
	h := newTestHandler(t, be, Config{}, clock.Real{})
	getStatus := soapEnvelopeOpen + `<GetStatus xmlns="` + xmlda.Namespace +
		"\" ClientRequestHandle=\"\xE9\"/>" + soapEnvelopeClose

	for name, body := range map[string]string{
		"24 latin-1": strings.Repeat(latin1Declaration, 24) + getStatus,
		"40 latin-1": strings.Repeat(latin1Declaration, 40) + getStatus,
		// No expansion here, but one full copy of the remainder per
		// declaration: 164 KB used to cost 2.2 GiB of allocations.
		"4000 us-ascii":            strings.Repeat(`<?xml version="1.0" encoding="us-ascii"?>`, 4000) + getStatus,
		"inside the document":      strings.Replace(latin1Declaration+getStatus, "<GetStatus", latin1Declaration+"<GetStatus", 1),
		"after the document":       latin1Declaration + getStatus + latin1Declaration,
		"UTF-8, never transcoded":  xmlDeclUTF8 + xmlDeclUTF8 + soapEnvelopeOpen + `<GetStatus xmlns="` + xmlda.Namespace + `"/>` + soapEnvelopeClose,
		"after leading whitespace": "\n" + xmlDeclUTF8 + soapEnvelopeOpen + `<GetStatus xmlns="` + xmlda.Namespace + `"/>` + soapEnvelopeClose,
	} {
		t.Run(name, func(t *testing.T) {
			var resp *http.Response
			allocated := allocatedDuring(func() { resp = doPostSOAP(h, body) })
			if f := decodeFault(t, resp); f == nil || f.Code.Local != "Client" {
				t.Errorf("got fault %+v, want one with the SOAP Client code", f)
			}
			// Allocation stands for time here: what each declaration cost
			// was a copy of the rest of the document.
			if limit := uint64(8<<20 + 20*len(body)); allocated > limit {
				t.Errorf("a %d-byte request allocated %d bytes, want at most %d", len(body), allocated, limit)
			}
		})
	}
}

const xmlDeclUTF8 = `<?xml version="1.0" encoding="utf-8"?>`

// TestServeHTTP_TranscodedSizeIsBounded pins that the body limit applies
// to what the server works on, not only to what arrived: ISO-8859-1 can
// double in size on its way to UTF-8.
func TestServeHTTP_TranscodedSizeIsBounded(t *testing.T) {
	be, _, _ := newMinimalBackend()
	h := newTestHandler(t, be, Config{MaxRequestBodyBytes: 1000}, clock.Real{})
	// Without a charset: the one postSOAP names contradicts the declaration.
	post := func(body string) *http.Response { return doPost(h, body, "text/xml") }
	body := func(n int) string {
		return latin1Declaration + soapEnvelopeOpen + `<GetStatus xmlns="` + xmlda.Namespace +
			`" ClientRequestHandle="` + strings.Repeat("\xE9", n) + `"/>` + soapEnvelopeClose
	}
	if len(body(500)) > 1000 {
		t.Fatalf("the test body has %d bytes and never reaches the transcoder", len(body(500)))
	}
	if f := decodeFault(t, post(body(500))); f == nil || f.Code.Local != "E_OUTOFMEMORY" {
		t.Errorf("got fault %+v, want E_OUTOFMEMORY, as for a body too large as sent", f)
	}
	raw := readBody(t, post(body(100)))
	if !strings.Contains(raw, `ClientRequestHandle="`+strings.Repeat("é", 100)+`"`) {
		t.Errorf("a latin-1 document within the limit was not served:\n%s", raw)
	}
}
