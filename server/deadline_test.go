package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// Tests for RequestOptions.RequestDeadline (§3.1.6, p.34):
//
//	If (RequestDeadline - RcvTime) <= 0
//	    Then E_TIMEDOUT fault
//	If (RequestDeadline - current time) <= 0
//	    Then E_TIMEDOUT errors for unprocessed items

const deadlineIn = 10 * time.Second // after testEpoch, when the requests arrive

func deadlineOptions(d time.Duration) string {
	return `<Options ReturnDiagnosticInfo="true" RequestDeadline="` + testEpoch.Add(d).Format(time.RFC3339Nano) + `"/>`
}

// slowStatus lets the clock pass while the server state is fetched.
type slowStatus struct {
	*testStatus
	clk *clocktest.Fake
	d   time.Duration
}

func (s slowStatus) GetStatus(ctx context.Context) (backend.ServerStatus, error) {
	s.clk.Advance(s.d)
	return s.testStatus.GetStatus(ctx)
}

// badItem is refused by the server itself.
const badItem = `<Items ItemName="bad" ClientItemHandle="bad" MaxAge="soon" Timestamp="soon">` + intValue + `</Items>`

func itemsOf(t *testing.T, op string, resp *http.Response) []wire.ItemValue {
	t.Helper()
	if op == "Write" {
		return decodeResponse[wire.WriteResponse](t, resp).RItemList.Items
	}
	return decodeResponse[wire.ReadResponse](t, resp).RItemList.Items
}

func TestRequestDeadline_BeforeProcessing(t *testing.T) {
	bodies := map[string]string{
		"Read":  `<ItemList>` + writeItem("A", "") + badItem + `</ItemList>`,
		"Write": `<ItemList>` + writeItem("A", intValue) + badItem + `</ItemList>`,
	}
	for op, list := range bodies {
		for name, tc := range map[string]struct {
			deadline, statusTakes time.Duration
			fault, timedOut       bool
		}{
			"before receipt":            {deadline: -time.Second, fault: true},
			"at receipt":                {deadline: 0, fault: true},
			"after receipt, by now":     {deadline: time.Second, statusTakes: 2 * time.Second, timedOut: true},
			"exactly now":               {deadline: time.Second, statusTakes: time.Second, timedOut: true},
			"still ahead by an instant": {deadline: time.Second + time.Nanosecond, statusTakes: time.Second},
		} {
			t.Run(op+"/"+name, func(t *testing.T) {
				clk := clocktest.New(testEpoch)
				b := &countingBackend{}
				be := backend.Backend{Status: newTestStatus(), Reader: b, Writer: b}
				h := newTestHandler(t, be, Config{StatusCacheTTL: -1}, clk)
				postSOAP(t, h, getStatusRequestBody("c")) // a state to report is known
				h.backend.Status = slowStatus{newTestStatus(), clk, tc.statusTakes}
				resp := postSOAP(t, h, opElement(op, "", deadlineOptions(tc.deadline)+list))
				if tc.fault {
					if f := decodeFault(t, resp); f == nil || f.Code.Local != "E_TIMEDOUT" {
						t.Errorf("got %+v, want an E_TIMEDOUT fault", f)
					}
				} else {
					items := itemsOf(t, op, resp)
					if got := itemByHandle(t, items, "A").ResultID; (got == xmlda.ErrTimedOut) != tc.timedOut {
						t.Errorf("ResultID %v, want E_TIMEDOUT: %v", got, tc.timedOut)
					}
					if got := itemByHandle(t, items, "bad").ResultID; !got.IsError() || got == xmlda.ErrTimedOut {
						t.Errorf("the malformed item reports %v, want its own condition", got)
					}
				}
				if tc.fault || tc.timedOut {
					if b.items != 0 {
						t.Errorf("%d items reached the backend after the deadline", b.items)
					}
				} else if b.items != 1 {
					t.Errorf("%d items reached the backend, want 1", b.items)
				}
			})
		}
	}
}

