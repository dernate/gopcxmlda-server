package subscription

import (
	"context"
	"errors"
	"runtime"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// longPollCfg keeps background poll/reap scheduling far outside any test's
// Advance window, so PendingCount-based synchronization only ever
// observes the timer(s) the test itself cares about.
func longPollCfg() Config {
	return Config{ReapInterval: time.Hour, DefaultSamplingRate: time.Hour}
}

type refreshCall struct {
	result RefreshResult
	err    error
}

func callRefreshAsync(m *Manager, req RefreshRequest) <-chan refreshCall {
	ch := make(chan refreshCall, 1)
	go func() {
		res, err := m.PolledRefresh(context.Background(), req)
		ch <- refreshCall{res, err}
	}()
	return ch
}

func waitForPending(t *testing.T, fake *clocktest.Fake, n int) {
	t.Helper()
	if !fake.WaitForPending(n, patience) {
		t.Fatalf("timed out waiting for %d pending timer(s), got %d", n, fake.PendingCount())
	}
}

func awaitRefresh(t *testing.T, ch <-chan refreshCall) refreshCall {
	t.Helper()
	select {
	case call := <-ch:
		return call
	case <-time.After(patience):
		t.Fatalf("PolledRefresh did not return in time")
		return refreshCall{}
	}
}

func createOneItem(t *testing.T, m *Manager, ref backend.ItemRef, rate time.Duration, buffering bool) Handle {
	t.Helper()
	res, err := m.Create(context.Background(), CreateRequest{
		ReturnValuesOnReply: true,
		Items:               []CreateItemRequest{{Ref: ref, ClientItemHandle: "CIH1", RequestedSamplingRate: rate, EnableBuffering: buffering}},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if res.Handle == "" {
		t.Fatalf("expected a valid handle")
	}
	return res.Handle
}

func TestPolledRefresh_NoHoldTime_ReturnsImmediately(t *testing.T) {
	fake := clocktest.New(testEpoch)
	r := newFakeReader()
	ref := backend.ItemRef{ItemName: "Item1"}
	r.Set(ref, xmlda.NewInt32(1))
	m := newTestManager(r, fake, longPollCfg())
	defer shutdownManager(t, m)
	handle := createOneItem(t, m, ref, time.Hour, false)

	res, err := m.PolledRefresh(context.Background(), RefreshRequest{Handles: []Handle{handle}})
	if err != nil {
		t.Fatalf("PolledRefresh: %v", err)
	}
	if len(res.Subscriptions) != 0 {
		t.Fatalf("expected no subscriptions (nothing changed since Create), got %+v", res.Subscriptions)
	}
}

func TestPolledRefresh_HoldTime_NoChanges_WaitsFullDuration(t *testing.T) {
	fake := clocktest.New(testEpoch)
	r := newFakeReader()
	ref := backend.ItemRef{ItemName: "Item1"}
	r.Set(ref, xmlda.NewInt32(1))
	m := newTestManager(r, fake, longPollCfg())
	defer shutdownManager(t, m)
	handle := createOneItem(t, m, ref, time.Hour, false)

	before := fake.PendingCount()
	hold := fake.Now().Add(2 * time.Second)
	ch := callRefreshAsync(m, RefreshRequest{Handles: []Handle{handle}, HoldTime: &hold, WaitTime: time.Second})

	// Each of the two is waited for to its end: just before it there is no
	// answer yet.
	stillWaiting := func(when string) {
		t.Helper()
		select {
		case c := <-ch:
			t.Fatalf("returned %s: %+v", when, c)
		case <-time.After(30 * time.Millisecond):
		}
	}
	waitForPending(t, fake, before+1) // Phase 1 (hold) timer registered
	fake.Advance(2*time.Second - time.Millisecond)
	stillWaiting("before HoldTime was reached")
	fake.Advance(time.Millisecond)
	waitForPending(t, fake, before+1) // Phase 2 (wait) timer registered
	fake.Advance(time.Second - time.Millisecond)
	stillWaiting("before WaitTime was over")
	fake.Advance(time.Millisecond)

	call := awaitRefresh(t, ch)
	if call.err != nil {
		t.Fatalf("PolledRefresh: %v", call.err)
	}
	if len(call.result.Subscriptions) != 0 {
		t.Fatalf("expected no subscriptions reported, got %+v", call.result.Subscriptions)
	}
}

func TestPolledRefresh_EarlyReturnOnChangeDuringWait(t *testing.T) {
	fake := clocktest.New(testEpoch)
	r := newFakeReader()
	ref := backend.ItemRef{ItemName: "Item1"}
	r.Set(ref, xmlda.NewInt32(1))
	m := newTestManager(r, fake, longPollCfg())
	defer shutdownManager(t, m)
	handle := createOneItem(t, m, ref, time.Hour, false)

	before := fake.PendingCount()
	hold := fake.Now().Add(2 * time.Second)
	ch := callRefreshAsync(m, RefreshRequest{Handles: []Handle{handle}, HoldTime: &hold, WaitTime: 10 * time.Second})

	waitForPending(t, fake, before+1)
	fake.Advance(2 * time.Second) // hold elapses, enters wait phase
	waitForPending(t, fake, before+1)

	// Simulate an external change and manually trigger the change signal
	// (bypassing poll scheduling, which is parked far in the future by
	// longPollCfg) to isolate exactly the early-return-on-change behavior.
	r.Set(ref, xmlda.NewInt32(2))
	m.mu.RLock()
	s := m.subs[handle]
	m.mu.RUnlock()
	if changed := applyUpdate(s.items[0], backend.ItemSample{Value: xmlda.NewInt32(2), Quality: xmlda.NewGoodQuality()}, xmlda.ErrorCode{}, "", m.cfg.MaxBufferedSamplesPerItem, nil); changed {
		s.notifyChanged()
	}

	call := awaitRefresh(t, ch)
	if call.err != nil {
		t.Fatalf("PolledRefresh: %v", call.err)
	}
	if len(call.result.Subscriptions) != 1 || len(call.result.Subscriptions[0].Items) != 1 {
		t.Fatalf("expected exactly one changed item, got %+v", call.result.Subscriptions)
	}
	i32, err := call.result.Subscriptions[0].Items[0].Sample.Value.Int32()
	if err != nil || i32 != 2 {
		t.Fatalf("got (%d, %v), want (2, nil)", i32, err)
	}
	// The 10s WaitTime must NOT have been fully consumed — confirm by
	// checking the clock only advanced by the 2s hold, not 12s.
	if got := fake.Now(); !got.Equal(testEpoch.Add(2 * time.Second)) {
		t.Fatalf("got clock at %v, want %v (early return must not itself advance time)", got, testEpoch.Add(2*time.Second))
	}
}

func TestPolledRefresh_ChangeDuringHold_ReturnsFastAfterHoldElapses(t *testing.T) {
	// A change during the HOLD phase must not cause an early return
	// before HoldTime itself — but once HoldTime elapses, the manager
	// must not needlessly wait out the full WaitTime on top, since data
	// is already available (see refresh.go's hasPendingChanges check).
	fake := clocktest.New(testEpoch)
	r := newFakeReader()
	ref := backend.ItemRef{ItemName: "Item1"}
	r.Set(ref, xmlda.NewInt32(1))
	m := newTestManager(r, fake, longPollCfg())
	defer shutdownManager(t, m)
	handle := createOneItem(t, m, ref, time.Hour, false)

	before := fake.PendingCount()
	hold := fake.Now().Add(2 * time.Second)
	ch := callRefreshAsync(m, RefreshRequest{Handles: []Handle{handle}, HoldTime: &hold, WaitTime: 10 * time.Second})
	waitForPending(t, fake, before+1)

	// Change happens mid-hold.
	m.mu.RLock()
	s := m.subs[handle]
	m.mu.RUnlock()
	applyUpdate(s.items[0], backend.ItemSample{Value: xmlda.NewInt32(2), Quality: xmlda.NewGoodQuality()}, xmlda.ErrorCode{}, "", m.cfg.MaxBufferedSamplesPerItem, nil)

	select {
	case <-ch:
		t.Fatalf("PolledRefresh must not return before HoldTime elapses, even if a change already occurred")
	case <-time.After(20 * time.Millisecond):
	}

	fake.Advance(2 * time.Second) // hold elapses; data already pending, phase 2 must be skipped

	call := awaitRefresh(t, ch)
	if call.err != nil {
		t.Fatalf("PolledRefresh: %v", call.err)
	}
	if len(call.result.Subscriptions) != 1 {
		t.Fatalf("expected the mid-hold change to be reported, got %+v", call.result.Subscriptions)
	}
	// Confirm phase 2's 10s WaitTime was skipped entirely: clock only at +2s.
	if got := fake.Now(); !got.Equal(testEpoch.Add(2 * time.Second)) {
		t.Fatalf("got clock at %v, want %v (phase 2 must have been skipped)", got, testEpoch.Add(2*time.Second))
	}
}

func TestPolledRefresh_ReturnAllItems_IgnoresWaitTime(t *testing.T) {
	fake := clocktest.New(testEpoch)
	r := newFakeReader()
	ref := backend.ItemRef{ItemName: "Item1"}
	r.Set(ref, xmlda.NewInt32(1))
	m := newTestManager(r, fake, longPollCfg())
	defer shutdownManager(t, m)
	handle := createOneItem(t, m, ref, time.Hour, false)

	before := fake.PendingCount()
	hold := fake.Now().Add(2 * time.Second)
	ch := callRefreshAsync(m, RefreshRequest{Handles: []Handle{handle}, HoldTime: &hold, WaitTime: 10 * time.Second, ReturnAllItems: true})
	waitForPending(t, fake, before+1)
	fake.Advance(2 * time.Second) // ReturnAllItems: WaitTime must be ignored entirely

	call := awaitRefresh(t, ch)
	if call.err != nil {
		t.Fatalf("PolledRefresh: %v", call.err)
	}
	if len(call.result.Subscriptions) != 1 || len(call.result.Subscriptions[0].Items) != 1 {
		t.Fatalf("expected a full snapshot of the one subscribed item, got %+v", call.result.Subscriptions)
	}
	if got := fake.Now(); !got.Equal(testEpoch.Add(2 * time.Second)) {
		t.Fatalf("got clock at %v, want %v (WaitTime must be ignored under ReturnAllItems)", got, testEpoch.Add(2*time.Second))
	}
}

func TestPolledRefresh_Buffering_CapturesMultipleChanges(t *testing.T) {
	fake := clocktest.New(testEpoch)
	r := newFakeReader()
	ref := backend.ItemRef{ItemName: "Item1"}
	r.Set(ref, xmlda.NewInt32(1))
	m := newTestManager(r, fake, Config{ReapInterval: time.Hour})
	defer shutdownManager(t, m)
	handle := createOneItem(t, m, ref, time.Second, true) // EnableBuffering=true

	// Each Advance(1s) synchronously triggers exactly one poll cycle
	// (AfterFunc callbacks run inline within Advance — see poll.go).
	r.Set(ref, xmlda.NewInt32(2))
	fake.Advance(time.Second)
	r.Set(ref, xmlda.NewInt32(3))
	fake.Advance(time.Second)

	res, err := m.PolledRefresh(context.Background(), RefreshRequest{Handles: []Handle{handle}})
	if err != nil {
		t.Fatalf("PolledRefresh: %v", err)
	}
	if len(res.Subscriptions) != 1 {
		t.Fatalf("expected one subscription reported, got %+v", res.Subscriptions)
	}
	items := res.Subscriptions[0].Items
	if len(items) != 2 {
		t.Fatalf("expected both buffered changes (2 and 3), got %d items: %+v", len(items), items)
	}
	v1, _ := items[0].Sample.Value.Int32()
	v2, _ := items[1].Sample.Value.Int32()
	if v1 != 2 || v2 != 3 {
		t.Fatalf("got values %d, %d, want 2, 3 (chronological order)", v1, v2)
	}
}

func TestPolledRefresh_NoBuffering_KeepsOnlyLatest(t *testing.T) {
	fake := clocktest.New(testEpoch)
	r := newFakeReader()
	ref := backend.ItemRef{ItemName: "Item1"}
	r.Set(ref, xmlda.NewInt32(1))
	m := newTestManager(r, fake, Config{ReapInterval: time.Hour})
	defer shutdownManager(t, m)
	handle := createOneItem(t, m, ref, time.Second, false) // EnableBuffering=false

	r.Set(ref, xmlda.NewInt32(2))
	fake.Advance(time.Second)
	r.Set(ref, xmlda.NewInt32(3))
	fake.Advance(time.Second)

	res, err := m.PolledRefresh(context.Background(), RefreshRequest{Handles: []Handle{handle}})
	if err != nil {
		t.Fatalf("PolledRefresh: %v", err)
	}
	items := res.Subscriptions[0].Items
	if len(items) != 1 {
		t.Fatalf("expected only the latest value without buffering, got %d items: %+v", len(items), items)
	}
	v, _ := items[0].Sample.Value.Int32()
	if v != 3 {
		t.Fatalf("got %d, want 3 (latest)", v)
	}
}

func TestPolledRefresh_BufferOverflow_SetsDataBufferOverflow(t *testing.T) {
	fake := clocktest.New(testEpoch)
	r := newFakeReader()
	ref := backend.ItemRef{ItemName: "Item1"}
	r.Set(ref, xmlda.NewInt32(0))
	m := newTestManager(r, fake, Config{ReapInterval: time.Hour, MaxBufferedSamplesPerItem: 3})
	defer shutdownManager(t, m)
	handle := createOneItem(t, m, ref, time.Second, true)

	for i := 1; i <= 5; i++ {
		r.Set(ref, xmlda.NewInt32(int32(i)))
		fake.Advance(time.Second)
	}

	res, err := m.PolledRefresh(context.Background(), RefreshRequest{Handles: []Handle{handle}})
	if err != nil {
		t.Fatalf("PolledRefresh: %v", err)
	}
	if !res.DataBufferOverflow {
		t.Fatalf("expected DataBufferOverflow=true after exceeding MaxBufferedSamplesPerItem")
	}
	items := res.Subscriptions[0].Items
	if len(items) != 3 {
		t.Fatalf("got %d buffered items, want 3 (bounded)", len(items))
	}
	// Oldest purged first; the Latest Changed Value must survive.
	last, _ := items[len(items)-1].Sample.Value.Int32()
	if last != 5 {
		t.Fatalf("got latest=%d, want 5 (LCV must always survive overflow)", last)
	}
}

func TestPolledRefresh_MultipleHandlesInOneCall(t *testing.T) {
	fake := clocktest.New(testEpoch)
	r := newFakeReader()
	ref1 := backend.ItemRef{ItemName: "Item1"}
	ref2 := backend.ItemRef{ItemName: "Item2"}
	r.Set(ref1, xmlda.NewInt32(1))
	r.Set(ref2, xmlda.NewInt32(2))
	m := newTestManager(r, fake, Config{ReapInterval: time.Hour})
	defer shutdownManager(t, m)
	h1 := createOneItem(t, m, ref1, time.Second, true)
	h2 := createOneItem(t, m, ref2, time.Second, true)

	r.Set(ref1, xmlda.NewInt32(10))
	r.Set(ref2, xmlda.NewInt32(20))
	fake.Advance(time.Second)

	res, err := m.PolledRefresh(context.Background(), RefreshRequest{Handles: []Handle{h1, h2}})
	if err != nil {
		t.Fatalf("PolledRefresh: %v", err)
	}
	if len(res.Subscriptions) != 2 {
		t.Fatalf("got %d subscriptions, want 2", len(res.Subscriptions))
	}
	byHandle := map[Handle]RefreshSubscriptionResult{}
	for _, s := range res.Subscriptions {
		byHandle[s.Handle] = s
	}
	v1, _ := byHandle[h1].Items[0].Sample.Value.Int32()
	v2, _ := byHandle[h2].Items[0].Sample.Value.Int32()
	if v1 != 10 || v2 != 20 {
		t.Fatalf("got v1=%d v2=%d, want 10, 20", v1, v2)
	}
}

func TestPolledRefresh_InvalidHandleMixedWithValid(t *testing.T) {
	fake := clocktest.New(testEpoch)
	r := newFakeReader()
	ref := backend.ItemRef{ItemName: "Item1"}
	r.Set(ref, xmlda.NewInt32(1))
	m := newTestManager(r, fake, longPollCfg())
	defer shutdownManager(t, m)
	handle := createOneItem(t, m, ref, time.Hour, false)

	res, err := m.PolledRefresh(context.Background(), RefreshRequest{Handles: []Handle{handle, "bogus"}})
	if err != nil {
		t.Fatalf("PolledRefresh: %v", err)
	}
	if len(res.InvalidHandles) != 1 || res.InvalidHandles[0] != "bogus" {
		t.Fatalf("got %v, want [bogus]", res.InvalidHandles)
	}
}

func TestPolledRefresh_AllInvalidHandles_ErrNoSubscription(t *testing.T) {
	fake := clocktest.New(testEpoch)
	m := newTestManager(newFakeReader(), fake, longPollCfg())
	defer shutdownManager(t, m)

	_, err := m.PolledRefresh(context.Background(), RefreshRequest{Handles: []Handle{"bogus1", "bogus2"}})
	if !errors.Is(err, ErrNoSubscription) {
		t.Fatalf("got %v, want ErrNoSubscription", err)
	}
}

func TestPolledRefresh_EmptyHandleList_ErrNoSubscription(t *testing.T) {
	fake := clocktest.New(testEpoch)
	m := newTestManager(newFakeReader(), fake, longPollCfg())
	defer shutdownManager(t, m)

	_, err := m.PolledRefresh(context.Background(), RefreshRequest{})
	if !errors.Is(err, ErrNoSubscription) {
		t.Fatalf("got %v, want ErrNoSubscription", err)
	}
}

func TestPolledRefresh_OverlappingCalls_EBusy(t *testing.T) {
	fake := clocktest.New(testEpoch)
	r := newFakeReader()
	ref := backend.ItemRef{ItemName: "Item1"}
	r.Set(ref, xmlda.NewInt32(1))
	m := newTestManager(r, fake, longPollCfg())
	defer shutdownManager(t, m)
	handle := createOneItem(t, m, ref, time.Hour, false)

	before := fake.PendingCount()
	hold := fake.Now().Add(time.Hour)
	ch1 := callRefreshAsync(m, RefreshRequest{Handles: []Handle{handle}, HoldTime: &hold, WaitTime: time.Second})
	waitForPending(t, fake, before+1) // first call now holds the busy flag

	_, err := m.PolledRefresh(context.Background(), RefreshRequest{Handles: []Handle{handle}})
	if !errors.Is(err, ErrBusy) {
		t.Fatalf("got %v, want ErrBusy", err)
	}

	// Clean up: cancel to unblock the first call before returning.
	m.Cancel(handle)
	awaitRefresh(t, ch1)
}

func TestPolledRefresh_DisjointHandles_NoFalseBusy(t *testing.T) {
	fake := clocktest.New(testEpoch)
	r := newFakeReader()
	ref1 := backend.ItemRef{ItemName: "Item1"}
	ref2 := backend.ItemRef{ItemName: "Item2"}
	r.Set(ref1, xmlda.NewInt32(1))
	r.Set(ref2, xmlda.NewInt32(2))
	m := newTestManager(r, fake, longPollCfg())
	defer shutdownManager(t, m)
	h1 := createOneItem(t, m, ref1, time.Hour, false)
	h2 := createOneItem(t, m, ref2, time.Hour, false)

	before := fake.PendingCount()
	hold := fake.Now().Add(time.Hour)
	ch1 := callRefreshAsync(m, RefreshRequest{Handles: []Handle{h1}, HoldTime: &hold, WaitTime: time.Second})
	waitForPending(t, fake, before+1)

	// h2 is disjoint from h1's in-flight call — must NOT report E_BUSY.
	res, err := m.PolledRefresh(context.Background(), RefreshRequest{Handles: []Handle{h2}})
	if err != nil {
		t.Fatalf("expected no error for a disjoint handle, got %v", err)
	}
	_ = res

	m.Cancel(h1)
	awaitRefresh(t, ch1)
}

// TestPolledRefresh_DuplicateHandleInOneRequest_NoSelfBusy is a regression
// test: a single ServerSubHandle listed twice in the same request's Handles
// used to make the busy-flag acquisition loop CAS against the flag it had
// just set on the handle's first occurrence, self-triggering ErrBusy even
// though no other call is concurrently touching the subscription at all.
func TestPolledRefresh_DuplicateHandleInOneRequest_NoSelfBusy(t *testing.T) {
	fake := clocktest.New(testEpoch)
	r := newFakeReader()
	ref := backend.ItemRef{ItemName: "Item1"}
	r.Set(ref, xmlda.NewInt32(1))
	m := newTestManager(r, fake, longPollCfg())
	defer shutdownManager(t, m)
	handle := createOneItem(t, m, ref, time.Hour, false)

	res, err := m.PolledRefresh(context.Background(), RefreshRequest{Handles: []Handle{handle, handle}})
	if err != nil {
		t.Fatalf("PolledRefresh with a duplicated handle: got %v, want nil (not a real conflict)", err)
	}
	// A duplicated handle must also not produce a duplicated subscription
	// entry in the result.
	if len(res.Subscriptions) > 1 {
		t.Fatalf("expected at most one subscription entry for a deduplicated handle, got %d: %+v", len(res.Subscriptions), res.Subscriptions)
	}

	// The subscription must remain usable afterward (busy flag correctly
	// released exactly once, not left stuck acquired).
	if _, err := m.PolledRefresh(context.Background(), RefreshRequest{Handles: []Handle{handle}}); err != nil {
		t.Fatalf("expected the subscription to remain usable after a deduplicated call, got %v", err)
	}
}

func TestPolledRefresh_CancelMidHold_UnblocksImmediately(t *testing.T) {
	fake := clocktest.New(testEpoch)
	r := newFakeReader()
	ref := backend.ItemRef{ItemName: "Item1"}
	r.Set(ref, xmlda.NewInt32(1))
	m := newTestManager(r, fake, longPollCfg())
	defer shutdownManager(t, m)
	handle := createOneItem(t, m, ref, time.Hour, false)

	before := fake.PendingCount()
	hold := fake.Now().Add(time.Hour) // very long hold — must NOT need to elapse
	ch := callRefreshAsync(m, RefreshRequest{Handles: []Handle{handle}, HoldTime: &hold, WaitTime: time.Second})
	waitForPending(t, fake, before+1)

	m.Cancel(handle)

	call := awaitRefresh(t, ch)
	if call.err != nil {
		t.Fatalf("PolledRefresh: %v", call.err)
	}
	if len(call.result.Subscriptions) != 0 {
		t.Fatalf("expected the cancelled subscription to be omitted, got %+v", call.result.Subscriptions)
	}
}

func TestPolledRefresh_ShutdownMidHold_UnblocksImmediately(t *testing.T) {
	fake := clocktest.New(testEpoch)
	r := newFakeReader()
	ref := backend.ItemRef{ItemName: "Item1"}
	r.Set(ref, xmlda.NewInt32(1))
	m := newTestManager(r, fake, longPollCfg())
	handle := createOneItem(t, m, ref, time.Hour, false)

	before := fake.PendingCount()
	hold := fake.Now().Add(time.Hour)
	ch := callRefreshAsync(m, RefreshRequest{Handles: []Handle{handle}, HoldTime: &hold, WaitTime: time.Second})
	waitForPending(t, fake, before+1)

	shutdownDone := make(chan error, 1)
	go func() { shutdownDone <- m.Shutdown(context.Background()) }()

	awaitRefresh(t, ch)

	select {
	case err := <-shutdownDone:
		if err != nil {
			t.Fatalf("Shutdown: %v", err)
		}
	case <-time.After(patience):
		t.Fatalf("Shutdown did not complete promptly after mid-hold cancellation")
	}
}

func TestPolledRefresh_RequestContextCancellation(t *testing.T) {
	fake := clocktest.New(testEpoch)
	r := newFakeReader()
	ref := backend.ItemRef{ItemName: "Item1"}
	r.Set(ref, xmlda.NewInt32(1))
	m := newTestManager(r, fake, longPollCfg())
	defer shutdownManager(t, m)
	handle := createOneItem(t, m, ref, time.Hour, false)

	ctx, cancel := context.WithCancel(context.Background())
	before := fake.PendingCount()
	hold := fake.Now().Add(time.Hour)

	ch := make(chan refreshCall, 1)
	go func() {
		res, err := m.PolledRefresh(ctx, RefreshRequest{Handles: []Handle{handle}, HoldTime: &hold, WaitTime: time.Second})
		ch <- refreshCall{res, err}
	}()
	waitForPending(t, fake, before+1)

	cancel()

	call := awaitRefresh(t, ch)
	if call.err == nil {
		t.Fatalf("expected an error after request context cancellation")
	}
}

// --- fan-in must not cost a goroutine per handle in the common case ---

// TestFanIn_SingleChannelSpawnsNoGoroutine pins the fast path. These
// goroutines are per handle per in-flight call, which is the one place in
// this server where a client's request size multiplies against its
// request concurrency — and one handle is by far the most common shape of
// a real SubscriptionPolledRefresh.
func TestFanIn_SingleChannelSpawnsNoGoroutine(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	ch := make(chan struct{})
	before := runtime.NumGoroutine()
	out := fanIn(ctx, []<-chan struct{}{ch})
	if got := runtime.NumGoroutine(); got > before {
		t.Errorf("goroutines went from %d to %d for a single channel", before, got)
	}
	// It must still behave like a fan-in of one.
	close(ch)
	select {
	case <-out:
	case <-time.After(patience):
		t.Error("the single-channel fan-in never fired")
	}
}

// TestFanIn_MultipleChannelsStillFanIn pins that the fast path did not
// break the general case: any of the channels firing must close the
// output, and every spawned goroutine must exit with the call.
func TestFanIn_MultipleChannelsStillFanIn(t *testing.T) {
	for _, fireIdx := range []int{0, 1, 2} {
		ctx, cancel := context.WithCancel(context.Background())
		chans := make([]chan struct{}, 3)
		in := make([]<-chan struct{}, 3)
		for i := range chans {
			chans[i] = make(chan struct{})
			in[i] = chans[i]
		}
		out := fanIn(ctx, in)
		close(chans[fireIdx])
		select {
		case <-out:
		case <-time.After(patience):
			t.Errorf("firing channel %d did not close the fan-in", fireIdx)
		}
		cancel()
	}
}

// TestPolledRefresh_CancelledMidHoldReportsInvalidHandle pins the second
// half of H3: a subscription cancelled while this very call was blocked
// used to be dropped from the result entirely — neither in RItemList nor
// in InvalidServerSubHandles — which a client reads as "no changes"
// rather than "your subscription is gone".
func TestPolledRefresh_CancelledMidHoldReportsInvalidHandle(t *testing.T) {
	m := NewManager(
		backend.Backend{Status: fixStatus{}, Reader: fixReader{}}, nil, nil, nil,
		Config{ReapInterval: time.Hour, DefaultSamplingRate: time.Hour})
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })

	res, err := m.Create(context.Background(), CreateRequest{
		ReturnValuesOnReply: true,
		Items:               []CreateItemRequest{{Ref: backend.ItemRef{ItemName: "A"}}},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	go func() {
		time.Sleep(50 * time.Millisecond)
		m.Cancel(res.Handle)
	}()

	hold := time.Now().Add(2 * time.Second)
	rr, err := m.PolledRefresh(context.Background(), RefreshRequest{
		Handles: []Handle{res.Handle}, HoldTime: &hold, ReturnAllItems: true,
	})
	if err != nil {
		t.Fatalf("PolledRefresh: %v", err)
	}
	if len(rr.InvalidHandles) != 1 || rr.InvalidHandles[0] != res.Handle {
		t.Fatalf("got InvalidHandles %v, want the cancelled handle reported there", rr.InvalidHandles)
	}
}

// --- ReturnAllItems includes buffered values ---

// TestPolledRefresh_ReturnAllItemsIncludesBufferedValues pins the fix for
// the ReturnAllItems branch having discarded the buffer instead of
// sending it. §3.6.1 is explicit: "the server will wait the HoldTime but
// then return with all current values (and any buffered values if
// EnableBuffering)". Before the fix a single ReturnAllItems poll silently
// threw away everything EnableBuffering had collected.
func TestPolledRefresh_ReturnAllItemsIncludesBufferedValues(t *testing.T) {
	m := NewManager(
		backend.Backend{Status: fixStatus{}, Reader: fixReader{}}, nil, nil, nil,
		Config{ReapInterval: time.Hour, DefaultSamplingRate: time.Hour})
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })

	res, err := m.Create(context.Background(), CreateRequest{
		ReturnValuesOnReply: true,
		Items: []CreateItemRequest{{
			Ref: backend.ItemRef{ItemName: "A"}, ClientItemHandle: "h", EnableBuffering: true,
		}},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	// Record three distinct changes into the item's buffer.
	m.mu.RLock()
	s := m.subs[res.Handle]
	m.mu.RUnlock()
	it := s.items[0]
	for _, v := range []int32{10, 20, 30} {
		applyUpdate(it, backend.ItemSample{Value: xmlda.NewInt32(v), Quality: xmlda.NewGoodQuality()},
			xmlda.ErrorCode{}, "", 100, nil)
	}

	rr, err := m.PolledRefresh(context.Background(), RefreshRequest{
		Handles: []Handle{res.Handle}, ReturnAllItems: true,
	})
	if err != nil {
		t.Fatalf("PolledRefresh: %v", err)
	}
	if len(rr.Subscriptions) != 1 {
		t.Fatalf("got %d subscription results, want 1", len(rr.Subscriptions))
	}
	items := rr.Subscriptions[0].Items
	// The newest buffered entry is the current value: §2.5.5's table (p. 20,
	// ReturnAllItems with buffering) lists it once, "5, t4" at t4 and
	// "10, t9; 5, t10" at t10.
	if len(items) != 3 {
		t.Fatalf("got %d entries, want the 3 buffered values, the last of which is the current one: %+v", len(items), items)
	}
	want := []int32{10, 20, 30}
	for i, w := range want {
		if !items[i].HaveSample {
			t.Fatalf("entry %d carries no sample", i)
		}
		got, err := items[i].Sample.Value.Int32()
		if err != nil || got != w {
			t.Fatalf("entry %d: got %v (err %v), want %d", i, got, err, w)
		}
	}
	// The buffer is drained afterwards, so a second poll does not repeat.
	rr2, err := m.PolledRefresh(context.Background(), RefreshRequest{
		Handles: []Handle{res.Handle}, ReturnAllItems: true,
	})
	if err != nil {
		t.Fatalf("second PolledRefresh: %v", err)
	}
	if n := len(rr2.Subscriptions[0].Items); n != 1 {
		t.Fatalf("second poll returned %d entries, want only the current value", n)
	}
}

// TestPolledRefresh_CancelOneOfSeveral pins §3.7.1 (p. 67): "If the
// subscription was part of a SubscriptionPolledRefresh which specified
// multiple subscriptions, then only the specified subscription will be
// cancelled and any others still active will continue to be processed. If
// [it] was the last subscription still active, then the
// SubscriptionPolledRefresh will return immediately. In all cases, the
// server will identify the invalid (canceled) ServerSubHandles." Any one
// cancellation used to end the whole call, before HoldTime.
func TestPolledRefresh_CancelOneOfSeveral(t *testing.T) {
	const hold, wait = 30 * time.Second, 10 * time.Second
	setup := func(t *testing.T) (*clocktest.Fake, *Manager, []Handle, <-chan refreshCall) {
		fake := clocktest.New(testEpoch)
		r := newFakeReader()
		ref := backend.ItemRef{ItemName: "Item1"}
		r.Set(ref, xmlda.NewInt32(1))
		m := newTestManager(r, fake, longPollCfg())
		t.Cleanup(func() { shutdownManager(t, m) })
		handles := make([]Handle, 3)
		for i := range handles {
			handles[i] = createOneItem(t, m, ref, time.Hour, false)
		}
		before := fake.PendingCount()
		at := fake.Now().Add(hold)
		ch := callRefreshAsync(m, RefreshRequest{Handles: handles, HoldTime: &at, WaitTime: wait})
		waitForPending(t, fake, before+1)
		return fake, m, handles, ch
	}
	stillWaiting := func(t *testing.T, ch <-chan refreshCall, when string) {
		t.Helper()
		select {
		case c := <-ch:
			t.Fatalf("the refresh returned %s: %+v", when, c)
		case <-time.After(30 * time.Millisecond):
		}
	}

	t.Run("the others are held and waited for", func(t *testing.T) {
		fake, m, handles, ch := setup(t)
		m.Cancel(handles[1])
		stillWaiting(t, ch, "on a cancellation during HoldTime although two subscriptions are active")
		before := fake.PendingCount()
		fake.Advance(hold)
		waitForPending(t, fake, before) // the hold timer fired, the wait timer replaced it
		m.Cancel(handles[0])
		stillWaiting(t, ch, "on a cancellation during WaitTime although one subscription is active")

		m.mu.RLock()
		s := m.subs[handles[2]]
		m.mu.RUnlock()
		applyUpdate(s.items[0], backend.ItemSample{Value: xmlda.NewInt32(2), Quality: xmlda.NewGoodQuality()}, xmlda.ErrorCode{}, "", 100, nil)
		s.notifyChanged()
		c := awaitRefresh(t, ch)
		if c.err != nil || len(c.result.Subscriptions) != 1 || c.result.Subscriptions[0].Handle != handles[2] {
			t.Errorf("got %+v (err %v), want the remaining subscription's change", c.result, c.err)
		}
		if got := c.result.InvalidHandles; len(got) != 2 || got[0] != handles[0] || got[1] != handles[1] {
			t.Errorf("InvalidHandles = %v, want the two cancelled ones", got)
		}
	})
	t.Run("the last one ends it", func(t *testing.T) {
		_, m, handles, ch := setup(t)
		for _, h := range handles {
			m.Cancel(h)
		}
		if c := awaitRefresh(t, ch); c.err != nil || len(c.result.InvalidHandles) != 3 {
			t.Errorf("got %+v (err %v), want all three handles invalid", c.result, c.err)
		}
	})
}

// TestPolledRefresh_LateSignalDoesNotEndTheWait: a change is stored first and
// signalled afterwards, so the refresh before this one may have delivered it
// by then. The signal ended the wait with an empty reply, but a server waits
// "the specified number of milliseconds after HoldTime before returning if
// there are no changes to report" (§3.6.1, p.62).
func TestPolledRefresh_LateSignalDoesNotEndTheWait(t *testing.T) {
	for _, n := range []int{1, 3} { // subscriptions; a single one waits differently
		fake, r, ref := clocktest.New(testEpoch), newFakeReader(), backend.ItemRef{ItemName: "Item1"}
		r.Set(ref, xmlda.NewInt32(1))
		m := newTestManager(r, fake, longPollCfg())
		handles := make([]Handle, n)
		for i := range handles {
			handles[i] = createOneItem(t, m, ref, time.Hour, false)
		}
		m.mu.RLock()
		s := m.subs[handles[n-1]]
		m.mu.RUnlock()

		before, hold := fake.PendingCount(), testEpoch.Add(time.Second)
		ch := callRefreshAsync(m, RefreshRequest{Handles: handles, HoldTime: &hold, WaitTime: 10 * time.Second})
		waitForPending(t, fake, before+1) // HoldTime
		fake.Advance(time.Second)
		waitForPending(t, fake, before+1) // WaitTime
		stillWaiting := func(when string) {
			t.Helper()
			select {
			case c := <-ch:
				t.Fatalf("%d subscriptions: returned %s: %+v", n, when, c)
			case <-time.After(30 * time.Millisecond):
			}
		}
		for range 3 {
			s.notifyChanged()
			stillWaiting("at a signal without a change")
		}
		fake.Advance(9 * time.Second)
		stillWaiting("before WaitTime was over")
		if n == 1 { // a change still ends it
			applyUpdate(s.items[0], backend.ItemSample{Value: xmlda.NewInt32(2), Quality: xmlda.NewGoodQuality()}, xmlda.ErrorCode{}, "", 100, nil)
			s.notifyChanged()
		} else { // and so does WaitTime, which did not start anew
			fake.Advance(time.Second)
		}
		c := awaitRefresh(t, ch)
		if c.err != nil || (len(c.result.Subscriptions) == 1) != (n == 1) {
			t.Errorf("%d subscriptions: got %+v, %v", n, c.result, c.err)
		}
		shutdownManager(t, m)
	}
}
