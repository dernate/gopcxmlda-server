package subscription

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/telemetry"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestShutdown_WaitsForAbandonedCall: giving up on a call must not hide it
// from Wait, which promises that every background goroutine has exited. In
// virtual time, because a machine that is busy for 20 ms is no reason for the
// first read, which is not stuck, to be given up as well.
func TestShutdown_WaitsForAbandonedCall(t *testing.T) {
	synctest.Test(t, testShutdownWaits)
}

func testShutdownWaits(t *testing.T) {
	r := &blockingReader{fakeReader: newFakeReader(), started: make(chan struct{}, 1), release: make(chan struct{})}
	ref := backend.ItemRef{ItemName: "Item1"}
	r.Set(ref, xmlda.NewInt32(1))
	m := NewManager(backend.Backend{Reader: r}, nil, nil, nil, Config{
		ReapInterval: time.Hour, BackendTimeout: 20 * time.Millisecond,
	})
	handle := createOneItem(t, m, ref, time.Millisecond, false)
	<-r.started
	deadline := time.Now().Add(5 * time.Second)
	for { // until the read has been given up
		res, err := m.PolledRefresh(context.Background(), RefreshRequest{Handles: []Handle{handle}})
		if err != nil {
			t.Fatalf("PolledRefresh: %v", err)
		}
		if len(res.Subscriptions) == 1 && res.Subscriptions[0].Items[0].ResultID == xmlda.ErrTimedOut {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the stuck read was never reported")
		}
		time.Sleep(time.Millisecond)
	}

	short, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := m.Shutdown(short); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Shutdown = %v while a call into the backend was still running", err)
	}
	close(r.release)
	long, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := m.Wait(long); err != nil {
		t.Errorf("Wait after the call returned: %v", err)
	}
}

// lateWatchReader answers WatchItems only when released, and then sends on
// an unbuffered channel without watching its context — what a simple
// backend does.
type lateWatchReader struct {
	*fakeReader
	release chan struct{}
	ctxErr  chan error
	sent    chan struct{}
}

func (r *lateWatchReader) WatchItems(ctx context.Context, items []backend.WatchRequest) (<-chan backend.ChangeEvent, error) {
	<-r.release
	ch := make(chan backend.ChangeEvent)
	go func() {
		r.ctxErr <- ctx.Err()
		for range 3 {
			ch <- backend.ChangeEvent{Ref: items[0].Ref, Sample: backend.ItemSample{Value: xmlda.NewInt32(666)}}
		}
		close(ch)
		close(r.sent)
	}()
	return ch, nil
}

// TestPush_LateWatchIsToldAndDrained: a WatchItems that answers after the
// subscription has fallen back to polling used to leave its channel
// without a reader and its context alive, blocking the backend's sender
// until the subscription ended.
func TestPush_LateWatchIsToldAndDrained(t *testing.T) {
	fake := clocktest.New(testEpoch)
	r := &lateWatchReader{fakeReader: newFakeReader(), release: make(chan struct{}),
		ctxErr: make(chan error, 1), sent: make(chan struct{})}
	ref := backend.ItemRef{ItemName: "Item1"}
	r.Set(ref, xmlda.NewInt32(1))
	m := newTestManager(r, fake, Config{ReapInterval: time.Hour, PollTimeout: 5 * time.Second})
	defer shutdownManager(t, m)

	before := fake.PendingCount()
	created := make(chan CreateResult, 1)
	go func() {
		res, _ := m.Create(context.Background(), CreateRequest{ReturnValuesOnReply: true, Items: []CreateItemRequest{{Ref: ref}}})
		created <- res
	}()
	waitForPending(t, fake, before+1)
	fake.Advance(5 * time.Second)
	res := <-created
	if res.Handle == "" {
		t.Fatal("no subscription was created")
	}

	close(r.release)
	if err := <-r.ctxErr; err == nil {
		t.Error("the unwanted watch's context is still alive; the backend cannot know to stop")
	}
	select {
	case <-r.sent:
	case <-time.After(5 * time.Second):
		t.Fatal("the backend's sender is blocked on a channel nobody reads")
	}
	// Its events are not applied: this subscription polls.
	got, err := m.PolledRefresh(context.Background(), RefreshRequest{Handles: []Handle{res.Handle}})
	if err != nil || len(got.Subscriptions) != 0 {
		t.Errorf("got %+v (err %v), want no change from the discarded watch", got.Subscriptions, err)
	}
}