// TestRequestDeadline_DuringTheCall has the deadline pass while the backend
// is busy, once with a backend that notices and once with one that does not.
func TestRequestDeadline_DuringTheCall(t *testing.T) {
	for _, op := range []string{"Read", "Write"} {
		for _, heedsContext := range []bool{true, false} {
			name := op + "/ignores the context"
			if heedsContext {
				name = op + "/heeds the context"
			}
			t.Run(name, func(t *testing.T) {
				clk := clocktest.New(testEpoch)
				entered, release := make(chan struct{}), make(chan struct{})
				seen := make(chan error, 1)
				block := func(ctx context.Context) error {
					if d, ok := ctx.Deadline(); !ok || !d.Equal(testEpoch.Add(deadlineIn)) {
						t.Errorf("the backend sees the deadline %v, %v; want the client's", d, ok)
					}
					close(entered)
					if heedsContext {
						<-ctx.Done()
						seen <- ctx.Err()
						return ctx.Err()
					}
					<-release
					return nil
				}
				defer close(release)
				be := backend.Backend{Status: newTestStatus(),
					Reader: funcReader(func(ctx context.Context, _ []backend.ReadRequestItem) (readResults, error) { return nil, block(ctx) }),
					Writer: funcWriter(func(ctx context.Context, _ []backend.WriteRequestItem) (writeResults, error) { return nil, block(ctx) })}
				log := &recordingLogger{}
				h := newTestHandler(t, be, Config{}, clk)
				h.log = log
				timers := clk.PendingCount()
				value := ""
				if op == "Write" {
					value = intValue
				}
				done := make(chan *http.Response, 1)
				go func() {
					done <- doPostSOAP(h, opElement(op, `ReturnValuesOnReply="true"`, deadlineOptions(deadlineIn)+
						`<ItemList>`+writeItem("A", value)+writeItem("B", value)+badItem+`</ItemList>`))
				}()
				<-entered
				clk.Advance(deadlineIn - time.Nanosecond)
				select {
				case <-done:
					t.Fatal("answered before the deadline")
				case <-time.After(20 * time.Millisecond):
				}
				clk.Advance(time.Nanosecond)
				var resp *http.Response
				select {
				case resp = <-done:
				case <-time.After(5 * time.Second):
					t.Fatal("no answer after the deadline")
				}
				items := itemsOf(t, op, resp)
				for _, handle := range []string{"A", "B"} {
					iv := itemByHandle(t, items, handle)
					if iv.ResultID != xmlda.ErrTimedOut || iv.Value != nil {
						t.Errorf("%s: got %+v, want E_TIMEDOUT and no value", handle, iv)
					}
					// Nobody knows whether the write took effect, and that is
					// what the client has to be told.
					if d := deref(iv.DiagnosticInfo); strings.Contains(d, "may or may not have been written") != (op == "Write") || d == "" {
						t.Errorf("%s: DiagnosticInfo %q", handle, d)
					}
				}
				if got := itemByHandle(t, items, "bad").ResultID; !got.IsError() || got == xmlda.ErrTimedOut {
					t.Errorf("the malformed item reports %v, want its own condition", got)
				}
				if logged := strings.Join(log.Lines(), "\n"); strings.Contains(logged, "WARN") != (op == "Write") || strings.Contains(logged, "ERROR") {
					t.Errorf("log %q, want a warning for the Write alone", logged)
				}
				if heedsContext {
					if err := <-seen; !errors.Is(err, context.DeadlineExceeded) {
						t.Errorf("the backend sees %v, want DeadlineExceeded", err)
					}
				}
				if n := clk.PendingCount(); n != timers {
					t.Errorf("%d timers after the request, %d before", n, timers)
				}
			})
		}
	}
}

