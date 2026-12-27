package server

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/soap"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestRequestFaults covers, class by class, what a client is answered whose
// request cannot be served as a whole: which fault, with which HTTP status,
// in the shape of the SOAP version it spoke.
//
// SOAP 1.1 §6.2 has every fault answered with 500. SOAP 1.2 (Part 2, §7.5.2)
// has 400 for one that is the sender's and 500 for the rest, and a 1.2
// client discards a reply in the 1.1 envelope, fault included.
func TestRequestFaults(t *testing.T) {
	const (
		read = `<Read xmlns="` + xmlda.Namespace + `"><ItemList><Items ItemName="A"/></ItemList></Read>`
		// envelope is replaced by the namespace of the version under test.
		open, end = `<s:Envelope xmlns:s="ENVELOPE"><s:Body>`, `</s:Body></s:Envelope>`
	)
	op := func(name, attrs, inner string) string {
		return open + `<` + name + ` xmlns="` + xmlda.Namespace + `" ` + attrs + `>` + inner + `</` + name + `>` + end
	}
	const client, busy = "Client", "E_OUTOFMEMORY"
	cases := map[string]struct {
		body string
		code string
		// noVersion marks a document in which nothing says what SOAP version
		// it is, or not in time; the answer is then SOAP 1.1.
		noVersion bool
		cause     string // of the request error metric; "" is a parse error
	}{
		"empty HTTP body":              {body: "", code: client, noVersion: true},
		"no element":                   {body: "<!-- -->", code: client, noVersion: true},
		"not XML":                      {body: "hello", code: client, noVersion: true},
		"unknown encoding":             {body: `<?xml version="1.0" encoding="x-none"?>` + open + read + end, code: client, noVersion: true},
		"text before the root":         {body: "x" + open + read + end, code: client, noVersion: true},
		"syntax error":                 {body: open + `<Read`, code: client},
		"cut off":                      {body: open + read, code: client},
		"second root":                  {body: open + read + end + `<x/>`, code: client},
		"text after the root":          {body: open + read + end + `x`, code: client},
		"second XML declaration":       {body: open + `<?xml version="1.0"?>` + read + end, code: client},
		"duplicate attribute":          {body: op("Read", `a="1" a="1"`, ""), code: client},
		"duplicate attribute on root":  {body: strings.Replace(open, "<s:Envelope", `<s:Envelope a="1" a="1"`, 1) + read + end, code: client},
		"nested too deeply":            {body: op("Read", "", strings.Repeat("<a>", 100)+strings.Repeat("</a>", 100)), code: client},
		"two Body elements":            {body: open + read + `</s:Body><s:Body>` + read + end, code: client, cause: "Read:parse"},
		"unreadable request attribute": {body: op("Read", `MaxAge="soon"`, `<ItemList><Items ItemName="A"/></ItemList>`), code: client, cause: "Read:parse"},
		"mustUnderstand header": {body: strings.Replace(open, "<s:Body>", `<s:Header><x:h xmlns:x="urn:x" s:mustUnderstand="1"/></s:Header><s:Body>`, 1) + read + end,
			code: "MustUnderstand", cause: "Read:parse"},

		// There is no operation this server could support or not.
		"empty SOAP Body": {body: open + end, code: client},
		"blank SOAP Body": {body: open + " <!-- -->\n" + end, code: client},
		"no SOAP Body":    {body: `<s:Envelope xmlns:s="ENVELOPE"/>`, code: client},

		// A well-formed envelope that asks for nothing this server knows.
		"unknown operation": {body: op("Reed", "", ""), code: "E_NOTSUPPORTED", cause: "unknown:unsupported_operation"},

		"no ItemList (Read)":          {body: op("Read", "", ""), code: "E_FAIL", cause: "Read:empty_item_list"},
		"empty ItemList (Read)":       {body: op("Read", "", "<ItemList/>"), code: "E_FAIL", cause: "Read:empty_item_list"},
		"empty ItemList (Write)":      {body: op("Write", `ReturnValuesOnReply="false"`, "<ItemList/>"), code: "E_FAIL", cause: "Write:empty_item_list"},
		"empty ItemList (Subscribe)":  {body: op("Subscribe", `ReturnValuesOnReply="false"`, "<ItemList/>"), code: "E_FAIL", cause: "Subscribe:empty_item_list"},
		"too many items":              {body: op("Read", "", "<ItemList>"+strings.Repeat(`<Items ItemName="A"/>`, 6)+"</ItemList>"), code: busy, cause: "Read:limit_exceeded"},
		"over-long string":            {body: op("Read", `ItemPath="`+strings.Repeat("x", 101)+`"`, `<ItemList><Items ItemName="A"/></ItemList>`), code: busy, cause: "Read:identifier_too_long"},
		"over-long namespace":         {body: op("Read", `xmlns:v="`+strings.Repeat("x", 101)+`"`, `<ItemList><Items ItemName="A"/></ItemList>`), code: busy, cause: "Read:identifier_too_long"},
		"over-long namespace on root": {body: strings.Replace(open, "<s:Envelope", `<s:Envelope xmlns:v="`+strings.Repeat("x", 101)+`"`, 1) + read + end, code: busy, cause: "Read:identifier_too_long"},
	}
	for name, tc := range cases {
		for _, version := range []soap.Version{soap.Version11, soap.Version12} {
			t.Run(name+"/"+version.NS(), func(t *testing.T) {
				metrics := newCauseMetrics()
				h, err := New(Deps{Backend: amplifyingBackend(), Metrics: metrics}, Config{MaxIdentifierLength: 100, MaxItemsPerRequest: 5})
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = h.Shutdown(context.Background()) }()

				resp := postSOAP(t, h, strings.ReplaceAll(tc.body, "ENVELOPE", version.NS()))
				raw := readBody(t, resp)
				answered := version
				if tc.noVersion {
					answered = soap.Version11
				}
				if got := resp.Header.Get("Content-Type"); got != answered.ContentType() {
					t.Errorf("Content-Type %q, want %q", got, answered.ContentType())
				}
				if !strings.Contains(raw, `Envelope xmlns:SOAP-ENV="`+answered.NS()+`"`) {
					t.Errorf("not a %s envelope: %s", answered.NS(), raw)
				}

				if answered == soap.Version12 {
					parseFault12(t, raw)
				}

				sender := tc.code == client || tc.code == "MustUnderstand" || tc.code == "E_NOTSUPPORTED"
				status := http.StatusInternalServerError
				if sender && answered == soap.Version12 {
					status = http.StatusBadRequest
				}
				if resp.StatusCode != status {
					t.Errorf("status %d, want %d", resp.StatusCode, status)
				}

				// The code as text: a client of the version reads it so.
				code := tc.code
				if code == client && answered == soap.Version12 {
					code = "Sender"
				}
				if !strings.Contains(raw, ":"+code+"<") {
					t.Errorf("the fault code is not %s: %s", code, raw)
				}

				var want []string
				if tc.cause != "" {
					want = []string{tc.cause}
				}
				if got := metrics.causes; strings.Join(got, " ") != strings.Join(want, " ") {
					t.Errorf("counted %v, want %v", got, want)
				}
				// A request counts as one of its operation if that was
				// found out, whatever became of it.
				op, _, _ := strings.Cut(tc.cause, ":")
				if op == "unknown" {
					op = ""
				}
				if got := strings.Join(metrics.requests, " "); got != op {
					t.Errorf("counted as a request for %q, want %q", got, op)
				}
			})
		}
	}
}

