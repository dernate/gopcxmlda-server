package subscription

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/telemetry"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// search drives the tests of one subscription's suspects by hand: no
// goroutines, and time passes only for hung reads (one second each) and
// waits. Calls to dead items stay stuck for good, or, if honours, return
// at their timeout.
type search struct {
	t       *testing.T
	s       *subState
	items   []*itemState
	dead    map[*itemState]bool
	honours bool
	work    time.Duration // of a read that is answered
	perItem time.Duration // on top of work, for each item
	now     time.Time
	tests   int
}

func newSearch(t *testing.T, n int, dead []int) *search {
	m := &Manager{cfg: Config{PollTimeout: time.Second}}
	x := &search{t: t, now: testEpoch, dead: map[*itemState]bool{},
		s: &subState{mgr: m, callGate: newCallGate("", maxCallsPerSubscription, maxCallsPerSubscription*3/4, 0, 0)}}
	for range n {
		x.items = append(x.items, &itemState{revisedSamplingRate: time.Millisecond})
	}
	for _, d := range dead {
		x.dead[x.items[d]] = true
	}
	return x
}

// read is one call for items. It returns the call if that hung.
func (x *search) read(items []*itemState, repeat bool) *pendingCall {
	x.t.Helper()
	if _, err := x.s.callGate.admit(callKey{}, repeat, x.now, telemetry.NoopLogger()); err != nil {
		x.t.Fatalf("a read was started that has no call left: %v", err)
	}
	took := x.work + time.Duration(len(items))*x.perItem
	if !slices.ContainsFunc(items, func(it *itemState) bool { return x.dead[it] }) && took <= time.Second {
		x.s.callGate.leave(callKey{}, repeat, false)
		x.now = x.now.Add(took)
		return nil
	}
	x.now = x.now.Add(time.Second)
	if x.honours {
		x.s.callGate.leave(callKey{}, repeat, false)
		return &pendingCall{finished: true}
	}
	x.s.callGate.abandon(callKey{})
	return &pendingCall{givenUp: true}
}

// poll reads items as a normal poll does.
func (x *search) poll(items ...*itemState) {
	x.t.Helper()
	if c := x.read(items, false); c != nil {
		x.s.suspect(items, c, x.now)
	}
}

// step makes the next test, waiting for it if necessary, and reports false
// if there is none.
func (x *search) step() bool {
	x.t.Helper()
	items, due := x.s.nextTest(x.now)
	if items == nil {
		return false
	}
	x.tests++
	x.now = due
	repeat := slices.ContainsFunc(items, func(it *itemState) bool { return !it.returned })
	if c := x.read(items, repeat); c != nil {
		x.s.testHung(items, c, x.now)
	} else {
		x.s.testAnswered(items, x.now.Sub(due))
	}
	return true
}

// left returns how many healthy items are suspects, and checks that every
// dead one is.
func (x *search) left() (healthy int) {
	x.t.Helper()
	for i, it := range x.items {
		switch {
		case it.suspect && !x.dead[it]:
			healthy++
		case !it.suspect && x.dead[it]:
			x.t.Fatalf("dead item %d was cleared", i)
		}
	}
	return healthy
}

// timeouts returns how much time has passed, in timeouts.
func (x *search) timeouts() int { return int(x.now.Sub(testEpoch) / time.Second) }

func (x *search) stuck() int { return x.s.callGate.stuckCalls() }

// every returns d of n indexes at regular distances, block d neighbours.
func every(n, d int) (out []int) {
	for i := range d {
		out = append(out, (i*n/d+37)%n)
	}
	return out
}

func block(n, d int) (out []int) {
	for i := range d {
		out = append(out, (i+n/3)%n)
	}
	return out
}

