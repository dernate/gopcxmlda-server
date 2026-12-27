package subscription

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/internal/repeated"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

func TestPush_ChangeEventUpdatesSubscription(t *testing.T) {
	fake := clocktest.New(testEpoch)
	pr := newPushReader()
	ref := backend.ItemRef{ItemName: "Item1"}
	pr.Set(ref, xmlda.NewInt32(1))
	m := newTestManager(pr, fake, Config{ReapInterval: time.Hour})
	defer shutdownManager(t, m)

	res, err := m.Create(context.Background(), CreateRequest{
		ReturnValuesOnReply: true,
		Items:               []CreateItemRequest{{Ref: ref, ClientItemHandle: "CIH1", EnableBuffering: true}},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	pr.Push(backend.ChangeEvent{Ref: ref, Sample: backend.ItemSample{Value: xmlda.NewInt32(99), Quality: xmlda.NewGoodQuality()}})

	// The drain goroutine processes the pushed event concurrently — this
	// is real-time synchronization with push mode's one documented
	// always-alive goroutine (ADR-008), not a simulation of protocol
	// timing, which is why it's a short bounded poll rather than a fixed
	// sleep.
	deadline := time.Now().Add(2 * time.Second)
	for {
		res2, err := m.PolledRefresh(context.Background(), RefreshRequest{Handles: []Handle{res.Handle}})
		if err != nil {
			t.Fatalf("PolledRefresh: %v", err)
		}
		if len(res2.Subscriptions) > 0 {
			v, err := res2.Subscriptions[0].Items[0].Sample.Value.Int32()
			if err != nil || v != 99 {
				t.Fatalf("got (%d, %v), want (99, nil)", v, err)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for the pushed change to be reflected")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestPush_FallsBackToPollOnWatchItemsError(t *testing.T) {
	fake := clocktest.New(testEpoch)
	fr := &failingWatchReader{fakeReader: newFakeReader()}
	ref := backend.ItemRef{ItemName: "Item1"}
	fr.Set(ref, xmlda.NewInt32(1))
	m := newTestManager(fr, fake, Config{ReapInterval: time.Hour, DefaultSamplingRate: time.Second})
	defer shutdownManager(t, m)

	res, err := m.Create(context.Background(), CreateRequest{
		ReturnValuesOnReply: true,
		Items:               []CreateItemRequest{{Ref: ref, ClientItemHandle: "CIH1", EnableBuffering: true}},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	fr.Set(ref, xmlda.NewInt32(2))
	fake.Advance(time.Second) // poll-mode fallback should pick this up

	res2, err := m.PolledRefresh(context.Background(), RefreshRequest{Handles: []Handle{res.Handle}})
	if err != nil {
		t.Fatalf("PolledRefresh: %v", err)
	}
	if len(res2.Subscriptions) != 1 {
		t.Fatalf("expected the poll-mode fallback to have picked up the change, got %+v", res2.Subscriptions)
	}
}

// TestPush_DuplicateItemRef_BothClientHandlesUpdated reproduces
// subscribing the same backend.ItemRef twice under two different
// ClientItemHandles in one push-mode Create call — legal, nothing in
// Create rejects it. Before this was fixed, startPush's byRef map kept
// only the last itemState registered for a given ItemRef, so the other
// duplicate never received another update for the subscription's whole
// lifetime, frozen at its Create-time value with no error surfaced.
func TestPush_DuplicateItemRef_BothClientHandlesUpdated(t *testing.T) {
	fake := clocktest.New(testEpoch)
	pr := newPushReader()
	ref := backend.ItemRef{ItemName: "Item1"}
	pr.Set(ref, xmlda.NewInt32(1))
	m := newTestManager(pr, fake, Config{ReapInterval: time.Hour})
	defer shutdownManager(t, m)

	res, err := m.Create(context.Background(), CreateRequest{
		ReturnValuesOnReply: true,
		Items: []CreateItemRequest{
			{Ref: ref, ClientItemHandle: "CIH-A", EnableBuffering: true},
			{Ref: ref, ClientItemHandle: "CIH-B", EnableBuffering: true},
		},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if len(res.Items) != 2 || !res.Items[0].ResultID.IsZero() || !res.Items[1].ResultID.IsZero() {
		t.Fatalf("expected both duplicate-ref items to be accepted, got %+v", res.Items)
	}

	pr.Push(backend.ChangeEvent{Ref: ref, Sample: backend.ItemSample{Value: xmlda.NewInt32(99), Quality: xmlda.NewGoodQuality()}})

	// No ReturnAllItems: only items with an actual buffered change come
	// back, so — unlike a snapshot — an empty/partial result on an early
	// poll (before the drain goroutine has processed the pushed event
	// yet) is unambiguous and safe to just retry, not a false positive.
	seen := map[string]int32{}
	deadline := time.Now().Add(2 * time.Second)
	for len(seen) < 2 {
		res2, err := m.PolledRefresh(context.Background(), RefreshRequest{Handles: []Handle{res.Handle}})
		if err != nil {
			t.Fatalf("PolledRefresh: %v", err)
		}
		if len(res2.Subscriptions) > 0 {
			for _, it := range res2.Subscriptions[0].Items {
				v, err := it.Sample.Value.Int32()
				if err != nil {
					t.Fatalf("Int32: %v", err)
				}
				seen[it.ClientItemHandle] = v
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for the pushed change to reach both duplicate-ref items, got %+v so far", seen)
		}
		if len(seen) < 2 {
			time.Sleep(time.Millisecond)
		}
	}
	if seen["CIH-A"] != 99 || seen["CIH-B"] != 99 {
		t.Fatalf("got %+v, want both CIH-A and CIH-B updated to 99", seen)
	}
}

// TestPush_ChangeEventError_ReportedThenRecovers exercises
// backend.ChangeEvent.Err: a per-item watch error must be reported to the
// client as that item's ResultID (not merely logged — the client is the
// only party that can react to one of its items going away), and must not
// crash the drain goroutine or the whole subscription, so a subsequent
// valid push for the same item is still applied afterward.
func TestPush_ChangeEventError_ReportedThenRecovers(t *testing.T) {
	fake := clocktest.New(testEpoch)
	pr := newPushReader()
	ref := backend.ItemRef{ItemName: "Item1"}
	pr.Set(ref, xmlda.NewInt32(1))
	m := newTestManager(pr, fake, Config{ReapInterval: time.Hour})
	defer shutdownManager(t, m)

	res, err := m.Create(context.Background(), CreateRequest{
		ReturnValuesOnReply: true,
		Items:               []CreateItemRequest{{Ref: ref, ClientItemHandle: "CIH1", EnableBuffering: true}},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	pr.Push(backend.ChangeEvent{Ref: ref, Err: errors.New("simulated per-item watch failure")})
	pr.Push(backend.ChangeEvent{Ref: ref, Sample: backend.ItemSample{Value: xmlda.NewInt32(99), Quality: xmlda.NewGoodQuality()}})

	// Buffering is on, so both events are delivered: the reported failure
	// first, then the recovery. They are applied one after the other, so a
	// refresh may come between them; the entries are collected until both
	// are there.
	var items []RefreshItemResult
	deadline := time.Now().Add(2 * time.Second)
	for len(items) < 2 {
		res2, err := m.PolledRefresh(context.Background(), RefreshRequest{Handles: []Handle{res.Handle}})
		if err != nil {
			t.Fatalf("PolledRefresh: %v", err)
		}
		if len(res2.Subscriptions) > 0 {
			items = append(items, res2.Subscriptions[0].Items...)
			continue
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for the error event and the valid push after it: %+v", items)
		}
		time.Sleep(time.Millisecond)
	}
	if len(items) != 2 {
		t.Fatalf("got %d entries, want 2: %+v", len(items), items)
	}
	if items[0].ResultID.IsZero() {
		t.Fatalf("first entry: got ResultID %v, want a non-zero code for the failed watch", items[0].ResultID)
	}
	if items[0].HaveSample {
		t.Fatalf("first entry: got HaveSample=true, want no sample alongside a reported failure")
	}
	if !items[1].ResultID.IsZero() || !items[1].HaveSample {
		t.Fatalf("second entry: got (ResultID %v, HaveSample %v), want (zero, true)",
			items[1].ResultID, items[1].HaveSample)
	}
	v, err := items[1].Sample.Value.Int32()
	if err != nil || v != 99 {
		t.Fatalf("second entry value: got (%d, %v), want (99, nil)", v, err)
	}
}

// blockingWatchReader is a backend.ChangeNotifier whose WatchItems blocks
// until the test explicitly releases it via Unblock, modeling a hung
// backend implementation.
type blockingWatchReader struct {
	*fakeReader
	release chan struct{}
}

func newBlockingWatchReader() *blockingWatchReader {
	return &blockingWatchReader{fakeReader: newFakeReader(), release: make(chan struct{})}
}

func (r *blockingWatchReader) WatchItems(ctx context.Context, items []backend.WatchRequest) (<-chan backend.ChangeEvent, error) {
	<-r.release
	return nil, errWatchUnavailable
}

func (r *blockingWatchReader) Unblock() { close(r.release) }

// TestPush_WatchItemsTimeout_FallsBackToPoll reproduces a backend whose
// ChangeNotifier.WatchItems call never returns. Before this was fixed,
// startPush called it synchronously with no bound at all, so Create (and
// therefore the whole Subscribe request) would block forever regardless
// of Config.RequestTimeout. It must instead give up after
// Config.PollTimeout and fall back to poll-mode, the same as an outright
// WatchItems error.
func TestPush_WatchItemsTimeout_FallsBackToPoll(t *testing.T) {
	fake := clocktest.New(testEpoch)
	r := newBlockingWatchReader()
	ref := backend.ItemRef{ItemName: "Item1"}
	r.Set(ref, xmlda.NewInt32(1))
	m := newTestManager(r, fake, Config{ReapInterval: time.Hour, DefaultSamplingRate: time.Second, PollTimeout: 5 * time.Second})
	defer shutdownManager(t, m)
	// Must run (LIFO) before shutdownManager's Wait call above: startPush's
	// initial WatchItems call is now tracked by m.wg (previously it was
	// not, which is exactly the bug this ordering guards against), so Wait
	// genuinely blocks until this permanently-blocked goroutine exits —
	// unblocking it only after Wait already returned would deadlock.
	defer r.Unblock()

	type createOutcome struct {
		res CreateResult
		err error
	}
	outcome := make(chan createOutcome, 1)
	before := fake.PendingCount()
	go func() {
		res, err := m.Create(context.Background(), CreateRequest{
			ReturnValuesOnReply: true,
			Items:               []CreateItemRequest{{Ref: ref, ClientItemHandle: "CIH1", EnableBuffering: true}},
		})
		outcome <- createOutcome{res, err}
	}()

	// Wait for startPush's bounded wait (m.clock.After(PollTimeout)) to
	// register, then advance the fake clock past it — WatchItems is still
	// blocked (Unblock is only deferred, not called yet).
	if !fake.WaitForPending(before+1, 2*time.Second) {
		t.Fatalf("timed out waiting for the WatchItems wait-timeout to register")
	}
	fake.Advance(5 * time.Second)

	var got createOutcome
	select {
	case got = <-outcome:
	case <-time.After(2 * time.Second):
		t.Fatalf("Create did not return after the WatchItems wait timed out")
	}
	if got.err != nil {
		t.Fatalf("Create: %v", got.err)
	}
	if got.res.Handle == "" {
		t.Fatalf("expected a subscription to still be created via poll-mode fallback")
	}

	r.Set(ref, xmlda.NewInt32(2))
	fake.Advance(time.Second) // poll-mode fallback should pick this up

	res2, err := m.PolledRefresh(context.Background(), RefreshRequest{Handles: []Handle{got.res.Handle}})
	if err != nil {
		t.Fatalf("PolledRefresh: %v", err)
	}
	if len(res2.Subscriptions) != 1 {
		t.Fatalf("expected the poll-mode fallback to have picked up the change after WatchItems timed out, got %+v", res2.Subscriptions)
	}
}

// uncleanCloseReader is a backend.ChangeNotifier whose WatchItems channel
// is closed directly by the test (via CloseUnclean), modeling a backend
// that closes its channel for its own reasons rather than in response to
// ctx cancellation — unlike pushReader, its WatchItems does not also
// spawn a goroutine to close the channel on ctx.Done(), so there is no
// risk of a double-close.
type uncleanCloseReader struct {
	*fakeReader
	ch chan backend.ChangeEvent
}

func (r *uncleanCloseReader) WatchItems(ctx context.Context, items []backend.WatchRequest) (<-chan backend.ChangeEvent, error) {
	r.ch = make(chan backend.ChangeEvent, 4)
	return r.ch, nil
}

func (r *uncleanCloseReader) CloseUnclean() { close(r.ch) }

// TestPush_UncleanChannelClose_FallsBackToPoll reproduces a push-mode
// backend that closes its ChangeEvent channel for a reason other than
// the subscription's own context being cancelled (e.g. its connection to
// the underlying data source dropped). Before this was fixed, drainPush
// treated any channel close identically to intentional cancellation and
// exited silently — the subscription stayed registered and valid but
// would never receive another update, with no log line and no attempt to
// fall back to polling.
func TestPush_UncleanChannelClose_FallsBackToPoll(t *testing.T) {
	fake := clocktest.New(testEpoch)
	r := &uncleanCloseReader{fakeReader: newFakeReader()}
	ref := backend.ItemRef{ItemName: "Item1"}
	r.Set(ref, xmlda.NewInt32(1))
	m := newTestManager(r, fake, Config{ReapInterval: time.Hour, DefaultSamplingRate: time.Second})
	defer shutdownManager(t, m)

	res, err := m.Create(context.Background(), CreateRequest{
		ReturnValuesOnReply: true,
		Items:               []CreateItemRequest{{Ref: ref, ClientItemHandle: "CIH1", EnableBuffering: true}},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	// A pending timer already exists for the reaper's own chain
	// (ReapInterval); wait for one *more* pending timer to appear —
	// schedulePoll's fallback registration — rather than assuming an
	// absolute count.
	before := fake.PendingCount()
	r.CloseUnclean()
	// Real-time synchronization with drainPush's genuine background
	// goroutine observing the close, not simulated protocol timing.
	if !fake.WaitForPending(before+1, 2*time.Second) {
		t.Fatalf("timed out waiting for drainPush to fall back to poll-mode scheduling after an unclean channel close")
	}

	r.Set(ref, xmlda.NewInt32(2))
	fake.Advance(time.Second) // poll-mode fallback should pick this up

	res2, err := m.PolledRefresh(context.Background(), RefreshRequest{Handles: []Handle{res.Handle}})
	if err != nil {
		t.Fatalf("PolledRefresh: %v", err)
	}
	if len(res2.Subscriptions) != 1 {
		t.Fatalf("expected the poll-mode fallback to have picked up the change after the unclean channel close, got %+v", res2.Subscriptions)
	}
}

type failingWatchReader struct {
	*fakeReader
}

func (f *failingWatchReader) WatchItems(ctx context.Context, items []backend.WatchRequest) (<-chan backend.ChangeEvent, error) {
	return nil, errWatchUnavailable
}

var errWatchUnavailable = &watchError{}

type watchError struct{}

func (*watchError) Error() string { return "watch unavailable in this test" }

// gapReader changes its value while WatchItems is being set up, after the
// initial read and before the watch is in place, and — as
// backend.ChangeNotifier permits — says nothing about it.
type gapReader struct {
	*fakeReader
	ref      backend.ItemRef
	ch       chan backend.ChangeEvent
	onReread func() // runs inside the first Read after WatchItems
	watching bool
	readErr  error
}

func (r *gapReader) WatchItems(context.Context, []backend.WatchRequest) (<-chan backend.ChangeEvent, error) {
	r.Set(r.ref, xmlda.NewInt32(2))
	r.watching = true
	return r.ch, nil
}

func (r *gapReader) Read(ctx context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	res, err := r.fakeReader.Read(ctx, items)
	if r.watching {
		if r.onReread != nil {
			r.onReread()
		}
		if r.readErr != nil {
			return nil, r.readErr
		}
	}
	return res, err
}

// TestPush_ChangeBeforeTheWatchIsNotLost: §2.5.1 (p. 12) has a refresh
// report the changes since the previous one. A change between Subscribe's
// initial read and the start of the watch was in neither, and if the value
// then stayed, the client kept the old one for good.
func TestPush_ChangeBeforeTheWatchIsNotLost(t *testing.T) {
	ref := backend.ItemRef{ItemName: "Item1"}
	event := func(v int32) backend.ChangeEvent {
		return backend.ChangeEvent{Ref: ref, Sample: backend.ItemSample{Value: xmlda.NewInt32(v), Quality: xmlda.NewGoodQuality()}}
	}
	for _, tc := range []struct {
		name  string
		setup func(r *gapReader)
		want  []int32
	}{
		{"change in the gap", func(*gapReader) {}, []int32{2}},
		// The read returned 2, but by the time its result is looked at the
		// backend has pushed 3: the older reading must not come after it.
		{"overtaken by an event", func(r *gapReader) { r.onReread = func() { r.ch <- event(3) } }, []int32{3}},
		// The watch works; a failure of the extra read is no reason to
		// report the item as broken, as nothing would ever correct that.
		{"re-read fails", func(r *gapReader) {
			r.readErr = errors.New("busy")
			r.onReread = func() { r.ch <- event(4) }
		}, []int32{4}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &gapReader{fakeReader: newFakeReader(), ref: ref, ch: make(chan backend.ChangeEvent)}
			r.Set(ref, xmlda.NewInt32(1))
			tc.setup(r)
			m := newTestManager(r, clocktest.New(testEpoch), Config{ReapInterval: time.Hour})
			defer shutdownManager(t, m)
			h := createOneItem(t, m, ref, time.Second, true)

			var got []int32
			for deadline := time.Now().Add(5 * time.Second); len(got) < len(tc.want) && time.Now().Before(deadline); time.Sleep(time.Millisecond) {
				got = append(got, drainInts(t, m, h)...)
			}
			// Anything wrongly reported on top would follow shortly.
			time.Sleep(20 * time.Millisecond)
			got = append(got, drainInts(t, m, h)...)
			if !slices.Equal(got, tc.want) {
				t.Errorf("reported %v, want %v", got, tc.want)
			}
		})
	}
}

// drainInts returns the int values one refresh reports for h.
func drainInts(t *testing.T, m *Manager, h Handle) []int32 {
	t.Helper()
	res, err := m.PolledRefresh(context.Background(), RefreshRequest{Handles: []Handle{h}})
	if err != nil {
		t.Fatalf("PolledRefresh: %v", err)
	}
	var out []int32
	for _, s := range res.Subscriptions {
		for _, it := range s.Items {
			if !it.HaveSample {
				t.Fatalf("an item was reported as broken: %+v", it)
			}
			v, _ := it.Sample.Value.Int32()
			out = append(out, v)
		}
	}
	return out
}

// TestPush_BrokenWatches_LogIsBounded: with the device behind it, a backend
// loses the watch of every item, possibly each time it reconnects.
func TestPush_BrokenWatches_LogIsBounded(t *testing.T) {
	fake, log := clocktest.New(testEpoch), newLogCounter()
	r := newFakeReader()
	r.Set(backend.ItemRef{ItemName: "a"}, xmlda.NewInt32(1))
	m := NewManager(backend.Backend{Reader: r}, fake, log, nil, Config{ReapInterval: time.Hour})
	defer shutdownManager(t, m)
	s := m.subs[subscribe(t, m, item("a", 24*time.Hour))]
	byRef := map[backend.ItemRef][]*itemState{s.items[0].ref: s.items}
	broken := func() {
		for range 1000 {
			m.handlePushEvent(s, backend.ChangeEvent{Ref: s.items[0].ref, Err: errors.New("connection lost")}, byRef)
		}
	}
	broken()
	if n := log.count("item watch broke"); n != 1 {
		t.Errorf("%d log entries for 1000 events, want 1", n)
	}
	fake.Advance(repeated.LogInterval)
	broken()
	if n := log.count("item watch broke"); n != 2 {
		t.Errorf("%d log entries after another interval, want 2", n)
	}
	m.handlePushEvent(s, backend.ChangeEvent{Ref: backend.ItemRef{ItemName: "b"}, Err: errors.New("no such item")},
		map[backend.ItemRef][]*itemState{{ItemName: "b"}: s.items})
	if n := log.count("item watch broke"); n != 3 {
		t.Errorf("%d log entries with one about another item, want 3", n)
	}
	m.BeginShutdown() // 1000 events have only been counted
	if n := log.count("item watch broke"); n != 4 {
		t.Errorf("%d log entries after the shutdown, want 4", n)
	}
}
