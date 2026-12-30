package subscription

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/internal/backendslots"
	"github.com/dernate/gopcxmlda-server/telemetry"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// failingReads is a laggingReader of which the reads after the first two fail
// while failing is set: all of them, or, with perItem, the item.
type failingReads struct {
	*laggingReader
	failing atomic.Bool
	perItem bool
	atOnce
}

// atOnce is a spinGuard for a reader that is called from several goroutines,
// by the clock now.
type atOnce struct {
	now   func() time.Time
	mu    sync.Mutex
	guard spinGuard
}

func (g *atOnce) spins() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.guard.spins(g.now())
}

// check fails the test if reads have followed each other without any time
// passing. It is to be deferred.
func (g *atOnce) check(t *testing.T) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.guard.spun {
		t.Error(repeatRule)
	}
}

func (r *failingReads) Read(ctx context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	fail := !r.spins() && r.failing.Load()
	out, err := r.laggingReader.Read(ctx, items)
	switch {
	case !fail:
	case r.perItem:
		for i := range out {
			out[i] = backend.Result[backend.ItemSample]{ResultID: xmlda.ErrFail}
		}
	default:
		return nil, errors.New("device not reachable")
	}
	return out, err
}

// TestPush_FailedVerificationIsRepeated: the read after a late event is what
// the client's having the present value rests on. One that fails is made
// again, once per sampling period, until one answers or the subscription ends.
func TestPush_FailedVerificationIsRepeated(t *testing.T) {
	for name, perItem := range map[string]bool{"the call fails": false, "the item fails": true} {
		for _, cancelled := range []bool{false, true} {
			if cancelled {
				name += ", cancelled"
			}
			t.Run(name, func(t *testing.T) {
				fake := clocktest.New(testEpoch)
				r := &failingReads{perItem: perItem, atOnce: atOnce{now: fake.Now}, laggingReader: &laggingReader{ch: make(chan backend.ChangeEvent),
					reads: []backend.ItemSample{at(1, 100), at(1, 100), at(1, 100), at(1, 100), at(2, 105)}}}
				m := newTestManager(r, fake, Config{ReapInterval: time.Hour})
				defer shutdownManager(t, m)
				defer r.check(t)
				h := createOneItem(t, m, tableRef, time.Second, true)
				drained := drainPoint(t, m, h, r.laggingReader)
				drained()
				s := m.subs[h]
				idle := fake.PendingCount()

				r.failing.Store(true)
				r.ch <- push(at(2, 3))
				drained()
				for n := 3; n <= 4; n++ {
					waitForPending(t, fake, idle+1)
					if got := r.count(); got != n-1 {
						t.Fatalf("%d reads, want the next one to wait for a sampling period", got)
					}
					fake.Advance(time.Second)
					eventually(t, patience, "the read", func() bool { return s.rereads.Load() == int32(n-1) })
				}
				waitForPending(t, fake, idle+1)

				if cancelled {
					m.Cancel(h)
					eventually(t, patience, "the timer to be stopped", func() bool { return fake.PendingCount() == idle })
					fake.Advance(10 * time.Second)
					if n := r.count(); n != 4 {
						t.Errorf("%d reads, want none after the cancellation", n)
					}
					return
				}
				r.failing.Store(false)
				fake.Advance(time.Second)
				got := ""
				eventually(t, patience, "the changed value", func() bool { got = refreshAsTable(t, m, h, false); return got != "" })
				if got != "2, t105" {
					t.Errorf("got %q, want the value of the verifying read", got)
				}
				eventually(t, patience, "the read", func() bool { return s.rereads.Load() == 4 })
				if n := fake.PendingCount(); n != idle {
					t.Errorf("%d timers pending, want %d: the value has been verified", n, idle)
				}
			})
		}
	}
}