// TestSuspects_HealthyItemsAreCleared proves (b) and (c) of suspects.go for
// calls that never return, whether the dead items are neighbours or not: up
// to 11 are told apart from all others, and beyond that no more healthy
// items are left than stated.
func TestSuspects_HealthyItemsAreCleared(t *testing.T) {
	for _, tc := range []struct{ dead, n, within int }{
		{0, 1000, 2}, {1, 1, 2}, {1, 2, 4}, {1, 100, 4}, {1, 1000, 4}, {2, 100, 6}, {3, 100, 8}, {3, 1000, 8}, {5, 100, 12},
		{10, 100, 30}, {10, 1000, 30}, {11, 1000, 80}, {11, 12, 1100},
		{20, 1000, 0}, {50, 1000, 0}, {200, 1000, 0}, {1000, 1000, 0},
	} {
		for name, positions := range map[string]func(int, int) []int{"apart": every, "neighbours": block} {
			t.Run(fmt.Sprintf("%d of %d, %s", tc.dead, tc.n, name), func(t *testing.T) {
				x := newSearch(t, tc.n, positions(tc.n, max(tc.dead, 1))[:tc.dead])
				if tc.dead == 0 { // one brief outage
					x.dead[x.items[0]] = true
				}
				x.poll(x.items...)
				if tc.dead == 0 {
					clear(x.dead)
				}
				left, exhausted := x.left(), false
				for left > 0 && !exhausted {
					exhausted = !x.step()
					left = x.left()
				}
				t.Logf("%d healthy items left after %d tests, %d timeouts, %d calls stuck", left, x.tests, x.timeouts(), x.stuck())
				bound := 0
				if tc.dead > 11 {
					bound = (tc.n - tc.dead) * (tc.dead + 1 - 11) / (tc.dead + 1)
				} else if x.timeouts() > tc.within {
					t.Errorf("it took %d timeouts, want at most %d", x.timeouts(), tc.within)
				}
				if tc.dead == 0 && x.tests > 2 {
					t.Errorf("a brief outage took %d tests, want one item and then all others", x.tests)
				}
				if left > bound {
					t.Errorf("%d healthy items are left, want at most %d", left, bound)
				}
			})
		}
	}
}

// TestSuspects_AnsweredItemStaysHealthy proves (a): with every test used up
// by other items, a healthy one is still read and none becomes a suspect.
func TestSuspects_AnsweredItemStaysHealthy(t *testing.T) {
	x := newSearch(t, 100, every(100, 10))
	x.poll(x.items...)
	for x.step() {
	}
	if n := x.left(); n != 0 {
		t.Fatalf("%d healthy items are suspects", n)
	}
	var healthy []*itemState
	for _, it := range x.items {
		if !it.suspect {
			healthy = append(healthy, it)
		}
	}
	for range 100 {
		x.poll(healthy...)
	}
	if n := x.left(); n != 0 || len(x.s.suspects.queue) != 10 {
		t.Errorf("%d healthy items became suspects again, %d suspects", n, len(x.s.suspects.queue))
	}
}

// TestSuspects_LateReturnAfterExhaustion proves (d): no call is left for
// dead items, then a read of the healthy ones takes too long but returns.
// They are cleared at once, although nothing else ever returns.
func TestSuspects_LateReturnAfterExhaustion(t *testing.T) {
	m := newTestManager(newFakeReader(), clocktest.New(testEpoch), Config{ReapInterval: time.Hour, PollTimeout: time.Second})
	defer shutdownManager(t, m)
	x := newSearch(t, 100, []int{37})
	x.s.mgr, x.s.ctx = m, context.Background()
	x.poll(x.items...)
	for x.step() {
	}
	if n := x.stuck(); n != maxCallsPerSubscription*3/4 {
		t.Fatalf("%d calls are stuck, want every test used up", n)
	}
	healthy := append(slices.Clone(x.items[:37]), x.items[38:]...)

	slow := x.items[5]
	x.dead[slow] = true
	x.poll(healthy...)
	delete(x.dead, slow)
	if x.left() != 99 || x.step() {
		t.Fatal("want 99 suspects that cannot be tested yet")
	}
	x.s.callGate.leave(callKey{}, false, true)
	x.s.stuckCallReturned(healthy)
	start := x.now
	for x.left() > 0 && x.step() {
	}
	if n := x.left(); n != 0 || !x.now.Equal(start) {
		t.Errorf("%d healthy items are left after %v, want none at once", n, x.now.Sub(start))
	}
}

