package subscription

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/telemetry"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// These tests run against the real clock: what they are about is a backend
// that ignores its context and never returns, which no fake clock can
// make time pass for. With timeouts short enough for a test, a loaded
// machine can delay a healthy read past one. The assertions on healthy
// items therefore allow for some failures and lost samples — far fewer than
// there are if other items' stuck reads get in their way. The limits on
// stuck reads are exact.

// stuckReader hangs in every Read that includes a dead item, without ever
// looking at its context, until release is closed. Other reads return a new
// value each time.
type stuckReader struct {
	mu      sync.Mutex
	dead    map[string]bool
	reads   map[string]int // completed reads per item
	stuck   atomic.Int64
	n       atomic.Int64
	release chan struct{}
}

func newStuckReader() *stuckReader {
	return &stuckReader{dead: map[string]bool{}, reads: map[string]int{}, release: make(chan struct{})}
}

func (r *stuckReader) kill(names ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, n := range names {
		r.dead[n] = true
	}
}

func (r *stuckReader) revive() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.dead = map[string]bool{}
}

func (r *stuckReader) count(name string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reads[name]
}

func (r *stuckReader) Read(_ context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	r.mu.Lock()
	hang := false
	for _, it := range items {
		hang = hang || r.dead[it.Ref.ItemName]
	}
	release := r.release
	r.mu.Unlock()
	if hang {
		r.stuck.Add(1)
		<-release
		r.stuck.Add(-1)
		return nil, errors.New("too late")
	}
	out := make([]backend.Result[backend.ItemSample], len(items))
	r.mu.Lock()
	defer r.mu.Unlock()
	for i, it := range items {
		r.reads[it.Ref.ItemName]++
		out[i].Value = backend.ItemSample{Value: xmlda.NewInt64(r.n.Add(1)), Quality: xmlda.NewGoodQuality(), Timestamp: time.Now()}
	}
	return out, nil
}

// letGo makes every stuck call return and later ones hang anew.
func (r *stuckReader) letGo() {
	r.mu.Lock()
	defer r.mu.Unlock()
	close(r.release)
	r.release = make(chan struct{})
}

// newStuckManager returns a real-clock Manager whose cleanup lets the
// stuck calls go before it waits for them.
func newStuckManager(t *testing.T, r *stuckReader, log telemetry.Logger, timeout time.Duration, polls int) *Manager {
	t.Helper()
	m := NewManager(backend.Backend{Reader: r}, clock.Real{}, log, nil, Config{
		ReapInterval: time.Hour, BackendTimeout: timeout, MaxConcurrentPolls: polls,
	})
	t.Cleanup(func() {
		m.BeginShutdown()
		r.letGo()
		shutdownManager(t, m)
	})
	return m
}

// subscribe creates a subscription to healthy items. On a loaded machine
// even their first read can exceed a timeout as short as these tests use;
// it is then repeated. A refusal is never excused.
func subscribe(t *testing.T, m *Manager, items ...CreateItemRequest) Handle {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; {
		res, err := m.Create(context.Background(), CreateRequest{Items: items, SubscriptionPingRate: time.Hour})
		if err == nil && res.Handle != "" {
			return res.Handle
		}
		if errors.Is(err, errCallRefused) || !errors.Is(err, context.DeadlineExceeded) || time.Now().After(deadline) {
			t.Fatalf("Create: handle %q, err %v", res.Handle, err)
		}
	}
}

func item(name string, rate time.Duration) CreateItemRequest {
	return CreateItemRequest{Ref: backend.ItemRef{ItemName: name}, ClientItemHandle: name, RequestedSamplingRate: rate}
}

// conditions returns every item's present ResultID.
func conditions(t *testing.T, m *Manager, h Handle) map[string]xmlda.ErrorCode {
	t.Helper()
	res, err := m.PolledRefresh(context.Background(), RefreshRequest{Handles: []Handle{h}, ReturnAllItems: true})
	if err != nil {
		t.Fatalf("PolledRefresh: %v", err)
	}
	out := map[string]xmlda.ErrorCode{}
	for _, it := range res.Subscriptions[0].Items {
		if it.HaveSample == it.ResultID.IsError() {
			t.Fatalf("item %+v has both or neither of a value and an error", it)
		}
		out[it.ClientItemHandle] = it.ResultID
	}
	return out
}