// TestRequestDeadline_DuringTheReadBack: by then the writes are done, and
// their results known.
func TestRequestDeadline_DuringTheReadBack(t *testing.T) {
	clk := clocktest.New(testEpoch)
	be := backend.Backend{Status: newTestStatus(), Writer: echoWriter{},
		Reader: funcReader(func(ctx context.Context, _ []backend.ReadRequestItem) (readResults, error) {
			clk.Advance(deadlineIn)
			return nil, ctx.Err()
		})}
	h := newTestHandler(t, be, Config{}, clk)
	iv := decodeResponse[wire.WriteResponse](t, postSOAP(t, h, writeBody("true", deadlineOptions(deadlineIn), writeItem("A", intValue)))).RItemList.Items[0]
	if !iv.ResultID.IsZero() || iv.Value != nil || !strings.Contains(deref(iv.DiagnosticInfo), "was written") {
		t.Errorf("got %+v, want a successful write without its value", iv)
	}

	// Passed while writing, noticed by nobody: the results are there, and
	// no read is started any more.
	reads := 0
	be.Writer = funcWriter(func(_ context.Context, items []backend.WriteRequestItem) (writeResults, error) {
		clk.Advance(deadlineIn)
		return make(writeResults, len(items)), nil
	})
	be.Reader = funcReader(func(context.Context, []backend.ReadRequestItem) (readResults, error) { reads++; return nil, nil })
	h = newTestHandler(t, be, Config{BackendTimeout: -1}, clk)
	iv = decodeResponse[wire.WriteResponse](t, postSOAP(t, h, writeBody("true", deadlineOptions(2*deadlineIn), writeItem("A", intValue)))).RItemList.Items[0]
	if !iv.ResultID.IsZero() || iv.Value != nil || reads != 0 {
		t.Errorf("got %+v after %d reads, want a successful write and no read", iv, reads)
	}
}

// TestRequestDeadline_LeavesNoTimer: a request answered in time must not
// hold on to its context until the deadline, which the client chooses.
func TestRequestDeadline_LeavesNoTimer(t *testing.T) {
	clk := clocktest.New(testEpoch)
	h := newTestHandler(t, amplifyingBackend(), Config{}, clk)
	before := clk.PendingCount()
	for _, op := range []string{"Read", "Write"} {
		postSOAP(t, h, opElement(op, "", deadlineOptions(1000*time.Hour)+`<ItemList>`+writeItem("A", intValue)+`</ItemList>`))
	}
	if n := clk.PendingCount(); n != before {
		t.Errorf("%d timers after the requests, %d before", n, before)
	}
}

// TestRequestTimeout_IsAFault: "In the case of the system based timeout,
// the whole request will fail" (p.34), also if the client set a deadline of
// its own that is later.
func TestRequestTimeout_IsAFault(t *testing.T) {
	be := backend.Backend{Status: newTestStatus(),
		Reader: funcReader(func(ctx context.Context, _ []backend.ReadRequestItem) (readResults, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		})}
	h := newTestHandler(t, be, Config{RequestTimeout: 20 * time.Millisecond}, clocktest.New(testEpoch))
	f := decodeFault(t, postSOAP(t, h, opElement("Read", "", deadlineOptions(time.Hour)+`<ItemList><Items ItemName="A"/></ItemList>`)))
	if f == nil || f.Code.Local != "E_TIMEDOUT" {
		t.Errorf("got %+v, want an E_TIMEDOUT fault", f)
	}
}

