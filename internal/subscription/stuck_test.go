package subscription

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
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
	pause   time.Duration // how long the next read of several items takes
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

// pauseOnce makes the next read of several healthy items take d.
func (r *stuckReader) pauseOnce(d time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pause = d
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
	var pause time.Duration
	if !hang && len(items) > 1 {
		pause, r.pause = r.pause, 0
	}
	r.mu.Unlock()
	time.Sleep(pause)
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
	m := NewManager(backend.Backend{Reader: r}, bubbleClock{}, log, nil, Config{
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
		res, err := m.Create(context.Background(), CreateRequest{ReturnValuesOnReply: true, Items: items, SubscriptionPingRate: time.Hour})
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
	// Not every millisecond: in a synctest bubble every look is made, and
	// one at a thousand items costs far more than that.
	pause := max(time.Millisecond, within/400)
	for deadline := time.Now().Add(within); !ok(); time.Sleep(pause) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %v waiting for %s", within, what)
		}
	}
}

// logCounter counts log lines of level Error and Info by message.
type logCounter struct {
	telemetry.Logger
	mu    sync.Mutex
	lines []string
}

func newLogCounter() *logCounter { return &logCounter{Logger: telemetry.NoopLogger()} }

func (l *logCounter) Info(msg string, kv ...any) { l.Error(msg, kv...) }

func (l *logCounter) Error(msg string, kv ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprint(append([]any{msg}, kv...)...))
}

func (l *logCounter) Warn(msg string, kv ...any) { l.Error(msg, kv...) }

// everyLevel also counts the entries of the levels logCounter leaves out.
type everyLevel struct{ *logCounter }

func (l everyLevel) Info(msg string, kv ...any)  { l.Error(msg, kv...) }
func (l everyLevel) Debug(msg string, kv ...any) { l.Error(msg, kv...) }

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
			synctest.Test(t, func(t *testing.T) {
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
		})
	}
}

// TestStuck_OthersKeepTheirRate: the healthy subscriptions next to many
// dead ones are neither refused nor reported as failing, nor slowed down.
func TestStuck_OthersKeepTheirRate(t *testing.T) { synctest.Test(t, testStuck_OthersKeepTheirRate) }

func testStuck_OthersKeepTheirRate(t *testing.T) {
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
func TestStuck_GlobalLimit(t *testing.T) { synctest.Test(t, testStuck_GlobalLimit) }

func testStuck_GlobalLimit(t *testing.T) {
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
	synctest.Test(t, testStuck_RecoversWithinOnePeriod)
}

func testStuck_RecoversWithinOnePeriod(t *testing.T) {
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
	if len(s.suspects.queue) != 0 {
		t.Errorf("%d suspects are left after the recovery", len(s.suspects.queue))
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

// TestCallGate_LogsTheHardLimit: when nothing is admitted any more, that is
// logged as an error, once per outage, although the refusal of repeats has
// been logged long before; and so is its end.
func TestCallGate_LogsTheHardLimit(t *testing.T) {
	log := newLogCounter()
	g := newCallGate("test", 8, 4, 0, 0)
	m := newTestManager(newFakeReader(), clocktest.New(testEpoch), Config{ReapInterval: time.Hour})
	defer shutdownManager(t, m)
	m.log = log
	check := func(when string, repeats, full, over int) {
		t.Helper()
		if a, b, c := log.count("refusing backend calls"), log.count("limit of backend calls reached"), log.count("backend calls possible again"); a != repeats || b != full || c != over {
			t.Errorf("%s: logged %d, %d and %d times, want %d, %d and %d", when, a, b, c, repeats, full, over)
		}
	}
	var calls []*pendingCall
	fill := func() {
		for {
			c, err := m.beginCall(callKey{}, false, nil, g)
			if err != nil {
				return
			}
			c.giveUp()
			calls = append(calls, c)
		}
	}
	finish := func(n int) {
		for _, c := range calls[:n] {
			c.finish(opPoll, "")
		}
		calls = calls[n:]
	}
	for outage := range 2 {
		for range 4 {
			c, err := m.beginCall(callKey{}, false, nil, g)
			if err != nil {
				t.Fatal(err)
			}
			c.giveUp()
			calls = append(calls, c)
		}
		if _, err := m.beginCall(callKey{}, true, nil, g); err == nil {
			t.Fatal("a repeat was admitted beyond its limit")
		}
		check("repeats refused", outage+1, outage, outage)
		fill()
		check("full", outage+1, outage+1, outage)
		finish(1)
		fill()
		check("full again after a single call returned", outage+1, outage+1, outage)
		finish(8)
		check("over", outage+1, outage+1, outage+1)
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
func TestCreate_StuckReads(t *testing.T) { synctest.Test(t, testCreate_StuckReads) }

func testCreate_StuckReads(t *testing.T) {
	const timeout = 50 * time.Millisecond
	r, log := newStuckReader(), newLogCounter()
	m := newStuckManager(t, r, log, timeout, 1)
	m.createGate = newCallGate("Subscribe reads", 32, 16, 0, timeout)
	r.kill("dead")
	for i := range 30 {
		// A healthy call counts until its goroutine is gone, which can be
		// a moment after Create has returned.
		eventually(t, 10*time.Second, "the healthy call to leave", func() bool {
			running, stuck := m.createGate.counts()
			return running == stuck
		})
		m.cfg.BackendTimeout = timeout
		_, err := m.Create(context.Background(), CreateRequest{ReturnValuesOnReply: true, Items: []CreateItemRequest{item("dead", time.Hour)}})
		if backend.ErrorCodeFor(err) != xmlda.ErrTimedOut {
			t.Fatalf("Create %d: %v, want an error that maps to E_TIMEDOUT", i, err)
		}
		if refused := errors.Is(err, errCallRefused); refused != (i >= 16) {
			t.Fatalf("Create %d: refused = %v (%v)", i, refused, err)
		}
		// The healthy call must not hang because the machine is busy: its
		// repetition would count as one of a stuck call, and be refused.
		m.cfg.BackendTimeout = 10 * time.Second // nothing else reads it now
		subscribe(t, m, item(fmt.Sprint("ok", i), time.Hour))
	}
	if n := r.stuck.Load(); n != 16 {
		t.Errorf("%d reads are stuck, want 16", n)
	}
	if n := log.count("refusing backend calls"); n != 1 {
		t.Errorf("the refusals were logged %d times, want once", n)
	}
	r.revive()
	r.letGo()
	eventually(t, 5*time.Second, "Subscribe to the revived item", func() bool {
		_, err := m.Create(context.Background(), CreateRequest{ReturnValuesOnReply: true, Items: []CreateItemRequest{item("dead", time.Hour)}})
		return err == nil
	})
}

// TestPoll_WithoutASlotIsReported: a sample that is not taken because all
// MaxConcurrentPolls slots stay occupied must not leave the old value
// looking good.
func TestPoll_WithoutASlotIsReported(t *testing.T) { synctest.Test(t, testPoll_WithoutASlotIsReported) }

func testPoll_WithoutASlotIsReported(t *testing.T) {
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