// tally counts how often a healthy item was seen failing.
type tally struct{ looks, failed int }

func (c *tally) look(code xmlda.ErrorCode) {
	c.looks++
	if !code.IsZero() {
		c.failed++
	}
}

func (c *tally) check(t *testing.T) {
	t.Helper()
	if c.failed*4 > c.looks {
		t.Errorf("healthy items were reported as failing in %d of %d looks", c.failed, c.looks)
	}
}

// checkRate asserts that got samples in elapsed are about one per rate.
func checkRate(t *testing.T, what string, got int, elapsed, rate time.Duration) {
	t.Helper()
	if want := int(elapsed / rate); got < want*6/10 || got > want*11/10+2 {
		t.Errorf("%s was sampled %d times in %v, want about %d", what, got, elapsed, want)
	}
}

func eventually(t *testing.T, within time.Duration, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(within); !ok(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %v waiting for %s", within, what)
		}
	}
}

// logCounter counts log lines by message.
type logCounter struct {
	telemetry.Logger
	mu    sync.Mutex
	lines []string
}

func newLogCounter() *logCounter { return &logCounter{Logger: telemetry.NoopLogger()} }

func (l *logCounter) Error(msg string, kv ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprint(append([]any{msg}, kv...)...))
}

func (l *logCounter) count(substr string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, line := range l.lines {
		if strings.Contains(line, substr) {
			n++
		}
	}
	return n
}

// TestStuck_BoundedPerSubscription lets one item hang for 600 timeouts. The
// number of reads stuck in the backend must stay under its limit all that
// time, and a faster item of the same subscription must keep its rate: its
// successful reads used to clear the backoff, one more stuck read each.
func TestStuck_BoundedPerSubscription(t *testing.T) {
	const timeout, rate = 5 * time.Millisecond, 10 * time.Millisecond
	for _, mixed := range []bool{false, true} {
		t.Run(fmt.Sprintf("mixed=%v", mixed), func(t *testing.T) {
			t.Parallel()
			r := newStuckReader()
			m := newStuckManager(t, r, nil, timeout, 4)
			items := []CreateItemRequest{item("dead", 14*time.Millisecond)}
			if mixed {
				items = append(items, item("ok", rate))
			}
			h := subscribe(t, m, items...)
			r.kill("dead")
			eventually(t, 5*time.Second, "the dead item to be told apart", func() bool {
				c := conditions(t, m, h)
				return c["dead"] == xmlda.ErrTimedOut && c["ok"].IsZero()
			})

			before, start := r.count("ok"), time.Now()
			var series []int64
			var ok tally
			for range 6 {
				for range 20 {
					time.Sleep(5 * timeout)
					if n := r.stuck.Load(); n > maxCallsPerSubscription {
						t.Fatalf("%d reads are stuck for one subscription, limit %d", n, maxCallsPerSubscription)
					}
					c := conditions(t, m, h)
					ok.look(c["ok"])
					if c["dead"] != xmlda.ErrTimedOut {
						t.Fatalf("the dead item reports %v, want E_TIMEDOUT", c["dead"])
					}
				}
				series = append(series, r.stuck.Load())
			}
			t.Logf("stuck reads after each 100 timeouts: %v", series)
			if mixed {
				ok.check(t)
				checkRate(t, "the healthy item", r.count("ok")-before, time.Since(start), rate)
			}
		})
	}
}