// TestRequestFaults_WithoutEnvelope: rejections on the HTTP level carry no
// SOAP envelope and therefore the status that describes them.
func TestRequestFaults_WithoutEnvelope(t *testing.T) {
	h := newTestHandler(t, amplifyingBackend(), Config{MaxRequestBodyBytes: 100}, nil)
	for name, tc := range map[string]struct {
		method, contentType, body string
		status                    int
	}{
		"not POST":    {http.MethodGet, "text/xml", "", http.StatusMethodNotAllowed},
		"no XML type": {http.MethodPost, "application/x-www-form-urlencoded", "a=b", http.StatusUnsupportedMediaType},
	} {
		t.Run(name, func(t *testing.T) {
			r := httptest.NewRequest(tc.method, "/", strings.NewReader(tc.body))
			r.Header.Set("Content-Type", tc.contentType)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.status || strings.Contains(w.Body.String(), "Envelope") {
				t.Errorf("status %d, want %d without a SOAP envelope: %s", w.Code, tc.status, w.Body)
			}
		})
	}
}

// TestRequestFaults_TooLarge: whether a request is too large as sent or
// only once decoded to UTF-8 is a detail of its encoding. The client gets
// one answer, in the SOAP version of the envelope, as far as that can be
// seen, or else the one its media type names.
func TestRequestFaults_TooLarge(t *testing.T) {
	for name, body := range map[string]string{
		"as sent":    strings.Repeat("x", 1001),
		"transcoded": latin1Declaration + `<!--` + strings.Repeat("\xE9", 900) + `-->`,
	} {
		for contentType, version := range map[string]soap.Version{
			"text/xml": soap.Version11, `Application/SOAP+xml; charset="utf-8"`: soap.Version12, "": soap.Version11,
		} {
			metrics := newCauseMetrics()
			h, err := New(Deps{Backend: amplifyingBackend(), Metrics: metrics}, Config{MaxRequestBodyBytes: 1000})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(h.BeginShutdown)
			r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
			r.Header.Set("Content-Type", contentType)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if raw := w.Body.String(); w.Code != http.StatusInternalServerError || w.Header().Get("Content-Type") != version.ContentType() ||
				!strings.Contains(raw, ":E_OUTOFMEMORY<") || !strings.Contains(raw, "larger than the 1000 bytes") {
				t.Errorf("%s, %q: status %d, %s", name, contentType, w.Code, raw)
			}
			if got := strings.Join(metrics.causes, " "); got != "unknown:request_too_large" {
				t.Errorf("%s: counted %s", name, got)
			}
		}
	}
}