// TestSuspects_RetriesDuringAnOutage proves (e) for calls that never
// return: whenever the device comes back, the next retry is no further away
// than the outage has lasted, or 10 timeouts, until the retries stated in
// suspects.go are used up; and one that is answered brings back every item
// at once.
func TestSuspects_RetriesDuringAnOutage(t *testing.T) {
	for _, tc := range []struct{ dead, n, retries int }{{1, 1, 17}, {1, 1000, 15}, {3, 1000, 13}, {10, 1000, 5}, {1000, 1000, 16}} {
		x := newSearch(t, tc.n, every(tc.n, tc.dead))
		x.poll(x.items...)
		for x.left() > 0 {
			x.step()
		}
		retries := 0
		for {
			items, due := x.s.nextTest(x.now)
			if items == nil {
				break
			}
			if lag, outage := due.Sub(x.now), x.now.Sub(testEpoch); lag > max(outage, 10*time.Second) {
				t.Errorf("%d of %d dead: after %v the next retry is %v away", tc.dead, tc.n, outage, lag)
			}
			x.step()
			retries++
		}
		t.Logf("%d of %d dead: %d retries within %d timeouts", tc.dead, tc.n, retries, x.timeouts())
		if retries < tc.retries {
			t.Errorf("%d of %d dead: %d retries, want %d", tc.dead, tc.n, retries, tc.retries)
		}
	}

	// The device is back, the old calls stay stuck.
	x := newSearch(t, 100, every(100, 5))
	x.poll(x.items...)
	for range 300 {
		if x.stuck() < 12 {
			x.step()
		}
	}
	clear(x.dead)
	_, due := x.s.nextTest(x.now)
	for len(x.s.suspects.queue) > 0 && x.step() {
	}
	if len(x.s.suspects.queue) > 0 || !x.now.Equal(due) {
		t.Errorf("%d suspects are left %v after the first answer", len(x.s.suspects.queue), x.now.Sub(due))
	}
}

// TestSuspects_CallsLast: the calls that find out when an outage is over
// must not be used up right at its beginning, least of all if nothing
// answers.
func TestSuspects_CallsLast(t *testing.T) {
	for _, tc := range []struct{ dead, n, timeouts int }{
		{1, 1, 100000}, {1, 1000, 30000}, {10, 100, 100}, {50, 1000, 100}, {1000, 1000, 60000},
	} {
		x := newSearch(t, tc.n, every(tc.n, tc.dead))
		x.poll(x.items...)
		for x.step() {
		}
		if x.timeouts() < tc.timeouts {
			t.Errorf("%d of %d dead: no test is left after %d timeouts, want at least %d", tc.dead, tc.n, x.timeouts(), tc.timeouts)
		}
	}
}

// TestSuspects_DeadItemsTakeTurns: dead items can be on different devices.
// Each is retried as often as the others, and if one answers, the next is
// asked at once.
func TestSuspects_DeadItemsTakeTurns(t *testing.T) {
	x := newSearch(t, 10, every(10, 3))
	x.poll(x.items...)
	for x.left() > 0 {
		x.step()
	}
	turns := map[*itemState]int{}
	for range 6 {
		items, _ := x.s.nextTest(x.now)
		turns[items[0]]++
		x.step()
	}
	for it, n := range turns {
		if n != 2 {
			t.Errorf("one of three dead items had %d of 6 turns", n)
		}
		delete(x.dead, it)
	}
	x.s.suspects.hungInRow = 0 // or all would be read together
	x.step()
	back := x.now
	for len(x.s.suspects.queue) > 0 && x.step() {
	}
	if !x.now.Equal(back) {
		t.Errorf("the others were retried %v after the first had answered", x.now.Sub(back))
	}
}

