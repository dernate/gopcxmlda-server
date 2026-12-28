package subscription

import (
	"context"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/telemetry"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// These tests are about suspects of several subscriptions, which share the
// slots for tests and the limit on all polls.

// healthyFailing counts the items that report an error although they are
// not in dead.
func healthyFailing(t *testing.T, m *Manager, dead map[string]bool, handles ...Handle) int {
	t.Helper()
	n := 0
	for _, h := range handles {
		for name, code := range conditions(t, m, h) {
			if !code.IsZero() && !dead[name] {
				n++
			}
		}
	}
	return n
}

// TestSuspects_NotStarvedByOtherSubscriptions: the backend honours its
// context. Dead items of other subscriptions are retried for ever, and
// every retry takes a whole timeout. The 999 healthy neighbours of an item
// that dies must not have to stand in line behind them.
func TestSuspects_NotStarvedByOtherSubscriptions(t *testing.T) {
	const timeout = 200 * time.Millisecond
	for _, tc := range []struct{ others, polls, dead, within int }{
		{64, 32, 1, 40}, {200, 32, 1, 60}, {200, 32, 5, 60}, {5, 1, 1, 60},
	} {
		t.Run(fmt.Sprintf("others=%d polls=%d dead=%d", tc.others, tc.polls, tc.dead), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newSlowDevice(false)
				r.honours = true
				m := newSlowManager(t, r, timeout, tc.polls)
				var others []string
				for i := range tc.others {
					others = append(others, fmt.Sprint("other", i))
					subscribe(t, m, item(others[i], timeout))
				}
				items, names, dead := manyItems(1000, 5*timeout, every(1000, tc.dead))
				h := subscribe(t, m, items...)
				r.set(0, others...)
				time.Sleep(time.Duration(5+tc.others/tc.polls) * timeout)

				r.set(0, names...)
				eventually(t, 20*timeout, "the hung read", func() bool { return healthyFailing(t, m, dead, h) > 0 })
				start := time.Now()
				for healthyFailing(t, m, dead, h) > 0 {
					if time.Since(start) > time.Duration(tc.within)*timeout {
						t.Fatalf("%d healthy items are still failing after %d timeouts", healthyFailing(t, m, dead, h), tc.within)
					}
					time.Sleep(timeout / 10)
				}
				t.Logf("cleared after %.1f timeouts", float64(time.Since(start))/float64(timeout))
			})
		})
	}
}

// TestSuspects_LongSearchLetsOthersIn: the calls never return, so that items
// are tested singly, and reads are slow. A small subscription must not have
// to wait until a large one has cleared all of its items.
func TestSuspects_LongSearchLetsOthersIn(t *testing.T) {
	synctest.Test(t, testSuspects_LongSearchLetsOthersIn)
}

func testSuspects_LongSearchLetsOthersIn(t *testing.T) {
	const timeout = 200 * time.Millisecond
	r := newSlowDevice(false)
	m := newSlowManager(t, r, timeout, 1)
	items, _, dead := manyItems(400, 5*timeout, []int{37})
	large := subscribe(t, m, items...)
	var few []CreateItemRequest
	for i := range 10 {
		few = append(few, item(fmt.Sprint("small", i), 5*timeout))
	}
	small := subscribe(t, m, few...)
	dead["small3"] = true

	r.set(timeout/10, "37")
	eventually(t, 20*timeout, "the large subscription's search", func() bool {
		n := healthyFailing(t, m, dead, large)
		return n > 0 && n < 399
	})
	r.set(timeout/10, "small3")
	eventually(t, 20*timeout, "the small one to hang", func() bool { return healthyFailing(t, m, dead, small) > 0 })
	eventually(t, 100*timeout, "the small one to be cleared", func() bool { return healthyFailing(t, m, dead, small) == 0 })
	if healthyFailing(t, m, dead, large) == 0 {
		t.Error("the small subscription had to wait for the large one")
	}
}

// TestSuspects_HungRetriesTakeTurns: a subscription whose dead items are due
// all the time must give its slot to others between two tests, or one whose
// device is back would never find that out.
func TestSuspects_HungRetriesTakeTurns(t *testing.T) {
	synctest.Test(t, testSuspects_HungRetriesTakeTurns)
}

func testSuspects_HungRetriesTakeTurns(t *testing.T) {
	const timeout = 100 * time.Millisecond
	r := newSlowDevice(false)
	r.honours = true
	m := newSlowManager(t, r, timeout, 1)
	var names []string
	var items []CreateItemRequest
	for i := range 6 {
		names = append(names, fmt.Sprint("gone", i))
		items = append(items, item(names[i], timeout/2))
	}
	gone := subscribe(t, m, items...)
	r.set(0, names...)
	eventually(t, 40*timeout, "the dead items to hang", func() bool { return failing(t, m, gone) == 6 })
	h := subscribe(t, m, item("back", timeout/2))
	// Twice, because the first time it may be the one that has the slot. Then
	// the others get it.
	for range 2 {
		r.set(0, "back")
		eventually(t, 40*timeout, "the other one to hang", func() bool { return failing(t, m, h) == 1 })
		time.Sleep(10 * timeout) // so that all of them are being retried
		r.mu.Lock()
		delete(r.dead, "back")
		r.mu.Unlock()
		eventually(t, 40*timeout, "the item that is back to be retried", func() bool { return failing(t, m, h) == 0 })
	}
}

