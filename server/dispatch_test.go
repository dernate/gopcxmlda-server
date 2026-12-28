package server

import (
	"encoding/xml"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock"
	"github.com/dernate/gopcxmlda-server/internal/soap"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

func newMinimalBackend() (backend.Backend, *testStatus, *testReader) {
	status := newTestStatus()
	reader := newTestReader()
	return backend.Backend{Status: status, Reader: reader}, status, reader
}

func TestServeHTTP_MethodNotAllowed(t *testing.T) {
	be, _, _ := newMinimalBackend()
	h := newTestHandler(t, be, Config{}, clock.Real{})

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("got status %d, want %d", rec.Code, http.StatusMethodNotAllowed)
	}
}

func TestServeHTTP_MalformedXML(t *testing.T) {
	be, _, _ := newMinimalBackend()
	h := newTestHandler(t, be, Config{}, clock.Real{})

	resp := postSOAP(t, h, `<this is not well-formed`)
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("got status %d, want %d", resp.StatusCode, http.StatusInternalServerError)
	}
	f := decodeFault(t, resp)
	if f == nil || f.Code != (soap.QName{Space: soap.NS11, Local: "Client"}) || !strings.HasPrefix(f.Text, "malformed request: ") {
		t.Fatalf("got %+v, want a Client fault saying that the request is malformed", f)
	}
}

// TestCheckSOAPAction: dispatch goes by the body, whatever the header says;
// one that names another operation is a client's bug worth a debug line.
func TestCheckSOAPAction(t *testing.T) {
	const right = xmlda.Namespace + "Read"
	for name, tc := range map[string]struct {
		set    bool
		header string
		logged bool
	}{
		"absent":            {},
		"empty":             {set: true},
		"empty, quoted":     {set: true, header: `""`},
		"right":             {set: true, header: `"` + right + `"`},
		"right, unquoted":   {set: true, header: right},
		"right, spaces":     {set: true, header: ` "` + right + `" `},
		"another operation": {set: true, header: `"` + xmlda.Namespace + `Write"`, logged: true},
		"nonsense":          {set: true, header: "read", logged: true},
	} {
		t.Run(name, func(t *testing.T) {
			be, _, r := newMinimalBackend()
			r.Set(backend.ItemRef{ItemName: "A"}, xmlda.NewInt32(1))
			h, log := newLoggedHandler(t, be)
			req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(readRequestBody([]string{"A"})))
			if tc.set {
				req.Header["Soapaction"] = []string{tc.header}
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if got := decodeResponse[wire.ReadResponse](t, rec.Result()); got.RItemList.Items[0].Value == nil {
				t.Error("the Read was not carried out")
			}
			lines := log.Lines()
			if !tc.logged {
				if len(lines) != 0 {
					t.Errorf("logged %q", lines)
				}
				return
			}
			if len(lines) != 1 || !strings.HasPrefix(lines[0], "DEBUG SOAPAction") ||
				!strings.Contains(lines[0], "operation Read") || !strings.HasSuffix(lines[0], "expected "+right) {
				t.Errorf("logged %q, want one debug line with the operation and the header expected", lines)
			}
		})
	}
}

func TestServeHTTP_UnknownOperation(t *testing.T) {
	be, _, _ := newMinimalBackend()
	h := newTestHandler(t, be, Config{}, clock.Real{})

	body := `<SOAP-ENV:Envelope xmlns:SOAP-ENV="http://schemas.xmlsoap.org/soap/envelope/"><SOAP-ENV:Body>` +
		`<SomeUnknownOperation xmlns="` + xmlda.Namespace + `"/></SOAP-ENV:Body></SOAP-ENV:Envelope>`
	resp := postSOAP(t, h, body)
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("got status %d, want %d", resp.StatusCode, http.StatusInternalServerError)
	}
	f := decodeFault(t, resp)
	if f == nil || f.Code.Local != "E_NOTSUPPORTED" {
		t.Fatalf("got %+v, want E_NOTSUPPORTED", f)
	}
}

// alwaysFailsMarshal is a minimal type whose MarshalXML always fails, for
// exercising writeResponse's encode-failure fallback.
type alwaysFailsMarshal struct{}

