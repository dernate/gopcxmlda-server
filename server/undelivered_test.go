package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// lossyWriter is the connection to a client that goes away. A small reply
// only fails when it is flushed, a large one already while it is written.
type lossyWriter struct {
	*httptest.ResponseRecorder
	writeErr, flushErr error
	flushes            int // that succeed in spite of flushErr
	onWrite            func()
}

func (w *lossyWriter) Write(p []byte) (int, error) {
	if w.onWrite != nil {
		w.onWrite()
	}
	if w.writeErr != nil {
		return 0, w.writeErr
	}
	return w.ResponseRecorder.Write(p)
}

func (w *lossyWriter) FlushError() error {
	if w.flushes > 0 {
		w.flushes--
		return nil
	}
	return w.flushErr
}

// losses are the ways a reply can get lost. errorText is called while the
// reply is built, with the function that cancels the request's context, which
// is what net/http does when the client closes the connection. The system of
// that client then answers the first data with a reset.
var losses = map[string]struct {
	w         lossyWriter
	errorText func(cancel func())
	panics    bool
}{
	"while writing":             {w: lossyWriter{writeErr: errors.New("connection reset")}},
	"while flushing":            {w: lossyWriter{flushErr: errors.New("connection reset")}},
	"client gone before":        {w: lossyWriter{flushes: 1, flushErr: errors.New("connection reset")}, errorText: func(cancel func()) { cancel() }},
	"panic building the answer": {panics: true},
}

// postLossy posts body, and lets the reply get lost in the given way. body
// must provoke a result code, so that ErrorText is called.
func postLossy(h *Handler, body, loss string, onWrite func()) {
	l := losses[loss]
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.cfg.ErrorText = func(c xmlda.ErrorCode, _ string) string {
		if l.errorText != nil {
			l.errorText(cancel)
		}
		return c.Local
	}
	defer func() { h.cfg.ErrorText = nil }()
	if l.panics {
		defer func(f func(*xmlda.Value) error) { checkEncodable = f }(checkEncodable)
		checkEncodable = func(*xmlda.Value) error { panic("building the answer") }
	}
	l.w.ResponseRecorder, l.w.onWrite = httptest.NewRecorder(), onWrite
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)).WithContext(ctx)
	req.Header.Set("Content-Type", "text/xml")
	h.ServeHTTP(&l.w, req)
}

// TestSubscribe_UndeliveredReplyLeavesNoSubscription: the client can neither
// poll nor cancel a subscription whose handle it never got, and will create
// another one when it tries again. Only a reply that could not be encoded
// used to be rolled back, not one that could not be sent.
func TestSubscribe_UndeliveredReplyLeavesNoSubscription(t *testing.T) {
	r := newTestReader()
	r.Set(backend.ItemRef{ItemName: "A"}, xmlda.NewInt32(1))
	body := opElement("Subscribe", `ReturnValuesOnReply="true"`, `<ItemList><Items ItemName="A"/><Items ItemName="unknown"/></ItemList>`)
	for loss := range losses {
		t.Run(loss, func(t *testing.T) {
			log, metrics := &recordingLogger{}, newCauseMetrics()
			h, err := New(Deps{Backend: backend.Backend{Status: newTestStatus(), Reader: r}, Logger: log, Metrics: metrics}, Config{ReapInterval: time.Hour})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = h.Shutdown(context.Background()) })
			postLossy(h, body, loss, nil)
			if n := h.subs.Count(); n != 0 {
				t.Errorf("%d subscriptions exist that no client knows of", n)
			}
			checkUndeliveredReport(t, log, metrics, "subscribe_not_delivered", "INFO a new subscription was cancelled")
		})
	}
	h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r}, Config{ReapInterval: time.Hour}, nil)
	if got := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, body)); got.ServerSubHandle == "" || h.subs.Count() != 1 {
		t.Errorf("a delivered reply: handle %q, %d subscriptions", got.ServerSubHandle, h.subs.Count())
	}
}

// checkUndeliveredReport checks that a lost reply was counted under cause and
// logged once, without giving away the handle.
func checkUndeliveredReport(t *testing.T, log *recordingLogger, metrics *causeMetrics, cause, message string) {
	t.Helper()
	if got := metrics.subscriptionErrors(); len(got) != 1 || got[0] != cause {
		t.Errorf("subscription errors %v, want one %s", got, cause)
	}
	n := 0
	for _, line := range log.Lines() {
		if strings.HasPrefix(line, message) {
			n++
		}
		if regexp.MustCompile("[0-9a-f]{32}").MatchString(line) {
			t.Errorf("a whole handle in the log: %s", line)
		}
	}
	if n != 1 {
		t.Errorf("%d lines %q in %q, want one", n, message, log.Lines())
	}
}