// TestSuspects_GroupsOnTheRealPath: with a backend that honours its context
// and is slow, 200 items are cleared with far fewer reads than one for each.
func TestSuspects_GroupsOnTheRealPath(t *testing.T) {
	synctest.Test(t, testSuspects_GroupsOnTheRealPath)
}

func testSuspects_GroupsOnTheRealPath(t *testing.T) {
	const timeout = 200 * time.Millisecond
	r := newSlowDevice(false)
	r.honours = true
	m := newSlowManager(t, r, timeout, 4)
	items, names, dead := manyItems(200, 20*timeout, []int{37})
	h := subscribe(t, m, items...)
	_, before, _ := r.stats()
	r.set(timeout/5, names...)
	eventually(t, 40*timeout, "the hung read", func() bool { return healthyFailing(t, m, dead, h) > 0 })
	eventually(t, 100*timeout, "the healthy items to be cleared", func() bool { return healthyFailing(t, m, dead, h) == 0 })
	if _, reads, _ := r.stats(); reads-before > 100 {
		t.Errorf("%d reads to clear 199 items, want several at once", reads-before)
	} else {
		t.Logf("%d reads", reads-before)
	}
}

// TestSuspects_RetriesKeepTheSamplingRate: a dead item is not read more often
// than the client asked for, even if nothing else limits its retries.
func TestSuspects_RetriesKeepTheSamplingRate(t *testing.T) {
	synctest.Test(t, testSuspects_RetriesKeepTheSamplingRate)
}

func testSuspects_RetriesKeepTheSamplingRate(t *testing.T) {
	const timeout, rate = 20 * time.Millisecond, 400 * time.Millisecond
	r := newSlowDevice(false)
	r.honours = true
	m := newSlowManager(t, r, timeout, 4)
	subscribe(t, m, item("dead", rate))
	r.set(0, "dead")
	start := time.Now()
	time.Sleep(4 * rate)
	_, _, hung := r.stats()
	if most := int(time.Since(start)/rate) + 1; hung < 2 || hung > most {
		t.Errorf("%d reads of the dead item in %v, want one every %v", hung, time.Since(start), rate)
	}
}

// TestTestSlots: retries of dead items leave half of the slots to other
// tests, and neither takes one that polls need.
func TestTestSlots(t *testing.T) {
	m := newTestManager(newFakeReader(), clocktest.New(testEpoch), Config{ReapInterval: time.Hour, MaxConcurrentPolls: 4})
	defer shutdownManager(t, m)
	take := func(retry bool) (n int) {
		for {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
			defer cancel()
			release, err := m.testSlot(&subState{ctx: ctx}, retry)
			if err != nil {
				return n
			}
			t.Cleanup(release)
			n++
		}
	}
	if n := take(true); n != 2 {
		t.Errorf("%d slots for retries, want 2", n)
	}
	if n := take(false); n != 2 {
		t.Errorf("%d more slots for other tests, want 2", n)
	}
	if n := len(m.pollSem); n != 0 {
		t.Errorf("tests hold %d slots of the polls", n)
	}
}

// TestTestSlot_CancelledWhileWaiting: a retry takes two slots. If it is
// cancelled while waiting for the second, it must return the first.
func TestTestSlot_CancelledWhileWaiting(t *testing.T) {
	m := newTestManager(newFakeReader(), clocktest.New(testEpoch), Config{ReapInterval: time.Hour, MaxConcurrentPolls: 1})
	defer shutdownManager(t, m)
	m.testSem <- struct{}{}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := m.testSlot(&subState{ctx: ctx}, true); err == nil {
		t.Fatal("got a slot although all are taken")
	}
	if n := len(m.retrySem); n != 0 {
		t.Errorf("%d slots for retries are lost", n)
	}
}

// TestBeginCallAs_RefusalCostsNothing: what one gate has admitted is taken
// back if the next one refuses.
func TestBeginCallAs_RefusalCostsNothing(t *testing.T) {
	m := newTestManager(newFakeReader(), clocktest.New(testEpoch), Config{ReapInterval: time.Hour})
	defer shutdownManager(t, m)
	first, full := newCallGate("first", 4, 2, 0, 0), newCallGate("full", 0, 0, 0, 0)
	for range 10 {
		if _, err := m.beginCallAs(callKey{}, nil, admission{first, false}, admission{full, false}); err == nil {
			t.Fatal("admitted by a gate with no room")
		}
	}
	if running, stuck := first.counts(); running != 0 || stuck != 0 {
		t.Errorf("after ten refusals %d calls are counted, %d of them as stuck", running, stuck)
	}
}

