package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/internal/soap"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestEnvelopeNamespace: an Envelope of a version of SOAP this server does not
// speak is answered with a VersionMismatch fault (SOAP 1.1 §4.1.2; SOAP 1.2
// Part 1 §5.4.7), and nothing of it is processed. One without any namespace is
// taken for SOAP 1.1, as clients that send one are tolerated.
func TestEnvelopeNamespace(t *testing.T) {
	read := `<Read xmlns="` + xmlda.Namespace + `"><ItemList><Items ItemName="A"/></ItemList></Read>`
	envelope := func(prefix, ns, bodyNS string) string {
		decl, body := "", "Body"
		if ns != "" {
			decl = ` xmlns:` + prefix + `="` + ns + `"`
		}
		open, tag := "<Envelope"+decl+">", "Envelope"
		if ns != "" {
			tag, body = prefix+":Envelope", prefix+":Body"
			open = "<" + tag + decl + ">"
		}
		if bodyNS != "" {
			return open + `<b:Body xmlns:b="` + bodyNS + `">` + read + `</b:Body></` + tag + `>`
		}
		return open + "<" + body + ">" + read + "</" + body + "></" + tag + ">"
	}
	const ok = http.StatusOK
	for name, tc := range map[string]struct {
		doc, contentType string
		status           int
		answer           string // the namespace of the reply's envelope
	}{
		"SOAP 1.1":            {envelope("e", soap.NS11, ""), "text/xml", ok, soap.NS11},
		"SOAP 1.2":            {envelope("e", soap.NS12, ""), "application/soap+xml", ok, soap.NS12},
		"no namespace":        {envelope("", "", ""), "text/xml", ok, soap.NS11},
		"foreign":             {envelope("e", "urn:other", ""), "text/xml", 500, soap.NS11},
		"foreign, media 1.2":  {envelope("e", "urn:other", ""), "application/soap+xml", 500, soap.NS12},
		"nearly SOAP 1.1":     {envelope("e", strings.TrimSuffix(soap.NS11, "/"), ""), "text/xml", 500, soap.NS11},
		"foreign by default":  {`<Envelope xmlns="urn:other"><Body>` + read + `</Body></Envelope>`, "text/xml", 500, soap.NS11},
		"foreign Body in 1.1": {envelope("e", soap.NS11, "urn:other"), "text/xml", ok, soap.NS11},
		"foreign Body in 1.2": {envelope("e", soap.NS12, "urn:other"), "application/soap+xml", ok, soap.NS12},
	} {
		t.Run(name, func(t *testing.T) {
			calls := &atomic.Int64{}
			be := calledBackend{calls}
			h := newTestHandler(t, backend.Backend{Status: be, Reader: be}, Config{}, nil)
			resp := doPost(h, tc.doc, tc.contentType)
			raw := readBody(t, resp)
			if resp.StatusCode != tc.status || !strings.Contains(raw, tc.answer) {
				t.Errorf("status %d, want %d and a reply in %s\n%s", resp.StatusCode, tc.status, tc.answer, raw)
			}
			if tc.status == ok {
				return
			}
			if !strings.Contains(raw, "VersionMismatch<") {
				t.Errorf("want a VersionMismatch fault:\n%s", raw)
			}
			if n := calls.Load(); n != 0 {
				t.Errorf("%d backend calls for a refused request", n)
			}
		})
	}
}

func doPost(h http.Handler, body, contentType string) *http.Response {
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	req.Header.Set("Content-Type", contentType)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Result()
}