// TestSuspects_NewHangIsLookedIntoAtOnce, however long the wait has become
// for items that hung before.
func TestSuspects_NewHangIsLookedIntoAtOnce(t *testing.T) {
	x := newSearch(t, 100, append(block(50, 50), 60))
	x.poll(x.items[:50]...)
	for range 10 {
		x.step()
	}
	if _, due := x.s.nextTest(x.now); due.Sub(x.now) < 100*time.Second {
		t.Fatalf("the next test is due in %v; this test proves nothing", due.Sub(x.now))
	}
	x.poll(x.items[50:]...)
	if _, due := x.s.nextTest(x.now); due.After(x.now) {
		t.Errorf("the next test is due in %v, want at once", due.Sub(x.now))
	}
}

// TestSuspects_BackendThatHonoursItsContext proves (b): hung reads that
// return at their timeout cost nothing but that, and dead items are retried
// at their sampling rate for ever.
func TestSuspects_BackendThatHonoursItsContext(t *testing.T) {
	x := newSearch(t, 1000, every(1000, 100))
	x.honours = true
	x.poll(x.items...)
	for x.left() > 0 {
		x.step()
	}
	if x.timeouts() > 160 {
		t.Errorf("100 of 1000 dead items were told apart after %d timeouts", x.timeouts())
	}
	for range 1000 {
		before := x.now
		if !x.step() || x.now.Sub(before) > time.Second+time.Millisecond {
			t.Fatal("a dead item is not retried at its sampling rate")
		}
	}
	if running, stuck := x.s.callGate.counts(); running != 0 || stuck != 0 {
		t.Errorf("%d calls are counted, %d of them as stuck", running, stuck)
	}
}

// TestSuspects_SlowReads: with reads that take a noticeable part of a
// timeout, one for every item would take longer than everything else. If
// the backend honours its context, a hung read costs no more than its
// timeout, so that reading several at once is worth trying. If not, it is
// not done, and (c) holds as ever.
func TestSuspects_SlowReads(t *testing.T) {
	for _, tc := range []struct {
		dead    int
		work    time.Duration
		honours bool
		within  int
	}{
		{1, 0, true, 3}, {10, 0, true, 15}, // as without groups
		{1, 20 * time.Millisecond, true, 25}, {1, 100 * time.Millisecond, true, 25}, {1, 200 * time.Millisecond, true, 40},
		{1, 400 * time.Millisecond, true, 45},
		{10, 100 * time.Millisecond, true, 90},
		{1, 100 * time.Millisecond, false, 110},
	} {
		x := newSearch(t, 1000, every(1000, tc.dead))
		x.honours, x.work = tc.honours, tc.work
		x.poll(x.items...)
		for x.left() > 0 {
			if !x.step() {
				t.Fatal("no test is left")
			}
		}
		t.Logf("%d dead, %v per read, honours=%v: %d tests, %d timeouts", tc.dead, tc.work, tc.honours, x.tests, x.timeouts())
		if x.timeouts() > tc.within {
			t.Errorf("%d dead, %v per read: %d timeouts, want at most %d", tc.dead, tc.work, x.timeouts(), tc.within)
		}
		if !tc.honours && x.stuck() != tc.dead+2 {
			t.Errorf("%d calls are stuck, want %d", x.stuck(), tc.dead+2)
		}
	}
}