// TestInterruptedWrite_SaysWhatIsUnknown: a write that was cut off may have
// taken effect, now or later. The client learns that from what it gets
// without asking: from the text of the fault if it was one of the server's
// own timeouts, "the whole request will fail" (§3.1.6, p.34), and from the
// Errors if it was the RequestDeadline.
func TestInterruptedWrite_SaysWhatIsUnknown(t *testing.T) {
	const unknown, unwritten = "may or may not have been written", "not written"
	interrupted := funcWriter(func(ctx context.Context, _ []backend.WriteRequestItem) (writeResults, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	itsOwn := funcWriter(func(context.Context, []backend.WriteRequestItem) (writeResults, error) {
		return nil, &backend.BackendError{Code: xmlda.ErrTimedOut}
	})
	stuck := make(chan struct{})
	defer close(stuck)
	never := funcWriter(func(context.Context, []backend.WriteRequestItem) (writeResults, error) { <-stuck; return nil, nil })
	german := func(code xmlda.ErrorCode, _ string) string { return "Zeit abgelaufen." }

	for name, tc := range map[string]struct {
		w       backend.Writer
		cfg     Config
		options string
	}{
		// Long enough to get to the write on a busy machine.
		"RequestTimeout": {interrupted, Config{RequestTimeout: time.Second}, ""},
		"RequestTimeout before the RequestDeadline": {interrupted, Config{RequestTimeout: time.Second}, deadlineOptions(time.Hour)},
		"BackendTimeout":    {never, Config{BackendTimeout: 20 * time.Millisecond}, ""},
		"the backend's own": {itsOwn, Config{}, ""},
		"with a hook":       {itsOwn, Config{ErrorText: german}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: newTestReader(), Writer: tc.w}, Config{ErrorText: tc.cfg.ErrorText}, clocktest.New(testEpoch))
			// The limits must not end the request while it fetches the
			// server state, before the write.
			postSOAP(t, h, getStatusRequestBody("c"))
			if tc.cfg.RequestTimeout > 0 {
				h.cfg.RequestTimeout = tc.cfg.RequestTimeout
			}
			if tc.cfg.BackendTimeout > 0 {
				h.cfg.BackendTimeout = tc.cfg.BackendTimeout
			}
			log := &recordingLogger{}
			h.log = log
			f := decodeFault(t, postSOAP(t, h, writeBody("true", tc.options, writeItem("A", intValue))))
			if f == nil || f.Code.Local != "E_TIMEDOUT" || !strings.Contains(f.Text, unknown) {
				t.Errorf("got %+v, want an E_TIMEDOUT fault saying that the items %s", f, unknown)
			}
			if f != nil && strings.HasPrefix(f.Text, "Zeit abgelaufen. ") != (tc.cfg.ErrorText != nil) {
				t.Errorf("text %q", f.Text)
			}
			if logged := strings.Join(log.Lines(), "\n"); !strings.Contains(logged, "WARN ") || !strings.Contains(logged, "unknown") {
				t.Errorf("log %q, want a warning", logged)
			}
		})
	}
	// Any other failure keeps its text.
	be := backend.Backend{Status: newTestStatus(), Reader: newTestReader(), Writer: failingBackend{&backend.BackendError{Code: xmlda.ErrAccessDenied}}}
	if f := decodeFault(t, postSOAP(t, newTestHandler(t, be, Config{}, nil), writeBody("true", "", writeItem("A", intValue)))); f == nil || strings.Contains(f.Text, "written") {
		t.Errorf("got %+v, want E_ACCESS_DENIED with its own text", f)
	}

	for name, tc := range map[string]struct {
		passes time.Duration // of the time to the deadline, before the write
		hook   func(xmlda.ErrorCode, string) string
		want   string
	}{
		"deadline while writing":              {0, nil, unknown},
		"deadline while writing, with a hook": {0, german, unknown},
		"deadline before writing":             {deadlineIn, nil, unwritten},
	} {
		t.Run(name, func(t *testing.T) {
			clk := clocktest.New(testEpoch)
			be := backend.Backend{Status: slowStatus{newTestStatus(), clk, 0}, Reader: newTestReader(),
				Writer: funcWriter(func(ctx context.Context, items []backend.WriteRequestItem) (writeResults, error) {
					clk.Advance(deadlineIn)
					return nil, ctx.Err()
				})}
			h := newTestHandler(t, be, Config{ErrorText: tc.hook, StatusCacheTTL: -1}, clk)
			postSOAP(t, h, getStatusRequestBody("c"))
			h.backend.Status = slowStatus{newTestStatus(), clk, tc.passes}
			got := decodeResponse[wire.WriteResponse](t, postSOAP(t, h, writeBody("false",
				`<Options RequestDeadline="`+testEpoch.Add(deadlineIn).Format(time.RFC3339)+`"/>`, writeItem("A", intValue)+badItem)))
			texts := 0
			for _, e := range got.Errors {
				if strings.Contains(e.Text, unknown) || strings.Contains(e.Text, unwritten) {
					texts++
				}
				if e.ID != xmlda.ErrTimedOut {
					continue
				}
				if !strings.Contains(e.Text, tc.want) || strings.HasPrefix(e.Text, "Zeit abgelaufen. ") != (tc.hook != nil) {
					t.Errorf("E_TIMEDOUT has the text %q, want it to say %q", e.Text, tc.want)
				}
			}
			if texts != 1 {
				t.Errorf("Errors %+v, want that said of E_TIMEDOUT only", got.Errors)
			}
		})
	}
}