func (alwaysFailsMarshal) MarshalXML(e *xml.Encoder, start xml.StartElement) error {
	return errors.New("boom")
}

// TestWriteResponse_EncodeFailure_FallsBackToFault reproduces a response
// payload that fails to marshal (e.g. a Value with no declared type, from
// a non-conforming backend result). Before this was fixed, the encode
// error was silently discarded after http.ResponseWriter.WriteHeader(200)
// had already been called, reaching the client as a truncated, invalid
// XML body with a misleading 200 status. It must instead fall back to a
// clean fault, since nothing has been written to the ResponseWriter yet
// at the point the encode is attempted.
func TestWriteResponse_EncodeFailure_FallsBackToFault(t *testing.T) {
	rec := httptest.NewRecorder()
	logged := &recordingLogger{}
	if writeResponse(&Handler{log: logged}, rec, "Read", soap.Version11, alwaysFailsMarshal{}) {
		t.Fatal("writeResponse reported success for a payload that cannot be marshaled")
	}
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("got status %d, want 500", rec.Code)
	}
	// The failure must be traceable. Reported as a bare E_FAIL with no log
	// line, an operator has no way to learn which response failed or why —
	// and the cause is almost always a backend value this library cannot
	// represent, which nothing else surfaces.
	var sawError bool
	for _, line := range logged.Lines() {
		if strings.HasPrefix(line, "ERROR ") && strings.Contains(line, "encoding the response failed") && strings.Contains(line, "operation Read") {
			sawError = true
		}
	}
	if !sawError {
		t.Errorf("an encode failure produced no Error-level log line that names the operation; got %v", logged.Lines())
	}
	var env soap.Envelope[struct{}]
	if err := xml.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("expected a well-formed SOAP fault body, got unmarshal error %v\nbody: %s", err, rec.Body.String())
	}
	if env.Body.Fault == nil {
		t.Fatalf("expected a Fault in the body, got %+v", env.Body)
	}
}

// TestServeHTTP_RecognizedOperationBadFieldDecode_ClientFault exercises
// bucket 3 of wire.IdentifyOperation's failure model: the operation is
// recognized, but a field inside it fails to decode (an invalid dateTime
// literal, mirroring testdata/faults/fault_soap12_invalid_datetime.response.xml).
// Before this was fixed, requestDecodeFault built a Fault with no Code at
// all, marshaling to an empty, non-conformant <faultcode> — this checks
// the emitted fault actually carries the standard SOAP "Client" code, not
// bucket 1's (well-formed-but-unrecognized) TestServeHTTP_MalformedXML,
// which never exercised this path at all.
func TestServeHTTP_RecognizedOperationBadFieldDecode_ClientFault(t *testing.T) {
	be, _, _ := newMinimalBackend()
	h := newTestHandler(t, be, Config{}, clock.Real{})

	body := soapEnvelopeOpen + `<Read xmlns="` + xmlda.Namespace + `"><Options ClientRequestHandle="CRH1" RequestDeadline="not-a-date"/>` +
		`<ItemList><Items ItemName="Item1"/></ItemList></Read>` + soapEnvelopeClose
	resp := postSOAP(t, h, body)
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("got status %d, want 500", resp.StatusCode)
	}
	f := decodeFault(t, resp)
	if f == nil {
		t.Fatalf("expected a SOAP fault body")
	}
	if f.Code.IsZero() {
		t.Fatalf("got zero Code (empty <faultcode> on the wire), want a non-zero standard SOAP code")
	}
	if f.Code.Local != "Client" || f.Code.Space != soap.NS11 {
		t.Fatalf("got Code %+v, want {Space: %q, Local: %q}", f.Code, soap.NS11, "Client")
	}
}