type panicOnPollReader struct {
	*fakeReader
	panics bool
}

func (r *panicOnPollReader) Read(ctx context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	if r.panics {
		panic("poll panic")
	}
	return r.fakeReader.Read(ctx, items)
}

// TestPoll_PanickingReadIsReported: a poll whose read panics leaves the
// server as ignorant of the items as one that fails, and must say so.
func TestPoll_PanickingReadIsReported(t *testing.T) {
	fake := clocktest.New(testEpoch)
	r := &panicOnPollReader{fakeReader: newFakeReader()}
	ref := backend.ItemRef{ItemName: "Item1"}
	r.Set(ref, xmlda.NewInt32(1))
	m := newTestManager(r, fake, Config{ReapInterval: time.Hour})
	defer shutdownManager(t, m)
	handle := createOneItem(t, m, ref, time.Second, false)

	r.panics = true
	fake.Advance(time.Second)
	res, err := m.PolledRefresh(context.Background(), RefreshRequest{Handles: []Handle{handle}})
	if err != nil {
		t.Fatalf("PolledRefresh: %v", err)
	}
	if len(res.Subscriptions) != 1 || res.Subscriptions[0].Items[0].ResultID != xmlda.ErrFail {
		t.Errorf("got %+v, want the item reporting E_FAIL", res.Subscriptions)
	}
	if strings.Contains(res.Subscriptions[0].Items[0].DiagnosticInfo, "panic") {
		t.Error("the panic value reached the client")
	}
}

// TestCreate_PanicReachesTheCaller: Subscribe's reads run on a goroutine of
// their own, where an unrecovered panic would end the process. It belongs
// to the request that caused it, with the stack it happened on.
func TestCreate_PanicReachesTheCaller(t *testing.T) {
	m := newTestManager(&panicOnPollReader{fakeReader: newFakeReader(), panics: true}, clocktest.New(testEpoch), Config{ReapInterval: time.Hour})
	defer shutdownManager(t, m)
	defer func() {
		got, _ := recover().(string) // which any logger can print
		if !strings.Contains(got, "poll panic") || !strings.Contains(got, "panicOnPollReader") {
			t.Errorf("recovered %q, want the panic's value and stack", got)
		}
	}()
	_, err := m.Create(context.Background(), CreateRequest{ReturnValuesOnReply: true, Items: []CreateItemRequest{{}}})
	t.Errorf("Create returned (%v)", err)
}

// TestCallBackend_ExpiredCallIsNotMade: a call whose caller has given up
// before it got to run must not enter the backend any more.
func TestCallBackend_ExpiredCallIsNotMade(t *testing.T) {
	m := newTestManager(newFakeReader(), clocktest.New(testEpoch), Config{ReapInterval: time.Hour})
	expired, cancel := context.WithCancel(context.Background())
	cancel()
	var entered atomic.Int32
	for range 100 { // the caller may or may not have given up by then
		c, err := m.beginCall(callKey{}, false, nil, m.pollGate)
		if err != nil {
			t.Fatal(err)
		}
		_, err = callBackend(expired, c, opPoll, func() (int, error) { entered.Add(1); return 0, nil })
		if !errors.Is(err, context.Canceled) {
			t.Errorf("callBackend = %v, want the context's error", err)
		}
	}
	shutdownManager(t, m) // waits for the calls' goroutines
	if n := entered.Load(); n != 0 {
		t.Errorf("%d of 100 expired calls were made", n)
	}
}

// TestPendingCall_HasReturned: a call whose result has been received is not
// a stuck one, even if its goroutine is not gone yet. Nothing would tell
// its items' suspects later that it is.
func TestPendingCall_HasReturned(t *testing.T) {
	m := newTestManager(newFakeReader(), clocktest.New(testEpoch), Config{ReapInterval: time.Hour})
	defer shutdownManager(t, m)
	c, err := m.beginCall(callKey{}, false, nil, m.pollGate)
	if err != nil {
		t.Fatal(err)
	}
	if !c.hasReturned() {
		t.Error("a call that was not given up is taken for a stuck one")
	}
	if !c.giveUp() || c.hasReturned() {
		t.Error("a call that was given up is taken for one that has returned")
	}
	c.finish(opPoll, "")
	if !c.hasReturned() {
		t.Error("a call that has returned late is taken for a stuck one")
	}
}