// TestDelivery_OverAWriterWithoutFlush: a middleware may hide net/http's
// writer. The delivery can then not be confirmed, but has not failed.
func TestDelivery_OverAWriterWithoutFlush(t *testing.T) {
	r := newTestReader()
	r.Set(backend.ItemRef{ItemName: "A"}, xmlda.NewInt32(1))
	h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r}, Config{ReapInterval: time.Hour}, nil)
	metrics := newCauseMetrics()
	h.metrics = metrics
	post := func(w http.ResponseWriter) {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(subscribeRequestBody("A", "c", true)))
		req.Header.Set("Content-Type", "text/xml")
		h.ServeHTTP(w, req)
	}
	post(struct{ http.ResponseWriter }{httptest.NewRecorder()})
	if n := h.subs.Count(); n != 1 || len(metrics.causes) != 0 {
		t.Errorf("%d subscriptions and errors %v, want the subscription and no error", n, metrics.causes)
	}
	post(&lossyWriter{ResponseRecorder: httptest.NewRecorder(), flushErr: errors.New("connection reset")})
	if n := metrics.count("Subscribe:response_not_sent"); n != 1 {
		t.Errorf("a failed flush was counted %d times as response_not_sent, want once", n)
	}
}

// undeliveredSetup returns a handler with one buffering subscription per
// element of items, which are the names of the item each has.
func undeliveredSetup(t *testing.T, cfg Config, items ...string) (*Handler, *testReader, *clocktest.Fake, []string) {
	fake, r := clocktest.New(testEpoch), newTestReader()
	cfg.ReapInterval, cfg.DefaultSamplingRate = time.Hour, time.Second
	h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r}, cfg, fake)
	var handles []string
	for _, name := range items {
		r.Set(backend.ItemRef{ItemName: name}, xmlda.NewString(""))
		handles = append(handles, decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, opElement("Subscribe", `ReturnValuesOnReply="true"`,
			`<ItemList EnableBuffering="true"><Items ItemName="`+name+`"/></ItemList>`))).ServerSubHandle)
	}
	return h, r, fake, handles
}

func refreshBody(all string, handles ...string) string {
	return opElement("SubscriptionPolledRefresh", `ReturnAllItems="`+all+`"`,
		`<ServerSubHandles>`+strings.Join(handles, `</ServerSubHandles><ServerSubHandles>`)+`</ServerSubHandles>`)
}

// texts returns the values in resp, cut to their first letter and with "!"
// in front of those marked S_DATAQUEUEOVERFLOW.
func texts(t *testing.T, resp *wire.SubscriptionPolledRefreshResponse) string {
	t.Helper()
	var out strings.Builder
	for _, l := range resp.RItemList {
		for _, iv := range l.Items {
			if iv.ResultID == xmlda.SuccessDataQueueOverflow {
				out.WriteString("!")
			}
			s, err := iv.Value.StringValue()
			if err != nil || s == "" {
				t.Fatalf("value %v: %v", iv.Value, err)
			}
			out.WriteString(s[:1])
		}
	}
	return out.String()
}

// TestPolledRefresh_UndeliveredChangesAreNotLost: §3.6.2 (p. 65) has the
// server "send all value changes … since the last SubscriptionPolledRefresh",
// and a client that got no reply cannot know that there was one. The changes
// were gone, and nothing said so.
func TestPolledRefresh_UndeliveredChangesAreNotLost(t *testing.T) {
	for loss := range losses {
		for _, all := range []string{"false", "true"} {
			t.Run(loss+"/ReturnAllItems="+all, func(t *testing.T) {
				h, r, fake, handles := undeliveredSetup(t, Config{}, "A")
				change := func(s string) {
					r.Set(backend.ItemRef{ItemName: "A"}, xmlda.NewString(s))
					fake.Advance(time.Second)
				}
				change("a")
				change("b")
				// While the reply is on its way there is a new change, and the
				// client has reconnected and polls again. (The fault for a
				// panic is written when the refresh is already over.)
				want, onWrite, meanwhile := "ab", func() {}, ""
				if loss != "panic building the answer" {
					want = "abc"
					onWrite = func() {
						if meanwhile != "" {
							return
						}
						meanwhile = "no fault"
						change("c")
						if f := decodeFault(t, postSOAP(t, h, refreshBody("false", handles[0]))); f != nil {
							meanwhile = f.Code.Local
						}
					}
				}
				postLossy(h, refreshBody(all, handles[0], "gone"), loss, onWrite)
				if want == "abc" && meanwhile != "E_BUSY" {
					t.Errorf("a refresh during the delivery got %q, want E_BUSY", meanwhile)
				}
				got := decodeResponse[wire.SubscriptionPolledRefreshResponse](t, postSOAP(t, h, refreshBody("false", handles[0])))
				if s := texts(t, got); s != want || got.DataBufferOverflow {
					t.Errorf("the next refresh returned %q (overflow %v), want %q", s, got.DataBufferOverflow, want)
				}
			})
		}
	}
}