// TestServeHTTP_RecognizedOperationBadFieldDecode_OtherOperations mirrors
// TestServeHTTP_RecognizedOperationBadFieldDecode_ClientFault for every
// other operation whose request struct has a field that can actually fail
// to decode (a *time.Time attribute, or a bool/uint parsed by hand) —
// before this test, only Read's version of this branch was ever
// exercised, even though every one of the 8 operation handlers has its
// own copy of the identical "if err := wire.Decode(...); err != nil"
// pattern in server/*.go, any one of which could silently diverge (a
// different status code, a missing fault) without being caught. GetStatus
// and SubscriptionCancel are not included: their request structs hold
// only plain string attributes, so encoding/xml's default decoding of
// them can never fail — there is no bad-field-decode branch to reach.
func TestServeHTTP_RecognizedOperationBadFieldDecode_OtherOperations(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{
			"Write: invalid Options.RequestDeadline",
			soapEnvelopeOpen + `<Write xmlns="` + xmlda.Namespace + `"><Options ClientRequestHandle="CRH1" RequestDeadline="not-a-date"/>` +
				`<ItemList><Items ItemName="Item1"><Value xmlns:xsd="` + xmlda.XSDNamespace + `" xmlns:xsi="` + wire.XSINamespace + `" xsi:type="xsd:int">1</Value></Items></ItemList></Write>` + soapEnvelopeClose,
		},
		{
			"Subscribe: invalid Options.RequestDeadline",
			soapEnvelopeOpen + `<Subscribe xmlns="` + xmlda.Namespace + `"><Options ClientRequestHandle="CRH1" RequestDeadline="not-a-date"/>` +
				`<ItemList><Items ItemName="Item1" ClientItemHandle="CIH1"/></ItemList></Subscribe>` + soapEnvelopeClose,
		},
		{
			"SubscriptionPolledRefresh: invalid HoldTime",
			soapEnvelopeOpen + `<SubscriptionPolledRefresh xmlns="` + xmlda.Namespace + `" HoldTime="not-a-date" WaitTime="0" ReturnAllItems="false">` +
				`<ServerSubHandles>h1</ServerSubHandles></SubscriptionPolledRefresh>` + soapEnvelopeClose,
		},
		{
			"Browse: invalid MaxElementsReturned",
			soapEnvelopeOpen + `<Browse xmlns="` + xmlda.Namespace + `" MaxElementsReturned="not-a-number"/>` + soapEnvelopeClose,
		},
		{
			"GetProperties: invalid ReturnAllProperties",
			soapEnvelopeOpen + `<GetProperties xmlns="` + xmlda.Namespace + `" ReturnAllProperties="not-a-bool">` +
				`<ItemIDs ItemName="Item1"/></GetProperties>` + soapEnvelopeClose,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			be, _, _ := newMinimalBackend()
			h := newTestHandler(t, be, Config{}, clock.Real{})

			resp := postSOAP(t, h, tc.body)
			if resp.StatusCode != http.StatusInternalServerError {
				t.Fatalf("got status %d, want 500", resp.StatusCode)
			}
			f := decodeFault(t, resp)
			if f == nil {
				t.Fatalf("expected a SOAP fault body")
			}
			if f.Code.IsZero() {
				t.Fatalf("got zero Code (empty <faultcode> on the wire), want a non-zero standard SOAP code")
			}
			if f.Code.Local != "Client" || f.Code.Space != soap.NS11 {
				t.Fatalf("got Code %+v, want {Space: %q, Local: %q}", f.Code, soap.NS11, "Client")
			}
		})
	}
}

func TestServeHTTP_BodyTooLarge(t *testing.T) {
	be, _, _ := newMinimalBackend()
	h := newTestHandler(t, be, Config{MaxRequestBodyBytes: 10}, clock.Real{})

	resp := postSOAP(t, h, strings.Repeat("x", 1000))
	if f := decodeFault(t, resp); resp.StatusCode != http.StatusInternalServerError || f == nil || f.Code.Local != "E_OUTOFMEMORY" {
		t.Fatalf("got status %d and fault %v, want 500 with E_OUTOFMEMORY", resp.StatusCode, f)
	}
}

// TestServeHTTP_BackendPanic_RecoveredAsFault guards against a regression
// where a panic from a backend call (e.g. Reader.Read) propagated
// uncaught through ServeHTTP to net/http's own per-connection recover,
// aborting the connection with no SOAP Fault and no telemetry record
// instead of a clean 500 fault.
func TestServeHTTP_BackendPanic_RecoveredAsFault(t *testing.T) {
	be := backend.Backend{Status: newTestStatus(), Reader: panicReader{}}
	h := newTestHandler(t, be, Config{}, clock.Real{})

	resp := postSOAP(t, h, readRequestBody([]string{"Item1"}))
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("got status %d, want 500", resp.StatusCode)
	}
	f := decodeFault(t, resp)
	if f == nil {
		t.Fatalf("expected a SOAP fault body, not a broken/empty response")
	}
	if f.Code.Local != "E_FAIL" {
		t.Fatalf("got %+v, want E_FAIL", f)
	}
}