// TestPush_VerificationWithoutASlot: a verification that gets no slot
// (Config.Calls) is not made, and tried again.
func TestPush_VerificationWithoutASlot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := &laggingReader{ch: make(chan backend.ChangeEvent), reads: []backend.ItemSample{at(1, 100), at(1, 100), at(2, 105)}}
		calls := backendslots.New(1)
		log := newLogCounter()
		m := NewManager(backend.Backend{Reader: r}, bubbleClock{}, log, nil, Config{ReapInterval: time.Hour, BackendTimeout: time.Second, Calls: calls})
		defer shutdownManager(t, m)
		h := createOneItem(t, m, tableRef, time.Second, true)
		synctest.Wait()
		release := occupySlot(calls)
		r.ch <- push(at(2, 3))
		time.Sleep(10 * time.Second)
		if n := r.count(); n != 2 {
			t.Errorf("%d reads, want none while there is no slot", n)
		}
		// At most one attempt per period, as of a polled item, each waiting
		// for a slot for its timeout.
		if n := m.subs[h].rereads.Load() - 1; n < 4 || n > 10 {
			t.Errorf("%d reads given up in 10 s, want 4 to 10", n)
		}
		// The log says that it was not made, not that the device failed.
		if notCalled, failed := log.count("Read of the watched items not called"), log.count("reading the watched items failed"); notCalled != 1 || failed != 0 {
			t.Errorf("%d warnings that the read was not made and %d that it failed, want 1 and 0", notCalled, failed)
		}
		release()
		time.Sleep(3 * time.Second)
		if got := refreshAsTable(t, m, h, false); got != "2, t105" {
			t.Errorf("got %q, want the value of the verifying read", got)
		}
		if n := r.count(); n != 3 {
			t.Errorf("%d reads, want one after the slot was free", n)
		}
	})
}

// firstReadsFail is a laggingReader of which the reads after Subscribe's fail
// until answers is set.
type firstReadsFail struct {
	*laggingReader
	answers atomic.Bool
	perItem bool
	atOnce
}

func (r *firstReadsFail) Read(ctx context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	first := r.count() == 0
	out, err := r.laggingReader.Read(ctx, items)
	switch {
	case r.spins() || first || r.answers.Load():
	case r.perItem:
		for i := range out {
			out[i] = backend.Result[backend.ItemSample]{ResultID: xmlda.ErrFail}
		}
	default:
		return nil, errors.New("device not reachable")
	}
	return out, err
}

// TestPush_ReadAfterTheWatchIsRepeated: the read that finds what changed
// before the watch was in place (TestPush_ChangeBeforeTheWatchIsNotLost) is
// tried again, once per sampling period, until it answers, or an event in
// order has told of the item, or the subscription ends.
func TestPush_ReadAfterTheWatchIsRepeated(t *testing.T) {
	for _, tc := range []struct {
		name    string
		perItem bool
		then    string // what ends it
		want    string
	}{
		{"the call fails", false, "answer", "2, t105"},
		{"the item fails", true, "answer", "2, t105"},
		{"an event tells", false, "event", "3, t101"},
		{"cancelled", false, "cancel", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := clocktest.New(testEpoch)
			log := newLogCounter()
			r := &firstReadsFail{perItem: tc.perItem, atOnce: atOnce{now: fake.Now}, laggingReader: &laggingReader{ch: make(chan backend.ChangeEvent),
				reads: []backend.ItemSample{at(1, 100), at(2, 105), at(2, 105), at(2, 105)}}}
			m := NewManager(backend.Backend{Reader: r}, fake, log, telemetry.NoopMetrics(), Config{ReapInterval: time.Hour})
			defer shutdownManager(t, m)
			defer r.check(t)
			idle := 1 // the reaper's
			h := createOneItem(t, m, tableRef, time.Second, true)
			s := m.subs[h]
			drained := func() { r.ch <- backend.ChangeEvent{Ref: backend.ItemRef{ItemName: "nobody"}} }
			for n := 1; n <= 3; n++ {
				eventually(t, patience, "the read", func() bool { return s.rereads.Load() == int32(n) })
				waitForPending(t, fake, idle+1)
				if got := r.count(); got != n+1 {
					t.Fatalf("%d reads, want the next one to wait for a sampling period", got)
				}
				if n < 3 {
					fake.Advance(time.Second)
				}
			}
			if n := log.count("reading the watched items failed") + log.count("watched item could not be read"); n != 1 {
				t.Errorf("%d warnings for three failures, want 1", n)
			}

			switch tc.then {
			case "cancel":
				m.Cancel(h)
				eventually(t, patience, "the timer to be stopped", func() bool { return fake.PendingCount() == idle })
				fake.Advance(10 * time.Second)
				if n := r.count(); n != 4 {
					t.Errorf("%d reads, want none after the cancellation", n)
				}
				return
			case "event":
				r.ch <- push(at(3, 101))
				drained()
			case "answer":
				r.answers.Store(true)
			}
			fake.Advance(time.Second)
			eventually(t, patience, "the last read", func() bool { return s.rereads.Load() == 4 })
			if got := refreshAsTable(t, m, h, false); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
			// Nothing is left to find out.
			if n := fake.PendingCount(); n != idle {
				t.Errorf("%d timers pending, want %d", n, idle)
			}
		})
	}
}