// TestSuspects_GroupsFitTheTimeout: a read of several items can be too large
// to be answered in time although each of them is well. That is found out by
// trying, but must not be tried over and over: such a read says nothing about
// the items, and each costs a whole timeout. If one of its items turns out
// to be dead, that explains it, and says nothing against the size.
func TestSuspects_GroupsFitTheTimeout(t *testing.T) {
	for _, dead := range []int{0, 5} {
		x := newSearch(t, 1000, every(1000, dead))
		x.honours, x.perItem = true, 50*time.Millisecond // at most 20 items in time
		x.poll(x.items...)
		most, tooLarge := 0, 0
		for x.left() > 0 {
			items, _ := x.s.nextTest(x.now)
			if n := len(items); n < len(x.s.suspects.queue)-dead { // not the one of all
				if n > 20 {
					tooLarge++
				} else {
					most = max(most, n)
				}
			}
			x.step()
		}
		t.Logf("%d dead: %d tests, %d timeouts, %d of them too large", dead, x.tests, x.timeouts(), tooLarge)
		if most < 10 {
			t.Errorf("%d dead: up to %d items were read at once, want most of the 20 that fit", dead, most)
		}
		if tooLarge > 1+dead {
			t.Errorf("%d dead: %d reads were of more items than fit, want at most %d", dead, tooLarge, 1+dead)
		}
	}
}

// TestSuspects_ReservedCalls: tests stop while there are still calls left
// for what they are reserved for.
func TestSuspects_ReservedCalls(t *testing.T) {
	x := newSearch(t, 30, block(30, 30))
	x.poll(x.items...)
	stuck := func(n int) {
		for x.stuck() < n {
			x.read(x.items[:1], false)
		}
	}
	x.s.suspects.all = true
	stuck(searchCalls - 1)
	if items, _ := x.s.nextTest(x.now); len(items) != 30 {
		t.Errorf("%d items in the test of all", len(items))
	}
	stuck(searchCalls)
	if items, _ := x.s.nextTest(x.now); len(items) != 1 {
		t.Errorf("a test of %d items although calls are scarce", len(items))
	}
	x.items[7].returned = true
	stuck(maxCallsPerSubscription - 4)
	if items, _ := x.s.nextTest(x.now); len(items) != 1 || items[0] != x.items[7] {
		t.Errorf("tested next: %v, want the item whose call has returned", items)
	}
	stuck(maxCallsPerSubscription - 3)
	if items, _ := x.s.nextTest(x.now); items != nil {
		t.Error("a test would use a call that healthy items need")
	}
}

// TestSuspects_LateReturnConcernsItsOwnItems: a slow item whose read
// returns shortly after its timeout, again and again, must not have a dead
// one tested each time.
func TestSuspects_LateReturnConcernsItsOwnItems(t *testing.T) {
	m := newTestManager(newFakeReader(), clocktest.New(testEpoch), Config{ReapInterval: time.Hour, PollTimeout: time.Second})
	defer shutdownManager(t, m)
	x := newSearch(t, 2, []int{0, 1})
	x.s.mgr, x.s.ctx = m, context.Background()
	dead, slow := x.items[0], x.items[1]
	x.poll(dead)
	x.poll(slow)

	deadTests := 0
	for range 1000 {
		x.s.stuckCallReturned([]*itemState{slow})
		items, due := x.s.nextTest(x.now)
		if len(items) != 1 || due.Sub(x.now) > time.Millisecond {
			t.Fatalf("the next test is of %v at %v, want the slow item at once", items, due)
		}
		if items[0] == dead {
			deadTests++
		}
		x.step()
		if items[0] == slow {
			x.s.callGate.leave(callKey{}, true, true)
		}
	}
	// Doubling waits: 1, 2, 4 ... 512 timeouts.
	if deadTests < 6 || deadTests > 10 {
		t.Errorf("the dead item was tested %d times in %d timeouts", deadTests, x.timeouts())
	}
}