func TestServeHTTP_ServerStateFailed_FaultsAllButGetStatus(t *testing.T) {
	be, status, reader := newMinimalBackend()
	reader.Set(backend.ItemRef{ItemName: "Item1"}, xmlda.NewInt32(1))
	status.SetState(xmlda.ServerStateFailed)
	h := newTestHandler(t, be, Config{}, clock.Real{})

	// GetStatus must still succeed even when ServerState=failed.
	resp := postSOAP(t, h, getStatusRequestBody("CRH1"))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GetStatus: got status %d, want 200", resp.StatusCode)
	}

	// Read must fault.
	resp2 := postSOAP(t, h, readRequestBody([]string{"Item1"}))
	if resp2.StatusCode != http.StatusInternalServerError {
		t.Fatalf("Read under failed state: got status %d, want 500", resp2.StatusCode)
	}
	f := decodeFault(t, resp2)
	if f == nil || f.Code.Local != "E_SERVERSTATE" {
		t.Fatalf("got %+v, want E_SERVERSTATE", f)
	}
}

func TestServeHTTP_ServerStateSuspended_AllowsBrowse(t *testing.T) {
	be, status, _ := newMinimalBackend()
	status.SetState(xmlda.ServerStateSuspended)
	h := newTestHandler(t, be, Config{}, clock.Real{})

	// Browse is not one of Read/Write/Subscribe, so it must not fault
	// under Suspended (REQ-SERVER-002) — even though this backend has no
	// Browser configured, the ServerState check must run (and pass)
	// before that "not supported" condition is ever reached.
	resp := postSOAP(t, h, browseRequestBody())
	if resp.StatusCode == http.StatusInternalServerError {
		f := decodeFault(t, resp)
		if f != nil && f.Code.Local == "E_SERVERSTATE" {
			t.Fatalf("Browse must not be rejected by ServerState=suspended")
		}
	}
}

// --- in-flight requests are bounded ---

// TestServeHTTP_MaxConcurrentRequests_ExcessIsFault pins the admission control. Every other limit
// is per request or per subscription; none bounded concurrency, and a
// SubscriptionPolledRefresh legitimately holds its handler goroutine, its
// connection and its response buffer for up to MaxPolledRefreshWait.
func TestServeHTTP_MaxConcurrentRequests_ExcessIsFault(t *testing.T) {
	st := newTestStatus()
	r := newTestReader()
	r.Set(backend.ItemRef{ItemName: "A"}, xmlda.NewInt32(1))

	release := make(chan struct{})
	blocking := &blockingStatus{testStatus: st, gate: release}

	h := newTestHandler(t, backend.Backend{Status: blocking, Reader: r},
		Config{MaxConcurrentRequests: 1, MaxConcurrentPolledRefresh: -1, StatusCacheTTL: -1}, clock.Real{})

	// Occupy the single slot with a request parked inside the backend.
	inFlight := make(chan *http.Response, 1)
	go func() { inFlight <- doPostSOAP(h, readRequestBody([]string{"A"})) }()

	if !blocking.WaitEntered(2 * time.Second) {
		t.Fatal("the first request never reached the backend")
	}

	// The second must be refused rather than queued.
	resp := doPostSOAP(h, readRequestBody([]string{"A"}))
	if resp.StatusCode != http.StatusInternalServerError {
		t.Errorf("got status %d, want 500 with a fault", resp.StatusCode)
	}
	// Not E_BUSY, which is "currently processing another polled refresh for
	// one or more of the subscriptions" (§3.1.9, p.37), and a client that
	// polls nothing cannot make sense of that.
	wantOverload := func(resp *http.Response, version soap.Version, text string) {
		t.Helper()
		if got := resp.Header.Get("Content-Type"); got != version.ContentType() {
			t.Errorf("Content-Type %q, want %q", got, version.ContentType())
		}
		raw := readBody(t, resp)
		if !strings.Contains(raw, "E_OUTOFMEMORY<") || !strings.Contains(raw, text) || !strings.Contains(raw, version.NS()) {
			t.Errorf("want E_OUTOFMEMORY saying %q in %s, got %s", text, version.NS(), raw)
		}
	}
	const text = "already processing the 1 requests it is configured to process at a time"
	wantOverload(resp, soap.Version11, text)
	// The body has not been read by then, but SOAP 1.2 has a media type of
	// its own, and discards an envelope of 1.1.
	for _, contentType := range []string{"application/soap+xml", `Application/SOAP+XML; charset=utf-8; action="x"`} {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(""))
		req.Header.Set("Content-Type", contentType)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		wantOverload(rec.Result(), soap.Version12, text)
	}

	close(release)
	select {
	case first := <-inFlight:
		if first.StatusCode != http.StatusOK {
			t.Errorf("the admitted request failed with status %d", first.StatusCode)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the admitted request never completed")
	}

	// The slot is returned, so the next request is admitted again.
	if got := doPostSOAP(h, readRequestBody([]string{"A"})).StatusCode; got != http.StatusOK {
		t.Errorf("got status %d after the slot was released, want 200", got)
	}
}

