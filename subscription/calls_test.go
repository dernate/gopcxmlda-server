package subscription

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestCallGate_ProbesWithGrowingIntervals pins the two properties the gate
// exists for: abandoned calls do not pile up without limit, and it never
// closes for good.
func TestCallGate_ProbesWithGrowingIntervals(t *testing.T) {
	g := &callGate{limit: 2, base: time.Second}
	now := testEpoch
	for range 3 { // concurrent calls admitted below the limit, all abandoned
		if probe, err := g.admit(now); err != nil || probe {
			t.Fatalf("below the limit: probe=%v err=%v", probe, err)
		}
	}
	for range 3 {
		g.abandoned(now, false)
	}

	for _, wait := range []time.Duration{1, 2, 4, 8, 16, 32, 32} {
		wait *= time.Second
		if _, err := g.admit(now.Add(wait - 1)); !errors.Is(err, errCallRefused) || errors.Is(err, errGateContended) {
			t.Fatalf("admitted a call %v after the last abandoned one, want a wait of %v (err %v)", wait-1, wait, err)
		}
		now = now.Add(wait)
		probe, err := g.admit(now)
		if err != nil || !probe {
			t.Fatalf("after %v: probe=%v err=%v, want a probe", wait, probe, err)
		}
		if _, err := g.admit(now); !errors.Is(err, errGateContended) {
			t.Fatalf("a second call was admitted next to the probe (err %v)", err)
		}
		g.abandoned(now, probe)
	}

	// A probe that succeeds re-opens the gate for the next one at once,
	// although the stuck calls are still there.
	now = now.Add(32 * time.Second)
	for range 3 {
		probe, err := g.admit(now)
		if err != nil {
			t.Fatalf("after a successful probe: %v", err)
		}
		g.returned(probe)
	}

	// And stuck calls that return restore normal admission.
	for range 10 {
		g.released()
	}
	if probe, err := g.admit(now); err != nil || probe || g.stuck != 0 {
		t.Errorf("after all calls returned: probe=%v err=%v stuck=%d", probe, err, g.stuck)
	}
}

// goCall is a Config.CallBackend that stops waiting when ctx is done.
func goCall(ctx context.Context, _ string, call func() error) error {
	done := make(chan error, 1)
	go func() { done <- call() }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// TestShutdown_WaitsForAbandonedCall: giving up on a call must not hide it
// from Wait, which promises that every background goroutine has exited.
func TestShutdown_WaitsForAbandonedCall(t *testing.T) {
	r := &blockingReader{fakeReader: newFakeReader(), started: make(chan struct{}, 1), release: make(chan struct{})}
	ref := backend.ItemRef{ItemName: "Item1"}
	r.Set(ref, xmlda.NewInt32(1))
	m := NewManager(backend.Backend{Reader: r}, nil, nil, nil, Config{
		ReapInterval: time.Hour, CallBackend: goCall, BackendTimeout: 20 * time.Millisecond,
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
		res, _ := m.Create(context.Background(), CreateRequest{Items: []CreateItemRequest{{Ref: ref}}})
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

// TestPendingCall_GivenUpBeforeItStarted covers the order a loaded machine
// can produce: the caller stops waiting before the call's goroutine has run
// at all. The backend must then not be entered, and the WaitGroup slot be
// returned exactly once.
func TestPendingCall_GivenUpBeforeItStarted(t *testing.T) {
	m := newTestManager(newFakeReader(), clocktest.New(testEpoch), Config{ReapInterval: time.Hour})
	gate := &callGate{limit: 1, base: time.Second}
	late := make(chan func() error, 1)
	m.cfg.CallBackend = func(_ context.Context, _ string, call func() error) error {
		late <- call
		return context.DeadlineExceeded
	}
	entered := false
	_, err := callBackend(context.Background(), m, opPoll, func() (int, error) { entered = true; return 1, nil }, gate)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want the caller's deadline", err)
	}
	if err := (<-late)(); err == nil || entered {
		t.Errorf("the backend was entered (%v) for a call nobody waits for", entered)
	}
	if gate.stuck != 0 {
		t.Errorf("a call that never started counts as stuck")
	}
	shutdownManager(t, m) // panics or hangs if the slot is not balanced
}