// TestSuspects_ReturnOfAStuckCallEndsTheWait: waits are measured by the
// Manager's clock, which stands still here, so only the return of the call
// can cause the next test.
func TestSuspects_ReturnOfAStuckCallEndsTheWait(t *testing.T) {
	const timeout, rate = 50 * time.Millisecond, time.Millisecond
	fake, r := clocktest.New(testEpoch), newStuckReader()
	m := NewManager(backend.Backend{Reader: r}, fake, nil, nil, Config{ReapInterval: time.Hour, BackendTimeout: 10 * time.Second})
	defer shutdownManager(t, m)
	h := subscribe(t, m, item("a", rate))
	m.mu.RLock()
	s := m.subs[h]
	m.mu.RUnlock()
	m.cfg.BackendTimeout = timeout
	r.kill("a")
	fake.Advance(rate) // returns when the read has been given up
	if code := conditions(t, m, h)["a"]; code != xmlda.ErrTimedOut {
		t.Fatalf("the dead item reports %v", code)
	}
	r.revive()
	for range 5 { // far less than the wait
		fake.Advance(rate)
	}
	if r.count("a") != 1 || r.stuck.Load() != 1 {
		t.Fatalf("the item was tested during its wait: %d reads, %d stuck", r.count("a"), r.stuck.Load())
	}
	r.letGo()
	eventually(t, 5*time.Second, "the return to be noticed", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		// armed alone may mean that the timer is still to be made, by a clock
		// that has moved on by then.
		return s.timer != nil && !s.armedFor.After(fake.Now().Add(rate))
	})
	fake.Advance(rate)
	if code := conditions(t, m, h)["a"]; !code.IsZero() {
		t.Errorf("the item still reports %v one period after its call has returned", code)
	}
}

// TestSuspects_BriefHangNextToADeadItem: the healthy items hang once, all
// together, after an item has been dead for long. Neither that item nor a
// healthy one that is slow in its own test may keep the others waiting.
func TestSuspects_BriefHangNextToADeadItem(t *testing.T) {
	m := newTestManager(newFakeReader(), clocktest.New(testEpoch), Config{ReapInterval: time.Hour, PollTimeout: time.Second})
	defer shutdownManager(t, m)
	for _, stuck := range []int{8, 11, 12, 15} {
		x := newSearch(t, 100, []int{37})
		x.s.mgr, x.s.ctx = m, context.Background()
		x.poll(x.items...)
		for x.left() > 0 || x.stuck() < stuck {
			x.step()
		}
		dead := x.items[37]
		// late makes f's read hang, and return after it was given up.
		late := func(items []*itemState, f func()) {
			x.dead[items[0]] = true
			f()
			delete(x.dead, items[0])
			x.s.callGate.leave(callKey{}, false, true)
			x.s.stuckCallReturned(items)
		}
		healthy := append(slices.Clone(x.items[:37]), x.items[38:]...)
		late(healthy, func() { x.poll(healthy...) })
		slow, _ := x.s.nextTest(x.now)
		late(slow, func() { x.step() })
		start, before := x.now, x.stuck()
		for x.left() > 0 {
			if items, due := x.s.nextTest(x.now); due.After(x.now) && !slices.Contains(items, slow[0]) {
				t.Fatalf("%d calls stuck: %d healthy items have to wait for %v", stuck, x.left(), due.Sub(x.now))
			}
			x.step()
		}
		if x.now.Sub(start) > 10*time.Millisecond || x.stuck() != before || !dead.suspect {
			t.Errorf("%d calls stuck: clearing the healthy items took %v and %d more calls",
				stuck, x.now.Sub(start), x.stuck()-before)
		}
	}
}

// TestSuspects_SlowTestDoesNotEndTheSearch: a healthy item that is slow in
// its test, when calls are getting scarce, makes the others wait only
// until it returns.
func TestSuspects_SlowTestDoesNotEndTheSearch(t *testing.T) {
	m := newTestManager(newFakeReader(), clocktest.New(testEpoch), Config{ReapInterval: time.Hour, PollTimeout: time.Second})
	defer shutdownManager(t, m)
	x := newSearch(t, 100, every(100, 12))
	x.s.mgr, x.s.ctx = m, context.Background()
	x.poll(x.items...)
	for x.stuck() < searchCalls-1 {
		x.step()
	}
	slow, _ := x.s.nextTest(x.now)
	if x.dead[slow[0]] {
		t.Fatal("the next item is a dead one; this test needs a healthy one")
	}
	x.dead[slow[0]] = true
	x.step()
	delete(x.dead, slow[0])
	if _, due := x.s.nextTest(x.now); !due.After(x.now) {
		t.Fatal("the search goes on although calls are scarce")
	}
	x.s.callGate.leave(callKey{}, true, true)
	x.s.stuckCallReturned(slow)
	if items, due := x.s.nextTest(x.now); due.After(x.now) || items[0] == slow[0] {
		t.Errorf("the next test is due in %v, want another item at once", due.Sub(x.now))
	}
}