// blockedStatus answers the first requests and then not before release.
type blockedStatus struct {
	*testStatus
	blocked atomic.Bool
	entered chan struct{}
	release chan struct{}
}

func (s *blockedStatus) GetStatus(ctx context.Context) (backend.ServerStatus, error) {
	if s.blocked.Load() {
		s.entered <- struct{}{}
		<-s.release // whatever ctx says
	}
	return s.testStatus.GetStatus(ctx)
}

// TestRequestDeadline_DuringTheStatusFetch: the server asks for its state
// before it processes a request, and the client's time runs meanwhile.
func TestRequestDeadline_DuringTheStatusFetch(t *testing.T) {
	list := `<ItemList>` + writeItem("A", intValue) + `</ItemList>`
	for _, ttl := range []time.Duration{0, -1} {
		for _, op := range []string{"Read", "Write"} {
			for _, known := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s/cache %v/state known %v", op, ttl, known), func(t *testing.T) {
					clk := clocktest.New(testEpoch)
					st := &blockedStatus{testStatus: newTestStatus(), entered: make(chan struct{}, 1), release: make(chan struct{})}
					defer close(st.release)
					b := &countingBackend{}
					h := newTestHandler(t, backend.Backend{Status: st, Reader: b, Writer: b}, Config{StatusCacheTTL: ttl}, clk)
					if known {
						postSOAP(t, h, getStatusRequestBody("c"))
						clk.Advance(time.Minute) // past any cache
					}
					st.blocked.Store(true)
					done := make(chan *http.Response, 1)
					start := clk.Now().Sub(testEpoch)
					go func() { done <- doPostSOAP(h, opElement(op, "", deadlineOptions(start+deadlineIn)+list)) }()
					<-st.entered
					clk.Advance(deadlineIn - time.Nanosecond)
					select {
					case <-done:
						t.Fatal("answered before the deadline")
					case <-time.After(20 * time.Millisecond):
					}
					clk.Advance(time.Nanosecond)
					var resp *http.Response
					select {
					case resp = <-done:
					case <-time.After(5 * time.Second):
						t.Fatal("no answer after the deadline")
					}
					if known {
						// "E_TIMEDOUT errors for unprocessed items"
						if got := itemsOf(t, op, resp)[0].ResultID; got != xmlda.ErrTimedOut {
							t.Errorf("ResultID %v, want E_TIMEDOUT", got)
						}
					} else if f := decodeFault(t, resp); f == nil || f.Code.Local != "E_TIMEDOUT" || strings.Contains(f.Text, "may or may not") {
						// A response would have to state the server state.
						t.Errorf("got %+v, want an E_TIMEDOUT fault", f)
					}
					if b.items != 0 {
						t.Errorf("%d items reached the backend", b.items)
					}
				})
			}
		}
	}
}