// TestBusy_AnswersInTheClientsVersion: with no slot free the body is not
// read, but the media type tells the version of a client that goes by the
// standard.
func TestBusy_AnswersInTheClientsVersion(t *testing.T) {
	h := newTestHandler(t, amplifyingBackend(), Config{MaxConcurrentRequests: 2}, nil)
	for range 2 {
		release, ok := h.acquireRequestSlot()
		if !ok {
			t.Fatal("no slot")
		}
		defer release()
	}
	for contentType, want := range map[string]string{
		"text/xml; charset=utf-8":             soap.NS11,
		"application/soap+xml; charset=utf-8": soap.NS12,
		"":                                    soap.NS11,
	} {
		r := httptest.NewRequest(http.MethodPost, "/", failingBody{t})
		r.Header.Set("Content-Type", contentType)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if body := w.Body.String(); !strings.Contains(body, want) || !strings.Contains(body, "E_OUTOFMEMORY") {
			t.Errorf("%q: %s", contentType, body)
		}
		if ct := w.Header().Get("Content-Type"); (want == soap.NS12) != strings.HasPrefix(ct, "application/soap+xml") {
			t.Errorf("%q: answered as %q", contentType, ct)
		}
	}
}

// failingBody must not be read.
type failingBody struct{ t *testing.T }

func (b failingBody) Read([]byte) (int, error) {
	b.t.Error("the body was read")
	return 0, io.EOF
}

func TestApparentVersion(t *testing.T) {
	for _, tc := range []struct {
		contentType, body string
		want              soap.Version
	}{
		{"text/xml", `<e:Envelope xmlns:e="` + soap.NS12 + `">`, soap.Version12},
		{"application/soap+xml", `<e:Envelope xmlns:e="` + soap.NS11 + `">`, soap.Version11},
		{"application/soap+xml", `<e:Envelope xmlns:e="` + soap.NS11 + `" xmlns:x="` + soap.NS12 + `">`, soap.Version11},
		{"application/soap+xml", "", soap.Version12},
		{"text/xml", "", soap.Version11},
	} {
		r := httptest.NewRequest(http.MethodPost, "/", nil)
		r.Header.Set("Content-Type", tc.contentType)
		if got := apparentVersion(r, []byte(tc.body)); got != tc.want {
			t.Errorf("%s, %s: %v, want %v", tc.contentType, tc.body, got, tc.want)
		}
	}
}

// TestMaxIdentifierLength_ProtocolNamespacesAreExempt: a limit below the
// length of the protocol's own namespace names is about item names, and
// must not refuse every request there is.
func TestMaxIdentifierLength_ProtocolNamespacesAreExempt(t *testing.T) {
	h := newTestHandler(t, amplifyingBackend(), Config{MaxIdentifierLength: 10}, nil)
	for _, ns := range []string{soap.NS11, soap.NS12} {
		body := strings.Replace(opElement("Read", `ReqType="xsd:int" xmlns:enc="http://schemas.xmlsoap.org/soap/encoding/"`,
			`<ItemList><Items ItemName="A"/></ItemList>`), soap.NS11, ns, 1)
		if f := decodeFault(t, postSOAP(t, h, body)); f != nil {
			t.Errorf("%s: %v", ns, f)
		}
	}
}

// TestMustUnderstand_IsLogged: the header names a requirement of the client
// that only the operator can do something about.
func TestMustUnderstand_IsLogged(t *testing.T) {
	log := &recordingLogger{}
	h, err := New(Deps{Backend: amplifyingBackend(), Logger: log}, Config{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.BeginShutdown)
	postSOAP(t, h, strings.Replace(getStatusRequestBody("c"), "<SOAP-ENV:Body>",
		`<SOAP-ENV:Header><x:Security xmlns:x="urn:x" SOAP-ENV:mustUnderstand="1"/></SOAP-ENV:Header><SOAP-ENV:Body>`, 1))
	if lines := strings.Join(log.Lines(), "\n"); !strings.Contains(lines, "{urn:x}Security") {
		t.Errorf("the log does not name the header: %q", lines)
	}
}