// TestSuspects_TestOfAllKeepsReturnedItems: a slow item whose call has
// returned is due at its sampling rate. A test of all suspects that hangs
// because of a dead one must not give it that one's wait.
func TestSuspects_TestOfAllKeepsReturnedItems(t *testing.T) {
	m := newTestManager(newFakeReader(), clocktest.New(testEpoch), Config{ReapInterval: time.Hour, PollTimeout: time.Second})
	defer shutdownManager(t, m)
	x := newSearch(t, 2, []int{0, 1})
	x.s.mgr, x.s.ctx = m, context.Background()
	dead, slow := x.items[0], x.items[1]
	x.poll(dead)
	for range 6 { // so that its wait is long
		x.step()
	}
	x.poll(slow)
	delete(x.dead, slow)
	x.s.callGate.leave(callKey{}, false, true)
	x.s.stuckCallReturned([]*itemState{slow})

	x.s.suspects.all = true
	if items, _ := x.s.nextTest(x.now); len(items) != 2 {
		t.Fatalf("the next test is of %d items, want both", len(items))
	}
	x.step()
	if items, due := x.s.nextTest(x.now); items[0] != slow || due.Sub(x.now) > time.Millisecond {
		t.Errorf("the slow item has to wait for %v", due.Sub(x.now))
	}
}

// TestSpread: every item once, and neighbours apart.
func TestSpread(t *testing.T) {
	for _, n := range []int{0, 1, 2, 3, 10, 100, 618, 1000, 1024} {
		items := make([]*itemState, n)
		for i := range items {
			items[i] = &itemState{}
		}
		seen := map[*itemState]bool{}
		for _, it := range spread(items) {
			seen[it] = true
		}
		if len(seen) != n {
			t.Errorf("%d items: %d after spreading", n, len(seen))
		}
	}
}

// ---- against the real clock ----

// isolated reports whether exactly the dead items are failing.
func isolated(t *testing.T, m *Manager, h Handle, dead map[string]bool) bool {
	t.Helper()
	for name, code := range conditions(t, m, h) {
		if code.IsZero() == dead[name] {
			return false
		}
	}
	return true
}

func manyItems(n int, rate time.Duration, dead []int) (items []CreateItemRequest, names []string, isDead map[string]bool) {
	for i := range n {
		items = append(items, item(fmt.Sprint(i), rate))
	}
	isDead = map[string]bool{}
	for _, d := range dead {
		names = append(names, fmt.Sprint(d))
		isDead[fmt.Sprint(d)] = true
	}
	return items, names, isDead
}

// TestSuspects_WholePath: dead items are told apart by real polls, and all
// of them deliver values again soon after the device is back, although every
// old call stays stuck.
func TestSuspects_WholePath(t *testing.T) {
	const timeout, rate = 200 * time.Millisecond, 400 * time.Millisecond
	for _, tc := range []struct{ dead, n int }{{1, 1000}, {3, 1000}, {5, 100}, {10, 100}} {
		t.Run(fmt.Sprintf("%d of %d", tc.dead, tc.n), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newStuckReader()
				m := newStuckManager(t, r, nil, timeout, 32)
				items, names, dead := manyItems(tc.n, rate, every(tc.n, tc.dead))
				h := subscribe(t, m, items...)
				r.kill(names...)
				start := time.Now()
				eventually(t, 60*timeout, "the dead items to be told apart", func() bool { return isolated(t, m, h, dead) })
				outage := time.Since(start)
				r.revive()
				back := time.Now()
				eventually(t, max(outage, 10*timeout)+20*timeout, "every item to recover", func() bool { return isolated(t, m, h, nil) })
				t.Logf("told apart after %v, recovered after %v, %d calls still stuck", outage, time.Since(back), r.stuck.Load())
				if r.stuck.Load() == 0 {
					t.Error("no call is stuck; this test proves nothing")
				}
			})
		})
	}
}