// TestRequestDeadline_PassedAtReceipt needs nothing from the backend, not
// even its state, for any of the operations that have a deadline.
func TestRequestDeadline_PassedAtReceipt(t *testing.T) {
	list := `<ItemList>` + writeItem("A", intValue) + `</ItemList>`
	for name, body := range map[string]string{
		"Read":                      opElement("Read", "", deadlineOptions(0)+list),
		"Write":                     opElement("Write", "", deadlineOptions(0)+list),
		"Subscribe":                 opElement("Subscribe", "", deadlineOptions(0)+list),
		"SubscriptionPolledRefresh": opElement("SubscriptionPolledRefresh", "", deadlineOptions(0)+`<ServerSubHandles>x</ServerSubHandles>`),
		// Not where the schema has them, but found all the same.
		"options last (Read)":  opElement("Read", "", list+deadlineOptions(0)),
		"options last (Write)": opElement("Write", "", list+deadlineOptions(0)),
	} {
		t.Run(name, func(t *testing.T) {
			b := &countingBackend{}
			st := newTestStatus()
			metrics := newCauseMetrics()
			h, err := New(Deps{Backend: backend.Backend{Status: st, Reader: b, Writer: b}, Clock: clocktest.New(testEpoch), Metrics: metrics}, Config{})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = h.Shutdown(context.Background()) }()
			if f := decodeFault(t, postSOAP(t, h, body)); f == nil || f.Code.Local != "E_TIMEDOUT" {
				t.Errorf("got %+v, want an E_TIMEDOUT fault", f)
			}
			if b.items != 0 {
				t.Errorf("%d items reached the backend", b.items)
			}
			if n := len(st.CalledLocales()); n != 0 && !strings.HasPrefix(name, "options last") {
				t.Errorf("the backend was asked for its status %d times", n)
			}
			op, _, _ := strings.Cut(strings.TrimSuffix(strings.TrimPrefix(name, "options last ("), ")"), " ")
			if metrics.count(op+":deadline_exceeded") != 1 {
				t.Errorf("counted %v", metrics.causes)
			}
		})
	}
}

// TestWithRequestDeadline_EarlierDeadlineWins: a backend that plans by
// ctx.Deadline must see "the lesser of the RequestDeadline and the system
// based timeout" (§3.1.6, pp. 34-35).
func TestWithRequestDeadline_EarlierDeadlineWins(t *testing.T) {
	h := newTestHandler(t, amplifyingBackend(), Config{}, clocktest.New(time.Now()))
	sooner, later := time.Now().Add(time.Hour), time.Now().Add(2*time.Hour)
	for name, tc := range map[string]struct{ server, client time.Time }{
		"server's": {sooner, later},
		"client's": {later, sooner},
	} {
		parent, cancel := context.WithDeadline(context.Background(), tc.server)
		ctx, stop := h.withRequestDeadline(parent, wire.RequestOptions{RequestDeadline: &tc.client})
		if got, ok := ctx.Deadline(); !ok || !got.Equal(sooner) {
			t.Errorf("%s: Deadline %v, %v; want %v", name, got, ok, sooner)
		}
		stop()
		cancel()
	}
}

// TestRequestDeadline_PassedAtReceipt_WhateverTheState: a state in which the
// operation is refused is no answer to a request that came too late, which
// might have been fine a moment earlier or later.
func TestRequestDeadline_PassedAtReceipt_WhateverTheState(t *testing.T) {
	st := newTestStatus()
	st.SetState(xmlda.ServerStateFailed)
	b := &countingBackend{}
	h := newTestHandler(t, backend.Backend{Status: st, Reader: b, Writer: b}, Config{}, clocktest.New(testEpoch))
	postSOAP(t, h, getStatusRequestBody("c")) // the state is known
	for d, want := range map[time.Duration]string{0: "E_TIMEDOUT", time.Hour: "E_SERVERSTATE"} {
		f := decodeFault(t, postSOAP(t, h, opElement("Read", "", deadlineOptions(d)+`<ItemList>`+writeItem("A", "")+`</ItemList>`)))
		if f == nil || f.Code.Local != want {
			t.Errorf("deadline in %v: got %+v, want %s", d, f, want)
		}
	}
}