// kindReader answers Subscribe's read, and the others as long as kind is
// empty. Else they end with an "error" or run into their "timeout".
type kindReader struct {
	*laggingReader
	kind atomic.Value // string
	// onWatch, if set, is called by WatchItems.
	onWatch func()
	atOnce
}

func (r *kindReader) Read(ctx context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	first := r.count() == 0
	out, err := r.laggingReader.Read(ctx, items)
	switch kind, _ := r.kind.Load().(string); {
	case r.spins() || first:
	case kind == "error":
		return nil, errors.New("device not reachable")
	case kind == "timeout":
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return out, err
}

func (r *kindReader) WatchItems(ctx context.Context, items []backend.WatchRequest) (<-chan backend.ChangeEvent, error) {
	if r.onWatch != nil {
		r.onWatch()
	}
	return r.laggingReader.WatchItems(ctx, items)
}

// TestPush_ReadIsRepeatedAfterAnyFailure: the read after the watch and the one
// after a late event are made again however they fail, at most once per
// sampling period, and no more once one has answered.
func TestPush_ReadIsRepeatedAfterAnyFailure(t *testing.T) {
	for _, kind := range []string{"error", "timeout", "no slot"} {
		for _, late := range []bool{false, true} {
			name := kind + " after the watch"
			if late {
				name = kind + " after a late event"
			}
			t.Run(name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					r := &kindReader{atOnce: atOnce{now: time.Now}, laggingReader: &laggingReader{ch: make(chan backend.ChangeEvent),
						reads: []backend.ItemSample{at(1, 100), at(2, 105)}}}
					if late {
						// The read after the watch finds nothing new.
						r.reads = []backend.ItemSample{at(1, 100), at(1, 100), at(2, 105)}
					}
					calls := backendslots.New(1)
					release := func() {}
					// fail makes the reads from now on fail in the way of kind.
					fail := func() {
						if kind == "no slot" {
							release = occupySlot(calls)
						} else {
							r.kind.Store(kind)
						}
					}
					if !late {
						if kind == "no slot" {
							// Queued behind WatchItems, ahead of the read.
							r.onWatch = fail
						} else {
							r.kind.Store(kind)
						}
					}
					m := NewManager(backend.Backend{Reader: r}, bubbleClock{}, nil, nil,
						Config{ReapInterval: time.Hour, BackendTimeout: time.Second, Calls: calls})
					defer shutdownManager(t, m)
					defer r.check(t)
					h := createOneItem(t, m, tableRef, time.Second, true)
					synctest.Wait()
					if late {
						fail()
						r.ch <- push(at(2, 3))
					}
					time.Sleep(20 * time.Second)
					// Attempts, those without a slot included.
					s := m.subs[h]
					attempts := s.rereads.Load()
					if late {
						attempts--
					}
					if attempts < 5 || attempts > 21 {
						t.Errorf("%d reads in 20 s of failures, want 5 to 21", attempts)
					}
					if got := refreshAsTable(t, m, h, false); got != "" {
						t.Errorf("got %q while every read fails", got)
					}
					r.kind.Store("")
					release()
					time.Sleep(5 * time.Second)
					if got := refreshAsTable(t, m, h, false); got != "2, t105" {
						t.Errorf("got %q, want the value of the read that answers", got)
					}
					after := r.count()
					time.Sleep(20 * time.Second)
					if n := r.count(); n != after {
						t.Errorf("%d more reads after one has answered", n-after)
					}
				})
			})
		}
	}
}