// TestStuck_OthersKeepTheirRate: the healthy subscriptions next to many
// dead ones are neither refused nor reported as failing, nor slowed down.
func TestStuck_OthersKeepTheirRate(t *testing.T) {
	const timeout, rate = 100 * time.Millisecond, 50 * time.Millisecond
	r := newStuckReader()
	m := newStuckManager(t, r, nil, timeout, 2)
	var healthy []Handle
	for i := range 5 {
		healthy = append(healthy, subscribe(t, m, item(fmt.Sprint("ok", i), rate)))
	}
	var dead []string
	for i := range 40 {
		dead = append(dead, fmt.Sprint("dead", i))
		subscribe(t, m, item(dead[i], rate))
	}
	r.kill(dead...)

	// The device dies. Every one of the first reads occupies a slot for a
	// whole timeout, and there are four with those that can be lent: ten
	// timeouts, during which the healthy items may have to wait. That time
	// is limited; once it is over, they must not notice the dead ones.
	died := time.Now()
	eventually(t, 20*time.Second, "every dead item to be read", func() bool {
		return r.stuck.Load() >= int64(len(dead))
	})
	if took := time.Since(died); took > 20*timeout {
		t.Errorf("it took %v until every dead item had been read, want about %v", took, 10*timeout)
	}
	eventually(t, 5*timeout, "the healthy items to be good", func() bool { return failing(t, m, healthy...) == 0 })
	for range 2 { // the second time after the device has recovered while the old reads stay stuck
		var ok tally
		before, start := make([]int, len(healthy)), time.Now()
		for i := range healthy {
			before[i] = r.count(fmt.Sprint("ok", i))
		}
		for time.Since(start) < 20*timeout {
			for i, h := range healthy {
				ok.look(conditions(t, m, h)[fmt.Sprint("ok", i)])
			}
			time.Sleep(timeout / 4)
		}
		for i := range healthy {
			name := fmt.Sprint("ok", i)
			checkRate(t, name, r.count(name)-before[i], time.Since(start), rate)
		}
		ok.check(t)
		r.revive()
	}
}

// TestStuck_GlobalLimit fills the limit across all subscriptions with
// distinct dead items. What cannot be read any more says so, the reason is
// logged once, and everything recovers when the calls return.
func TestStuck_GlobalLimit(t *testing.T) {
	const limit = 32
	const timeout, rate = 50 * time.Millisecond, 50 * time.Millisecond
	r, log := newStuckReader(), newLogCounter()
	m := newStuckManager(t, r, log, timeout, 1)
	m.pollGate = newCallGate("polls", limit, limit/2, 4, timeout) // small enough to fill
	healthy := subscribe(t, m, item("ok", rate))
	var dead []string
	for i := range 40 {
		dead = append(dead, fmt.Sprint("dead", i))
		subscribe(t, m, item(dead[i], rate))
	}
	r.kill(dead...)
	eventually(t, 10*time.Second, "the healthy item to report that it is not read", func() bool {
		return conditions(t, m, healthy)["ok"] == xmlda.ErrTimedOut
	})
	for range 20 {
		time.Sleep(timeout)
		if n := r.stuck.Load(); n > limit {
			t.Fatalf("%d reads are stuck, limit %d", n, limit)
		}
	}
	if n := log.count("refusing backend calls"); n != 1 {
		t.Errorf("the refusals were logged %d times, want once", n)
	}

	r.revive()
	r.letGo()
	eventually(t, 5*time.Second, "the healthy item to recover", func() bool {
		return conditions(t, m, healthy)["ok"].IsZero()
	})
	before, start := r.count("ok"), time.Now()
	time.Sleep(30 * rate)
	checkRate(t, "after the recovery, the item", r.count("ok")-before, time.Since(start), rate)
}

// TestStuck_RecoversWithinOnePeriod: the first stuck read that returns ends
// the backoff, however long that has become.
func TestStuck_RecoversWithinOnePeriod(t *testing.T) {
	const timeout, rate = 20 * time.Millisecond, 50 * time.Millisecond
	r := newStuckReader()
	m := newStuckManager(t, r, nil, timeout, 4)
	h := subscribe(t, m, item("a", rate), item("b", rate))
	r.kill("a", "b")
	eventually(t, 10*time.Second, "a few tests to hang", func() bool { return r.stuck.Load() >= 6 })
	r.revive()
	r.letGo()
	start := time.Now()
	eventually(t, 5*time.Second, "both items to recover", func() bool {
		c := conditions(t, m, h)
		return c["a"].IsZero() && c["b"].IsZero()
	})
	// One period plus one timeout, and some room for a loaded machine.
	if took := time.Since(start); took > rate+timeout+500*time.Millisecond {
		t.Errorf("recovery took %v", took)
	}
	m.mu.RLock()
	s := m.subs[h]
	m.mu.RUnlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.incidents) != 0 {
		t.Errorf("%d incidents are left after the recovery", len(s.incidents))
	}
}