// TestRequestDeadline_Subscribe: after receipt, the deadline is about the
// items, "Then E_TIMEDOUT errors for unprocessed items" (§3.1.6, p.34). As
// those are rejected, there is no subscription (§3.5.2, p.60).
func TestRequestDeadline_Subscribe(t *testing.T) {
	list := `<ItemList>` + writeItem("A", "") + `<Items ItemName="bad" ClientItemHandle="bad" RequestedSamplingRate="soon"/></ItemList>`
	check := func(t *testing.T, h *Handler, resp *http.Response, timedOut bool) {
		t.Helper()
		got := decodeResponse[wire.SubscribeResponse](t, resp)
		codes := map[string]xmlda.ErrorCode{}
		for _, it := range got.RItemList.Items {
			codes[it.ItemValue.ClientItemHandle] = it.ItemValue.ResultID
		}
		if (codes["A"] == xmlda.ErrTimedOut) != timedOut || !codes["bad"].IsError() || codes["bad"] == xmlda.ErrTimedOut {
			t.Errorf("codes %v, want E_TIMEDOUT for A: %v, and its own condition for the malformed item", codes, timedOut)
		}
		if n := h.subs.Count(); (got.ServerSubHandle == "") != timedOut || (n == 0) != timedOut {
			t.Errorf("handle %q and %d subscriptions, want none: %v", got.ServerSubHandle, n, timedOut)
		}
	}
	for name, tc := range map[string]struct {
		statusTakes time.Duration
		timedOut    bool
	}{
		"passed by now": {deadlineIn + time.Second, true},
		"still ahead":   {deadlineIn - time.Second, false},
	} {
		t.Run(name, func(t *testing.T) {
			clk := clocktest.New(testEpoch)
			b := &countingBackend{}
			h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: b}, Config{StatusCacheTTL: -1}, clk)
			postSOAP(t, h, getStatusRequestBody("c")) // a state to report is known
			h.backend.Status = slowStatus{newTestStatus(), clk, tc.statusTakes}
			check(t, h, postSOAP(t, h, opElement("Subscribe", `ReturnValuesOnReply="true"`, deadlineOptions(deadlineIn)+list)), tc.timedOut)
			if (b.items == 0) != tc.timedOut {
				t.Errorf("%d items reached the backend", b.items)
			}
		})
	}
	t.Run("during the read", func(t *testing.T) {
		clk := clocktest.New(testEpoch)
		entered, release := make(chan struct{}), make(chan struct{})
		defer close(release)
		r := funcReader(func(ctx context.Context, items []backend.ReadRequestItem) (readResults, error) {
			if d, ok := ctx.Deadline(); !ok || d.After(testEpoch.Add(deadlineIn)) {
				t.Errorf("the backend sees the deadline %v, %v; want the client's", d, ok)
			}
			close(entered)
			<-release
			return make(readResults, len(items)), nil
		})
		h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r}, Config{}, clk)
		go func() { <-entered; clk.Advance(deadlineIn) }()
		check(t, h, postSOAP(t, h, opElement("Subscribe", `ReturnValuesOnReply="true"`, deadlineOptions(deadlineIn)+list)), true)
	})
}