// TestPolledRefresh_ReplyOverTheLimitIsReduced: changes that do not fit into
// MaxResponseBytes used to be consumed by the fault that answered them. The
// refresh after it reported nothing, and no overflow either.
func TestPolledRefresh_ReplyOverTheLimitIsReduced(t *testing.T) {
	for _, all := range []string{"false", "true"} {
		t.Run("ReturnAllItems="+all, func(t *testing.T) {
			h, r, fake, handles := undeliveredSetup(t, Config{MaxResponseBytes: 8000}, "A", "B")
			log, metrics := &recordingLogger{}, newCauseMetrics()
			h.log, h.metrics = log, metrics
			for i := range 20 {
				r.Set(backend.ItemRef{ItemName: "A"}, xmlda.NewString(string(rune('a'+i))+strings.Repeat("v", 1000)))
				if i == 19 { // B has one change, so it loses none
					r.Set(backend.ItemRef{ItemName: "B"}, xmlda.NewString("B"))
				}
				fake.Advance(time.Second)
			}
			got := decodeResponse[wire.SubscriptionPolledRefreshResponse](t, postSOAP(t, h, refreshBody(all, handles...)))
			if s := texts(t, got); s != "!opqrstB" || !got.DataBufferOverflow {
				t.Errorf("got %q (overflow %v), want as many of A's latest values as fit, and only A marked", s, got.DataBufferOverflow)
			}
			if len(got.Errors) != 1 || got.Errors[0].ID != xmlda.SuccessDataQueueOverflow {
				t.Errorf("Errors = %+v, want S_DATAQUEUEOVERFLOW", got.Errors)
			}
			if lines := log.Lines(); len(lines) != 1 || !strings.HasPrefix(lines[0], "WARN reply reduced") ||
				!strings.HasSuffix(lines[0], "limit Config.MaxResponseBytes value 8000") {
				t.Errorf("log %q, want one line that names the limit", lines)
			}
			if len(metrics.causes) != 0 {
				t.Errorf("a served request was counted as failed: %v", metrics.causes)
			}
			// Reported once, like any overflow.
			got = decodeResponse[wire.SubscriptionPolledRefreshResponse](t, postSOAP(t, h, refreshBody("false", handles...)))
			if len(got.RItemList) != 0 || got.DataBufferOverflow {
				t.Errorf("the next refresh returned %q (overflow %v), want nothing", texts(t, got), got.DataBufferOverflow)
			}
		})
	}
}

// TestPolledRefresh_LatestValuesOverTheLimit: if not even one value per item
// fits there is nothing to send, but the fault says how to get the values,
// and doing so returns all of them.
func TestPolledRefresh_LatestValuesOverTheLimit(t *testing.T) {
	h, r, fake, handles := undeliveredSetup(t, Config{MaxResponseBytes: 8000}, "A", "B", "C")
	metrics := newCauseMetrics()
	h.metrics = metrics
	for _, c := range []string{"a", "b"} {
		for _, name := range []string{"A", "B", "C"} {
			r.Set(backend.ItemRef{ItemName: name}, xmlda.NewString(c+strings.Repeat("v", 3000)))
		}
		fake.Advance(time.Second)
	}
	for range 3 {
		f := decodeFault(t, postSOAP(t, h, refreshBody("false", handles...)))
		if f == nil || f.Code.Local != "E_OUTOFMEMORY" || !strings.Contains(f.Text, "larger than the 8000 bytes") ||
			!strings.Contains(f.Text, "fewer ServerSubHandles") {
			t.Fatalf("got %+v, want an E_OUTOFMEMORY that says what to do", f)
		}
	}
	if n := metrics.count("SubscriptionPolledRefresh:response_too_large"); n != 3 {
		t.Errorf("counted %d refusals, want 3", n)
	}
	for _, handle := range handles {
		got := decodeResponse[wire.SubscriptionPolledRefreshResponse](t, postSOAP(t, h, refreshBody("false", handle)))
		if s := texts(t, got); s != "ab" || got.DataBufferOverflow {
			t.Errorf("the refresh of one subscription returned %q (overflow %v), want \"ab\"", s, got.DataBufferOverflow)
		}
	}
}

// TestPolledRefresh_ClientThatDoesNotRead is the loss of a reply over a real
// connection: the write deadline ends it, and the client comes back.
func TestPolledRefresh_ClientThatDoesNotRead(t *testing.T) {
	t.Parallel() // own handler, clock and listener, nothing global
	h, r, fake, handles := undeliveredSetup(t, Config{ResponseWriteTimeout: 200 * time.Millisecond}, "A")
	r.Set(backend.ItemRef{ItemName: "A"}, xmlda.NewString("a"+strings.Repeat("v", 12<<20)))
	fake.Advance(time.Second)
	addr := serveTCP(t, h)
	c := dialTCP(t, addr)
	_ = c.SetReadBuffer(4096)
	sendHTTP(t, c, refreshBody("false", handles[0]))
	waitFor(t, "the request begins", eventually, func() bool { return h.Stats().InFlightPolledRefresh == 1 })
	waitFor(t, "the request ends", eventually, func() bool { return h.Stats().InFlightPolledRefresh == 0 })

	got := decodeResponse[wire.SubscriptionPolledRefreshResponse](t, postSOAP(t, h, refreshBody("false", handles[0])))
	if s := texts(t, got); s != "a" {
		t.Errorf("after the reconnect the refresh returned %q, want the change", s)
	}
}
