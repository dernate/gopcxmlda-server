package server

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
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

func (s slowStatus) GetStatus(ctx context.Context, locale string) (backend.ServerStatus, error) {
	s.clk.Advance(s.d)
	return s.testStatus.GetStatus(ctx, locale)
}

// badItem is refused by the server itself.
const badItem = `<Items ItemName="bad" ClientItemHandle="bad" MaxAge="soon" Timestamp="soon">` + intValue + `</Items>`

func itemsOf(t *testing.T, op string, resp *http.Response) []xmlda.ItemValue {
	t.Helper()
	if op == "Write" {
		return decodeResponse[xmlda.WriteResponse](t, resp).RItemList.Items
	}
	return decodeResponse[xmlda.ReadResponse](t, resp).RItemList.Items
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
				h := newTestHandler(t, backend.Backend{Status: slowStatus{newTestStatus(), clk, tc.statusTakes}, Reader: b, Writer: b}, Config{}, clk)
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
	iv := decodeResponse[xmlda.WriteResponse](t, postSOAP(t, h, writeBody("true", deadlineOptions(deadlineIn), writeItem("A", intValue)))).RItemList.Items[0]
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
	iv = decodeResponse[xmlda.WriteResponse](t, postSOAP(t, h, writeBody("true", deadlineOptions(2*deadlineIn), writeItem("A", intValue)))).RItemList.Items[0]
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