// TestRequestDeadline_PolledRefresh: here the "RequestDeadline is only
// applicable for the condition of RcvTime being after the RequestDeadline.
// For all other cases, HoldTime and WaitTime control the server behavior
// after the initial receipt" (§3.6.1, p.62).
func TestRequestDeadline_PolledRefresh(t *testing.T) {
	const second = time.Second
	hold := func(d time.Duration) string { return `HoldTime="` + testEpoch.Add(d).Format(time.RFC3339Nano) + `" ` }
	for name, tc := range map[string]struct {
		statusTakes time.Duration
		attrs       string
		advance     []time.Duration // while the request waits
	}{
		"passed before processing": {statusTakes: 11 * second},
		"passed during the hold":   {attrs: hold(20 * second), advance: []time.Duration{20 * second}},
		"passed during the wait":   {attrs: hold(5*second) + `WaitTime="10000"`, advance: []time.Duration{5 * second, 10 * second}},
	} {
		t.Run(name, func(t *testing.T) {
			clk := clocktest.New(testEpoch)
			r := newTestReader()
			r.Set(backend.ItemRef{ItemName: "A"}, xmlda.NewInt32(1))
			h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r},
				Config{StatusCacheTTL: -1, ReapInterval: 24 * time.Hour, DefaultSamplingRate: 12 * time.Hour}, clk)
			sub := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, opElement("Subscribe", `ReturnValuesOnReply="true"`, `<ItemList><Items ItemName="A"/></ItemList>`)))
			h.backend.Status = slowStatus{newTestStatus(), clk, tc.statusTakes}
			const timers = 2 // the reaper's and the poll's
			if !clk.WaitForPending(timers, eventually) {
				t.Fatal("the subscription is not polled")
			}
			done := make(chan *http.Response, 1)
			go func() {
				done <- postSOAP(t, h, opElement("SubscriptionPolledRefresh", tc.attrs, deadlineOptions(deadlineIn)+
					`<ServerSubHandles>`+sub.ServerSubHandle+`</ServerSubHandles>`))
			}()
			for _, d := range tc.advance {
				if !clk.WaitForPending(timers+1, eventually) {
					t.Fatal("the request does not wait")
				}
				select {
				case <-done:
					t.Fatal("answered before the end of HoldTime and WaitTime")
				default:
				}
				clk.Advance(d)
			}
			// A WaitTime of 0 is a timer as well.
			waitFor(t, "the answer", eventually, func() bool { clk.Advance(0); return len(done) == 1 })
			if got := decodeResponse[wire.SubscriptionPolledRefreshResponse](t, <-done); len(got.InvalidServerSubHandles) != 0 || len(got.Errors) != 0 {
				t.Errorf("got %+v, want an ordinary reply", got)
			}
		})
	}
}

// TestRequestDeadline_PolledRefreshDuringTheStatusFetch: other operations are
// answered with E_TIMEDOUT when their deadline passes there, but for a refresh
// it only counts at receipt (§3.6.1, p.62).
func TestRequestDeadline_PolledRefreshDuringTheStatusFetch(t *testing.T) {
	clk := clocktest.New(testEpoch)
	r := newTestReader()
	r.Set(backend.ItemRef{ItemName: "A"}, xmlda.NewInt32(1))
	st := &blockedStatus{testStatus: newTestStatus(), entered: make(chan struct{}, 1), release: make(chan struct{})}
	h := newTestHandler(t, backend.Backend{Status: st, Reader: r}, Config{StatusCacheTTL: -1, ReapInterval: 24 * time.Hour}, clk)
	sub := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, opElement("Subscribe", `ReturnValuesOnReply="true"`, `<ItemList><Items ItemName="A"/></ItemList>`)))
	release := sync.OnceFunc(func() { close(st.release) })
	defer release()
	st.blocked.Store(true)
	done := make(chan *http.Response, 1)
	go func() {
		done <- doPostSOAP(h, opElement("SubscriptionPolledRefresh", "", deadlineOptions(deadlineIn)+`<ServerSubHandles>`+sub.ServerSubHandle+`</ServerSubHandles>`))
	}()
	<-st.entered
	clk.Advance(deadlineIn + time.Second)
	select {
	case <-done:
		t.Fatal("answered at the deadline")
	case <-time.After(20 * time.Millisecond):
	}
	release()
	if got := decodeResponse[wire.SubscriptionPolledRefreshResponse](t, <-done); len(got.InvalidServerSubHandles) != 0 || len(got.Errors) != 0 {
		t.Errorf("got %+v, want an ordinary reply", got)
	}
}

// TestOptionsBeforeDecoding_Namespace: what is read of a request in advance
// follows the rule for elements of the rest of it (xmlda, isOwn).
func TestOptionsBeforeDecoding_Namespace(t *testing.T) {
	for ns, own := range map[string]bool{xmlda.Namespace: true, "": true, "urn:vendor": false} {
		doc, err := wire.NewDocument([]byte(opElement("Read", "", strings.Replace(deadlineOptions(0), "<Options", `<Options xmlns="`+ns+`"`, 1))))
		if err != nil {
			t.Fatal(err)
		}
		if got := optionsBeforeDecoding("Read", doc).RequestDeadline; (got != nil) != own {
			t.Errorf("Options in the namespace %q: a RequestDeadline is found: %v, want %v", ns, got != nil, own)
		}
	}
}