// TestServeHTTP_MaxConcurrentPolledRefresh: a long poll beyond the limit of
// its own is refused, while the slots kept for the others still serve them.
func TestServeHTTP_MaxConcurrentPolledRefresh(t *testing.T) {
	r := newTestReader()
	r.Set(backend.ItemRef{ItemName: "A"}, xmlda.NewInt32(1))
	metrics := newCauseMetrics()
	h, err := New(Deps{Backend: backend.Backend{Status: newTestStatus(), Reader: r}, Metrics: metrics},
		Config{MaxConcurrentRequests: 2, MaxConcurrentPolledRefresh: 1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.BeginShutdown)
	poll := func() string {
		handle := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, subscribeRequestBody("A", "h", true))).ServerSubHandle
		return polledRefreshRequestBody(handle, time.Now().Add(time.Minute).UTC().Format(time.RFC3339), 0, false)
	}
	first, second := poll(), poll()
	done := make(chan int, 1)
	go func() { done <- doPostSOAP(h, first).StatusCode }()
	waitFor(t, "the first poll waits", eventually, func() bool { return h.Stats().InFlightPolledRefresh == 1 })

	// Another subscription, so this is not what E_BUSY is for.
	wantOverload(t, postSOAP(t, h, second))
	if metrics.count("SubscriptionPolledRefresh:busy") != 1 {
		t.Errorf("counted %v", metrics.causes)
	}
	if resp := postSOAP(t, h, readRequestBody([]string{"A"})); resp.StatusCode != http.StatusOK {
		t.Errorf("a Read got status %d beside a long poll", resp.StatusCode)
	}
	h.BeginShutdown()
	if code := <-done; code != http.StatusOK {
		t.Errorf("the first poll ended with status %d", code)
	}
}

// TestServeHTTP_MaxConcurrentPolledRefresh_ExcessIsFault: the same for the
// limit on long polls, which E_BUSY would misinform about most of all: the
// client's own subscription is not being polled by anyone.
func TestServeHTTP_MaxConcurrentPolledRefresh_ExcessIsFault(t *testing.T) {
	be, _, r := newRWBackend(t)
	r.Set(backend.ItemRef{ItemName: "A"}, xmlda.NewInt32(1))
	h := newTestHandler(t, be, Config{MaxConcurrentPolledRefresh: 1}, clock.Real{})
	var handles [2]string
	for i := range handles {
		handles[i] = decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, subscribeRequestBody("A", "C", false))).ServerSubHandle
	}
	h.pollSem <- struct{}{} // another long poll
	resp := postSOAP(t, h, polledRefreshRequestBody(handles[1], "", 0, true))
	if f := decodeFault(t, resp); f == nil || f.Code.Local != "E_OUTOFMEMORY" ||
		!strings.Contains(f.Text, "already processing the 1 SubscriptionPolledRefresh requests") {
		t.Errorf("got %+v, want E_OUTOFMEMORY naming the limit", f)
	}
	<-h.pollSem
	if resp := postSOAP(t, h, polledRefreshRequestBody(handles[1], "", 0, true)); resp.StatusCode != http.StatusOK {
		t.Errorf("status %d once the other poll has ended, want 200", resp.StatusCode)
	}
}