// TestSuspects_NarrowDown drives the search for one dead item among a
// thousand by hand: it must end with every other item cleared, within the
// number of hung reads one subscription may have.
func TestSuspects_NarrowDown(t *testing.T) {
	for _, dead := range []int{0, 1, 499, 500, 777, 999} {
		m := &Manager{cfg: Config{PollTimeout: time.Second}}
		s := &subState{mgr: m, callGate: newCallGate("", maxCallsPerSubscription, maxCallsPerSubscription*3/4, 0, 0)}
		items := make([]*itemState, 1000)
		for i := range items {
			items[i] = &itemState{revisedSamplingRate: time.Second}
		}
		hang := func(repeat bool) {
			if _, err := s.callGate.admit(callKey{}, repeat, testEpoch, telemetry.NoopLogger()); err != nil {
				t.Fatalf("dead item %d: the limit was reached before the search ended", dead)
			}
			s.callGate.abandon(callKey{})
		}
		hang(false)
		now := testEpoch
		s.suspect(items, now)
		for {
			inc, g, due := s.nextTest()
			if len(g.items) == 1 && g.items[0] == items[dead] && len(inc.groups) == 1 {
				break
			}
			if due.After(now) {
				now = due
			}
			answers := true
			for _, it := range g.items {
				answers = answers && it != items[dead]
			}
			now = now.Add(time.Second)
			if answers {
				s.testAnswered(inc, g)
			} else {
				hang(true)
				s.testHung(inc, g, now)
			}
		}
		for i, it := range items {
			if it.suspect != (i == dead) {
				t.Fatalf("dead item %d: item %d suspect = %v", dead, i, it.suspect)
			}
		}
		if took := now.Sub(testEpoch); took > time.Minute {
			t.Errorf("dead item %d: the search took %v of backoff at a timeout of 1s", dead, took)
		}
	}
}

// TestSuspects_LateReturnConcernsItsOwnItems: a slow item whose read
// returns shortly after its timeout, again and again, must not have a dead
// one tested each time.
func TestSuspects_LateReturnConcernsItsOwnItems(t *testing.T) {
	m := newTestManager(newFakeReader(), clocktest.New(testEpoch), Config{ReapInterval: time.Hour})
	defer shutdownManager(t, m)
	s := &subState{mgr: m, ctx: context.Background(), callGate: newCallGate("", 24, 18, 0, 0)}
	s.callGate.abandon(callKey{})
	dead, slow := &itemState{}, &itemState{}
	s.suspect([]*itemState{dead}, testEpoch)
	s.suspect([]*itemState{slow}, testEpoch)

	s.stuckCallReturned([]*itemState{slow})
	if d := s.incidents[0].due(s.incidents[0].groups[0]); !d.After(testEpoch) {
		t.Error("the dead item's wait was cut short by another item's read")
	}
	if d := s.incidents[1].due(s.incidents[1].groups[0]); d.After(testEpoch) {
		t.Errorf("the slow item is to be tested at %v, want at once", d)
	}
}

// TestCallGate_ReservesRoomForFirstCalls pins the two limits: repeating a
// stuck call may not use up what a call without that history needs, and
// nothing exceeds the hard limit.
func TestCallGate_ReservesRoomForFirstCalls(t *testing.T) {
	log := newLogCounter()
	g := newCallGate("test", 4, 2, 0, 0)
	k1, k2 := callKey{1}, callKey{2}
	for i := range 2 {
		if _, err := g.admit(k1, false, testEpoch, log); err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
		g.abandon(k1)
	}
	if _, err := g.admit(k1, false, testEpoch, log); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a third call for the same items: %v, want a refusal that maps to E_TIMEDOUT", err)
	}
	if g.repeatPossible() {
		t.Error("repeatPossible contradicts admit")
	}
	for range 2 {
		if _, err := g.admit(k2, false, testEpoch, log); err != nil {
			t.Errorf("a call for other items: %v", err)
		}
	}
	if _, err := g.admit(callKey{3}, false, testEpoch, log); !errors.Is(err, errCallRefused) {
		t.Errorf("beyond the hard limit: %v, want a refusal", err)
	}
	if n := log.count("refusing"); n != 1 {
		t.Errorf("logged %d times, want once per outage", n)
	}
	g.leave(k2, false, false)
	g.leave(k2, false, false)
	g.leave(k1, false, true)
	g.leave(k1, false, true)
	if g.running != 0 || g.stuck != 0 || len(g.stuckBy) != 0 {
		t.Errorf("left over: %+v", g)
	}
	if _, err := g.admit(k1, false, testEpoch, log); err != nil {
		t.Errorf("after the calls returned: %v", err)
	}
}

