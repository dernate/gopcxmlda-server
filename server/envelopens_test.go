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
		"SOAP 1.1":           {envelope("e", soap.NS11, ""), "text/xml", ok, soap.NS11},
		"SOAP 1.2":           {envelope("e", soap.NS12, ""), "application/soap+xml", ok, soap.NS12},
		"no namespace":       {envelope("", "", ""), "text/xml", ok, soap.NS11},
		"foreign":            {envelope("e", "urn:other", ""), "text/xml", 500, soap.NS11},
		"foreign, media 1.2": {envelope("e", "urn:other", ""), "application/soap+xml", 500, soap.NS12},
		"nearly SOAP 1.1":    {envelope("e", strings.TrimSuffix(soap.NS11, "/"), ""), "text/xml", 500, soap.NS11},
		"foreign by default": {`<Envelope xmlns="urn:other"><Body>` + read + `</Body></Envelope>`, "text/xml", 500, soap.NS11},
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

// TestEnvelopeChildren: Header and Body are the elements of these names in the
// namespace of the Envelope (SOAP 1.1 §4; SOAP 1.2 Part 1 §5.1-5.3), both
// without one in the tolerated case. An Envelope without such a Body is no
// request. Nothing else may stand in it, but for what SOAP 1.1 allows after the
// Body (§4), and none of that is read.
func TestEnvelopeChildren(t *testing.T) {
	read := `<Read xmlns="` + xmlda.Namespace + `"><ItemList><Items ItemName="A"/></ItemList></Read>`
	const (
		noBody  = "the Envelope has no Body in its namespace"
		stray   = "neither its Header nor its Body"
		refused = "MustUnderstand<"
	)
	type version struct{ name, ns, prefix, contentType string }
	versions := []version{
		{"1.1", soap.NS11, "e:", "text/xml"},
		{"1.2", soap.NS12, "e:", "application/soap+xml"},
		{"none", "", "", "text/xml"},
	}
	for _, v := range versions {
		own := func(name, attrs, content string) string {
			return "<" + v.prefix + name + attrs + ">" + content + "</" + v.prefix + name + ">"
		}
		foreign := func(name, attrs, content string) string {
			return "<f:" + name + ` xmlns:f="urn:other"` + attrs + ">" + content + "</f:" + name + ">"
		}
		flagged := `<h:Block xmlns:h="urn:h" ` + v.prefix + `mustUnderstand="1"/>`
		headers := map[string]string{
			"no Header":               "",
			"own Header":              own("Header", "", `<h:Block xmlns:h="urn:h"/>`),
			"own Header, flagged":     own("Header", "", flagged),
			"foreign Header, flagged": foreign("Header", ` mustUnderstand="1"`, flagged),
		}
		bodies := map[string]string{
			"own Body":     own("Body", "", read),
			"foreign Body": foreign("Body", "", read),
			"no Body":      "",
		}
		type row struct{ content, fault string }
		rows := map[string]row{}
		for h, header := range headers {
			// Without a namespace there is none to qualify the attribute with.
			if v.ns == "" && h == "own Header, flagged" {
				continue
			}
			for b, body := range bodies {
				r := row{content: header + body}
				switch {
				case b != "own Body":
					r.fault = noBody
				case h == "foreign Header, flagged":
					r.fault = stray
				case h == "own Header, flagged":
					r.fault = refused
				}
				rows[h+", "+b] = r
			}
		}
		after := func(extra string) row {
			r := row{content: bodies["own Body"] + extra}
			if v.ns == soap.NS12 {
				r.fault = stray
			}
			return r
		}
		rows["an element after the Body"] = after(foreign("Trailer", "", ""))
		rows["a foreign Body after the Body"] = after(foreign("Body", "", read))
		rows["a foreign Header after the Body"] = after(foreign("Header", "", flagged))
		rows["a foreign Body before the Body"] = row{foreign("Body", "", read) + bodies["own Body"], stray}
		rows["an element before the Body"] = row{foreign("Trailer", "", "") + bodies["own Body"], stray}

		decl := ""
		if v.ns != "" {
			decl = ` xmlns:e="` + v.ns + `"`
		}
		answer := v.ns
		if answer == "" {
			answer = soap.NS11
		}
		for name, tc := range rows {
			t.Run(v.name+"/"+name, func(t *testing.T) {
				calls := &atomic.Int64{}
				be := calledBackend{calls}
				h := newTestHandler(t, backend.Backend{Status: be, Reader: be}, Config{}, nil)
				resp := doPost(h, own("Envelope", decl, tc.content), v.contentType)
				raw := readBody(t, resp)
				status := http.StatusOK
				if tc.fault != "" {
					status = http.StatusInternalServerError
				}
				if resp.StatusCode != status || !strings.Contains(raw, answer) || !strings.Contains(raw, tc.fault) {
					t.Errorf("status %d, want %d, a reply in %s and %q\n%s", resp.StatusCode, status, answer, tc.fault, raw)
				}
				if (tc.fault == noBody || tc.fault == stray) && calls.Load() != 0 {
					t.Errorf("%d backend calls for a refused request", calls.Load())
				}
			})
		}
	}
}

func doPost(h http.Handler, body, contentType string) *http.Response {
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	req.Header.Set("Content-Type", contentType)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Result()
}