// TestGates_Limits pins the limits documented on Config.MaxConcurrentPolls
// and in calls.go as a Manager really sets them up, by filling them with
// calls that never return.
func TestGates_Limits(t *testing.T) {
	for polls, all := range map[int]int{1: 4096, 32: 4096, 40: 128 * 40} {
		t.Run(fmt.Sprintf("MaxConcurrentPolls=%d", polls), func(t *testing.T) { testGateLimits(t, polls, all) })
	}
}

func testGateLimits(t *testing.T, polls, allPolls int) {
	r := newFakeReader()
	r.Set(tableRef, xmlda.NewInt32(1))
	m := newTestManager(r, clocktest.New(testEpoch), Config{ReapInterval: time.Hour, MaxConcurrentPolls: polls})
	defer shutdownManager(t, m)
	h := createOneItem(t, m, tableRef, time.Hour, false)
	m.mu.RLock()
	s := m.subs[h]
	m.mu.RUnlock()
	for _, tc := range []struct {
		name           string
		gate           *callGate
		repeats, calls int
	}{
		{"one subscription", s.callGate, 18, 24},
		{"all polls", m.pollGate, allPolls / 2, allPolls},
		{"Subscribe reads", m.createGate, 512, 1024},
		{"Subscribe rates and watches", m.optionalGate, 512, 1024},
		{"Subscribe ranges", m.rangeGate, 64, 128},
	} {
		// Subscribe's own call counts until its goroutine is gone, which can
		// be a moment after Create has returned.
		eventually(t, 10*time.Second, "the gate to be empty", func() bool {
			running, _ := tc.gate.counts()
			return running == 0
		})
		now, admitted := testEpoch, 0
		fill := func(repeat bool) {
			for refused := 0; refused < 3; {
				if _, err := tc.gate.admit(callKey{}, repeat, now, telemetry.NoopLogger()); err != nil {
					refused++
					now = now.Add(365 * 24 * time.Hour) // past any ration
					continue
				}
				refused = 0
				tc.gate.abandon(callKey{})
				admitted++
			}
		}
		fill(true)
		if admitted != tc.repeats {
			t.Errorf("%s: %d repeated calls were admitted, want %d", tc.name, admitted, tc.repeats)
		}
		fill(false)
		if admitted != tc.calls {
			t.Errorf("%s: %d calls were admitted, want %d", tc.name, admitted, tc.calls)
		}
	}
}

// TestCallBackend_LatePanicIsLogged: nobody waits for an abandoned call any
// more, so the log is the only place that can tell of its panic. One in time
// is raised at the caller, which logs it.
func TestCallBackend_LatePanicIsLogged(t *testing.T) {
	log := newLogCounter()
	m := NewManager(backend.Backend{Reader: newFakeReader()}, clock.Real{}, log, nil, Config{ReapInterval: time.Hour})
	defer shutdownManager(t, m)
	call := func(ctx context.Context, f func() (int, error)) (panicked any, err error) {
		c, err := m.beginCall(callKey{}, false, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { panicked = recover() }()
		_, err = callBackend(ctx, c, opPoll, f)
		return nil, err
	}
	if p, _ := call(context.Background(), func() (int, error) { panic("in time") }); p == nil {
		t.Error("a panic in time was not raised")
	}
	entered, release := make(chan struct{}), make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	go func() { <-entered; cancel() }()
	if p, err := call(ctx, func() (int, error) { close(entered); <-release; panic("too late") }); err == nil || p != nil {
		t.Fatalf("err %v, panic %v; want the call to be given up", err, p)
	}
	close(release)
	eventually(t, 10*time.Second, "the panic is logged", func() bool { return log.count("too late") > 0 })
	if n, in := log.count("too late"), log.count("in time"); n != 1 || in != 0 {
		t.Errorf("logged %d times, and %d times the one in time; want 1 and 0", n, in)
	}
	if log.count("calls_test.go") != 1 {
		t.Error("the entry lacks the stack")
	}
}