// TestCallGate_RationsTheLastRepeats: many subscriptions on one dead device
// must not use up all the tests that are left within a short time, and one
// that is answered opens the way for the others.
func TestCallGate_RationsTheLastRepeats(t *testing.T) {
	log := newLogCounter()
	g := newCallGate("test", 100, 10, 4, time.Second)
	now, last := testEpoch, testEpoch
	var gaps []time.Duration
	for g.running < 10 {
		if now.Sub(testEpoch) > time.Hour {
			t.Fatalf("only %d calls were admitted in an hour", g.running)
		}
		for range 5 { // everybody tries at once
			if _, err := g.admit(callKey{}, true, now, log); err == nil {
				g.abandon(callKey{})
				gaps = append(gaps, now.Sub(last))
				last = now
			}
		}
		now = now.Add(time.Second)
	}
	if tail := gaps[7:]; tail[0] < time.Second || tail[1] <= tail[0] || tail[2] <= tail[1] {
		t.Errorf("waits before the last calls: %v, want them to grow", gaps)
	}

	// One stuck call returns; the next test is answered, and so are the
	// others, without any waiting in between.
	g.leave(callKey{}, true, true)
	for i := range 5 {
		repeated, err := g.admit(callKey{}, true, now, log)
		if err != nil || !repeated {
			t.Fatalf("test %d after the recovery: repeated=%v err=%v", i, repeated, err)
		}
		g.leave(callKey{}, true, false)
	}
}

// TestCreate_StuckReads: with no help from its caller, Create returns when
// the backend does not. Repeating it for a dead item is refused in the end,
// and neither that nor its stuck calls affect a Subscribe to another item.
func TestCreate_StuckReads(t *testing.T) {
	const timeout = 50 * time.Millisecond
	r, log := newStuckReader(), newLogCounter()
	m := newStuckManager(t, r, log, timeout, 1)
	m.createGate = newCallGate("Subscribe reads", 32, 16, 0, timeout)
	r.kill("dead")
	for i := range 30 {
		_, err := m.Create(context.Background(), CreateRequest{Items: []CreateItemRequest{item("dead", time.Hour)}})
		if backend.ErrorCodeFor(err) != xmlda.ErrTimedOut {
			t.Fatalf("Create %d: %v, want an error that maps to E_TIMEDOUT", i, err)
		}
		// A healthy call counts until its goroutine is gone, which can be
		// a moment after Create has returned.
		if refused := errors.Is(err, errCallRefused); refused && i < 12 || !refused && i >= 16 {
			t.Fatalf("Create %d: refused = %v (%v)", i, refused, err)
		}
		subscribe(t, m, item(fmt.Sprint("ok", i), time.Hour))
	}
	if n := r.stuck.Load(); n > 16 {
		t.Errorf("%d reads are stuck", n)
	}
	if n := log.count("refusing backend calls"); n != 1 {
		t.Errorf("the refusals were logged %d times, want once", n)
	}
	r.revive()
	r.letGo()
	eventually(t, 5*time.Second, "Subscribe to the revived item", func() bool {
		_, err := m.Create(context.Background(), CreateRequest{Items: []CreateItemRequest{item("dead", time.Hour)}})
		return err == nil
	})
}

// TestPoll_WithoutASlotIsReported: a sample that is not taken because all
// MaxConcurrentPolls slots stay occupied must not leave the old value
// looking good.
func TestPoll_WithoutASlotIsReported(t *testing.T) {
	r := newStuckReader()
	m := newStuckManager(t, r, nil, 20*time.Millisecond, 1)
	m.pollSem <- struct{}{}
	h := subscribe(t, m, item("a", 10*time.Millisecond))
	eventually(t, 5*time.Second, "the missing sample to be reported", func() bool {
		return conditions(t, m, h)["a"] == xmlda.ErrTimedOut
	})
	<-m.pollSem
	eventually(t, 5*time.Second, "polling to resume", func() bool { return conditions(t, m, h)["a"].IsZero() })
}