// TestServeHTTP_OverloadDoesNotCallErrorText: a refused request holds no
// slot, so nothing would bound how many calls of the hook run at once.
func TestServeHTTP_OverloadDoesNotCallErrorText(t *testing.T) {
	be, _, r := newRWBackend(t)
	r.Set(backend.ItemRef{ItemName: "A"}, xmlda.NewInt32(1))
	calls := 0
	h := newTestHandler(t, be, Config{MaxConcurrentRequests: 2, MaxConcurrentPolledRefresh: 1,
		ErrorText: func(xmlda.ErrorCode, string) string { calls++; return "Fehler" }}, clock.Real{})
	refused := func(what string, sem chan struct{}, body string) {
		t.Helper()
		for range cap(sem) {
			sem <- struct{}{}
		}
		f := decodeFault(t, postSOAP(t, h, body))
		for range cap(sem) {
			<-sem
		}
		if f == nil || f.Code.Local != "E_OUTOFMEMORY" || !strings.HasPrefix(f.Text, "the server is already processing") || calls != 0 {
			t.Errorf("%s: got %+v after %d calls of the hook, want the built-in text and none", what, f, calls)
		}
	}
	refused("any request", h.reqSem, readRequestBody([]string{"A"}))
	refused("long poll", h.pollSem, polledRefreshRequestBody("x", "", 0, true))
}

// --- the server-state fault matrix is a policy, not a constant ---

// TestServeHTTP_RequiresFaultHook pins the policy hook. DefaultRequiresFault encodes a
// defensible but not obligatory reading of §2.6 — it lets
// SubscriptionPolledRefresh through under "suspended" and treats
// "commFault" as fully operational — and an operator who wants writes
// blocked while the data source is unreachable had no way to say so
// without forking the library.
func TestServeHTTP_RequiresFaultHook(t *testing.T) {
	be, st, r := newRWBackend(t)
	r.Set(backend.ItemRef{ItemName: "A"}, xmlda.NewInt32(1))

	var mu sync.Mutex
	var seen []string
	cfg := Config{
		StatusCacheTTL: -1,
		RequiresFault: func(op string, state xmlda.ServerState) (bool, xmlda.ErrorCode) {
			mu.Lock()
			seen = append(seen, op+"/"+string(state))
			mu.Unlock()
			// The policy the default declines to impose: no writes while
			// the data source is unreachable.
			if state == xmlda.ServerStateCommFault && op == "Write" {
				return true, xmlda.ErrServerState
			}
			return false, xmlda.ErrorCode{}
		},
	}
	h := newTestHandler(t, be, cfg, clock.Real{})

	st.SetState(xmlda.ServerStateCommFault)

	// Read still passes, per the custom policy.
	if got := postSOAP(t, h, readRequestBody([]string{"A"})).StatusCode; got != http.StatusOK {
		t.Errorf("Read got status %d, want 200 under the custom policy", got)
	}
	// Write is refused, which the default would have allowed.
	resp := postSOAP(t, h, writeRequestBody("A", "int", "5", false))
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("Write got status %d, want 500", resp.StatusCode)
	}
	if f := decodeFault(t, resp); f == nil || f.Code.Local != "E_SERVERSTATE" {
		t.Fatalf("got %+v, want E_SERVERSTATE", f)
	}

	mu.Lock()
	got := append([]string(nil), seen...)
	mu.Unlock()
	if len(got) < 2 {
		t.Errorf("the hook was consulted %d times, want once per request: %v", len(got), got)
	}

	// And the default is still the library's own reading when no hook is
	// supplied: commFault does NOT block a Write.
	plain := newTestHandler(t, be, Config{StatusCacheTTL: -1}, clock.Real{})
	if got := postSOAP(t, plain, writeRequestBody("A", "int", "5", false)).StatusCode; got != http.StatusOK {
		t.Errorf("without a hook, Write under commFault got status %d, want 200 (the documented default)", got)
	}
}