// TestSuspects_SlowReadAfterExhaustion is (d) once more, with real polls.
func TestSuspects_SlowReadAfterExhaustion(t *testing.T) {
	synctest.Test(t, testSuspects_SlowReadAfterExhaustion)
}

func testSuspects_SlowReadAfterExhaustion(t *testing.T) {
	const timeout, rate = 100 * time.Millisecond, 100 * time.Millisecond
	r := newStuckReader()
	m := newStuckManager(t, r, nil, timeout, 32)
	items, names, dead := manyItems(100, rate, []int{37})
	h := subscribe(t, m, items...)
	r.kill(names...)
	eventually(t, 60*timeout, "the dead item to be told apart", func() bool { return isolated(t, m, h, dead) })
	m.mu.RLock()
	s := m.subs[h]
	m.mu.RUnlock()
	for { // what waiting for the remaining retries amounts to
		if _, err := s.callGate.admit(callKey{}, true, time.Now(), telemetry.NoopLogger()); err != nil {
			break
		}
		s.callGate.abandon(callKey{})
	}

	r.pauseOnce(timeout * 3 / 2)
	eventually(t, 60*timeout, "a read of the healthy items", func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.pause == 0
	})
	time.Sleep(2 * timeout) // that read has been given up, and has returned
	eventually(t, 60*timeout, "them to be cleared again", func() bool { return isolated(t, m, h, dead) })
}

// TestSuspects_StallCostsOneSearchItsGroups: a stall that has nothing to do
// with the number of items hits a read of two. The rest of that search does
// without groups, which is slow, but the next one makes them again, whether
// the first dead item is back by then or not.
func TestSuspects_StallCostsOneSearchItsGroups(t *testing.T) {
	for _, back := range []bool{true, false} {
		x := newSearch(t, 1000, nil)
		first, second := spread(x.items)[0], x.items[500]
		x.honours, x.work = true, 100*time.Millisecond
		// clear reads the suspects until all healthy ones are cleared, and
		// returns the size of the largest group. The first group is stalled
		// if stall is set.
		clear := func(stall bool) (largest int) {
			for x.left() > 0 {
				items, due := x.s.nextTest(x.now)
				if n := len(items); n > 1 && n < 400 { // not the one of all
					if stall {
						if n != 2 || !first.dead {
							t.Fatalf("the first group is of %d items, dead item found: %v", n, first.dead)
						}
						stall = false
						x.now = due.Add(time.Second)
						x.s.testHung(items, &pendingCall{finished: true}, x.now)
						continue
					}
					largest = max(largest, n)
				}
				if !x.step() {
					t.Fatal("no test is left")
				}
			}
			return largest
		}
		x.dead[first] = true
		x.poll(x.items...)
		if n := clear(true); n != 0 {
			t.Errorf("a group of %d items after the stall of one of 2: the comments of suspects.go need an update", n)
		}
		if back {
			delete(x.dead, first)
			for x.left() > 0 {
				x.step()
			}
		}
		x.dead[second] = true
		x.poll(slices.DeleteFunc(slices.Clone(x.items), func(it *itemState) bool { return it.suspect })...)
		if n := clear(false); n < 16 {
			t.Errorf("first item back: %v: the next search has groups of up to %d items, want at least 16", back, n)
		}
	}
}