// contextReader hangs until the context ends.
type contextReader struct{ *fakeReader }

func (contextReader) Read(ctx context.Context, _ []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// TestReadForPoll_TimeoutIsAHungRead, whether the backend's own answer to
// it or the caller comes first.
func TestReadForPoll_TimeoutIsAHungRead(t *testing.T) {
	m := newTestManager(contextReader{newFakeReader()}, clocktest.New(testEpoch), Config{ReapInterval: time.Hour, PollTimeout: time.Millisecond})
	defer shutdownManager(t, m)
	s := &subState{mgr: m, ctx: context.Background(), callGate: newCallGate("", 1000, 1000, 0, 0)}
	received := 0
	for range 300 {
		_, hung, err := m.readForPoll(s, []*itemState{{}}, false, false)
		if hung == nil || err == nil {
			t.Fatalf("hung %v, err %v; want a hung read", hung, err)
		}
		if !hung.givenUp {
			received++
		}
	}
	t.Logf("the backend's answer came first in %d of 300 reads", received)
}

// TestSuspects_ManySubscriptionsWithADeadItem: the calls never return. More
// of them are stuck than one subscription may have, but the healthy items
// of every subscription are cleared, and none stays in error later.
func TestSuspects_ManySubscriptionsWithADeadItem(t *testing.T) {
	synctest.Test(t, testSuspects_ManySubscriptionsWithADeadItem)
}

func testSuspects_ManySubscriptionsWithADeadItem(t *testing.T) {
	const timeout = 50 * time.Millisecond
	const subs = 25
	r := newStuckReader()
	m := newStuckManager(t, r, nil, timeout, 1)
	dead := map[string]bool{}
	var names []string
	var handles []Handle
	for i := range subs {
		var items []CreateItemRequest
		for j := range 100 {
			items = append(items, item(fmt.Sprintf("%d-%d", i, j), 5*timeout))
		}
		handles = append(handles, subscribe(t, m, items...))
		names = append(names, fmt.Sprintf("%d-37", i))
		dead[names[i]] = true
	}
	r.kill(names...)
	eventually(t, 400*timeout, "every dead item to be told apart", func() bool {
		return r.stuck.Load() >= 3*subs && healthyFailing(t, m, dead, handles...) == 0
	})
	for range 10 {
		time.Sleep(5 * timeout)
		// A read that a busy machine delays for a whole timeout makes its
		// items suspects as well, but they must be cleared again.
		eventually(t, 400*timeout, "the healthy items to be good", func() bool {
			return healthyFailing(t, m, dead, handles...) == 0
		})
	}
}

// TestSuspects_AtTheLimitOfAllPolls: retries of dead items may use half of
// the calls of all subscriptions, first tests of the others all of them.
// What is refused teaches nothing: it changes no item's state, and is not
// asked again at once.
func TestSuspects_AtTheLimitOfAllPolls(t *testing.T) {
	fake := clocktest.New(testEpoch)
	r := newStuckReader()
	m := newTestManager(r, fake, Config{ReapInterval: time.Hour, PollTimeout: time.Second})
	defer shutdownManager(t, m)
	h := subscribe(t, m, item("dead", time.Second), item("untested", time.Second))
	m.mu.RLock()
	s := m.subs[h]
	m.mu.RUnlock()
	dead, untested := s.items[0], s.items[1]
	m.pollGate = newCallGate("polls", 8, 4, 0, time.Second)
	fill := func(n int) {
		for {
			if running, _ := m.pollGate.counts(); running >= n {
				return
			}
			if _, err := m.pollGate.admit(callKey{}, false, testEpoch, telemetry.NoopLogger()); err != nil {
				t.Fatal(err)
			}
			m.pollGate.abandon(callKey{})
		}
	}
	suspects := func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.suspects = suspects{queue: []*itemState{untested, dead}}
		untested.suspect, untested.dead, untested.returned = true, false, false
		dead.suspect, dead.dead, dead.returned = true, true, false
	}
	test := func(it *itemState) (read bool) {
		before := r.count(it.ref.ItemName)
		s.mu.Lock()
		s.testing = true
		s.mu.Unlock()
		m.testSuspects(s, []*itemState{it})
		return r.count(it.ref.ItemName) > before
	}

	suspects()
	fill(4)
	if test(dead) {
		t.Error("a retry was made from the calls reserved for first tests")
	}
	if !dead.suspect || !dead.dead || dead.lastResultID != xmlda.ErrTimedOut {
		t.Errorf("a refused retry changed the item: %+v", dead)
	}
	if _, due := s.nextTest(fake.Now()); due.Sub(fake.Now()) != time.Second {
		t.Errorf("the next test is due in %v, want one timeout", due.Sub(fake.Now()))
	}
	if !test(untested) || untested.suspect {
		t.Error("the first test of an item was refused like a retry")
	}

	suspects()
	fill(8)
	if test(untested) || !untested.suspect || untested.dead {
		t.Errorf("beyond the limit: %+v, want an unchanged suspect", untested)
	}
}
