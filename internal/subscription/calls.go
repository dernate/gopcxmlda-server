package subscription

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"runtime/debug"
	"sync"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/internal/backendslots"
	"github.com/dernate/gopcxmlda-server/telemetry"
)

// Backend calls made on behalf of subscriptions.
//
// A context deadline is a request to stop, not a mechanism that stops
// anything: a backend blocked in a device library returns when it likes,
// or never. Every call this package makes therefore runs on a goroutine of
// its own (callBackend), which its caller stops waiting for when the
// context ends. The abandoned call keeps running — Go cannot stop it — so
// every one of them passes a callGate, which counts it until the backend
// has really returned.

// maxRangeWait is the longest that a Subscribe waits for engineering unit
// ranges.
const maxRangeWait = 2 * time.Second

// Operation names for telemetry.
const (
	opSubscribe = "Subscribe"
	opPoll      = "SubscriptionPoll"
)

// The hard limits on calls that are inside the backend at the same time,
// abandoned ones included. They hold however long the backend stays stuck.
const (
	// callsPerPollSlot times Config.MaxConcurrentPolls is the limit on the
	// polls of all subscriptions together. High, because it has to leave
	// room for one stuck read of every subscription on a dead device, and
	// such a call costs little more than a parked goroutine.
	callsPerPollSlot = 128
	// minPollCalls is the least that limit can be. What it protects is the
	// memory of the process, which does not depend on MaxConcurrentPolls: a
	// value of 1, for a slow device, is no reason to give up on 130
	// subscriptions already. 4096 abandoned reads of 1000 items take about 30
	// MiB, not counting what the backend itself keeps for each.
	minPollCalls = 4096
	// maxCreateCalls is the limit on Subscribe's own reads, and once more on
	// the optional calls it can do without (ReviseSamplingRates, WatchItems).
	// They are separate so that none of these uses up what another one needs.
	maxCreateCalls = 1024
	// maxRangeCalls is the limit on the calls for engineering unit ranges
	// (Manager.deadbands). Low, because a Subscribe loses least without one.
	maxRangeCalls = 128
	// lastRepeats is how many of the calls callGate leaves for repeating
	// stuck ones are handed out one at a time.
	lastRepeats = 16
	// maxCallsPerSubscription is the limit on one subscription's polls.
	// Three quarters of it are available to testSuspects; suspects.go says
	// what that is enough for.
	maxCallsPerSubscription = 24
)

// errCallRefused reports that a call was not made because too many earlier
// ones have not returned. It is a context.DeadlineExceeded, so that it is
// reported as E_TIMEDOUT exactly like the calls that caused it.
var errCallRefused = fmt.Errorf("subscription: backend call not attempted, too many earlier calls have not returned: %w",
	context.DeadlineExceeded)

// errNoPollSlot reports that a read was not made because
// Config.MaxConcurrentPolls others were running for three whole callTimeouts.
var errNoPollSlot = fmt.Errorf("subscription: backend call not attempted, too many others are running: %w",
	context.DeadlineExceeded)

// callGate is a hard limit on how many calls may be inside the backend.
//
// A call that repeats one which is still stuck may use only half of the
// limit. The rest is reserved for calls that have no such history: a dead
// device being tried again and again must not take away what the healthy
// ones need.
//
// The last few of that half are rationed: one at a time, and after each
// that does not return the wait for the next doubles. Otherwise many
// subscriptions on one dead device would use them all up within minutes,
// and nobody would be left to notice that it is back.
type callGate struct {
	name        string
	limit       int
	repeatLimit int
	rationed    int           // the last this many below repeatLimit
	base        time.Duration // the first wait between rationed calls

	mu       sync.Mutex
	running  int
	stuck    int             // those of running whose caller has given up
	stuckBy  map[callKey]int // stuck, by what the call was for
	wait     time.Duration
	repeatAt time.Time
	// refused and full say that refusing repeats and reaching limit have been
	// logged, and are not over yet.
	refused, full bool
}

func newCallGate(name string, limit, repeatLimit, rationed int, base time.Duration) *callGate {
	return &callGate{name: name, limit: limit, repeatLimit: repeatLimit, rationed: rationed, base: base,
		stuckBy: map[callKey]int{}}
}

// admit takes a slot, to be returned with leave. repeat says that an
// earlier call for the same thing is stuck; it is implied, and returned as
// true, if one with the same key is, unless that is the zero callKey.
func (g *callGate) admit(key callKey, repeat bool, now time.Time, log telemetry.Logger) (repeated bool, err error) {
	g.mu.Lock()
	limit := g.limit
	repeat = repeat || key != (callKey{}) && g.stuckBy[key] > 0
	if repeat {
		limit = g.repeatLimit
		if limit-g.running <= g.rationed {
			if now.Before(g.repeatAt) {
				g.mu.Unlock()
				return true, errCallRefused
			}
			if g.running < limit {
				// Assume the worst until a call returns in time (leave).
				g.wait = max(g.base, 2*g.wait)
				g.repeatAt = now.Add(g.base + g.wait)
			}
		}
	}
	if g.running < limit {
		g.running++
		g.mu.Unlock()
		return repeat, nil
	}
	logged := &g.full
	if repeat {
		logged = &g.refused
	}
	first, running := !*logged, g.running
	*logged = true
	g.mu.Unlock()
	switch { // once per outage each
	case !first:
	case repeat:
		log.Error("subscription: refusing backend calls that repeat stuck ones, too many have not returned",
			"calls", g.name, "running", running, "limit", limit)
	default:
		log.Error("subscription: limit of backend calls reached, none is made until earlier ones return",
			"calls", g.name, "running", running, "limit", limit)
	}
	return repeat, errCallRefused
}

// logEnd logs that calls are possible again, if reaching the limit has been
// logged. Not before a quarter of the calls has returned, or it could be
// logged with every one. It is not part of leave, which is called with locks
// held that a Logger must not wait for.
func (g *callGate) logEnd(log telemetry.Logger) {
	g.mu.Lock()
	over, running := g.full && g.running <= g.limit-g.limit/4, g.running
	if over {
		g.full = false
	}
	g.mu.Unlock()
	if over {
		log.Info("subscription: backend calls possible again", "calls", g.name, "running", running, "limit", g.limit)
	}
}

// abandon records that the caller of an admitted call has given up on it.
func (g *callGate) abandon(key callKey) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.stuck++
	g.stuckBy[key]++
}

// leave returns the slot of a call that is no longer inside the backend.
// repeated is what admit returned for it.
func (g *callGate) leave(key callKey, repeated, abandoned bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.running--
	if repeated || abandoned {
		g.wait, g.repeatAt = 0, time.Time{} // what used to be stuck answers
	}
	if abandoned {
		g.stuck--
		if g.stuckBy[key]--; g.stuckBy[key] == 0 {
			delete(g.stuckBy, key)
		}
	}
	if g.running <= g.repeatLimit/2 {
		g.refused = false
	}
}

func (g *callGate) counts() (running, stuck int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.running, g.stuck
}

func (g *callGate) stuckCalls() int {
	_, stuck := g.counts()
	return stuck
}

// repeatPossible reports whether admit would accept a repeated call.
func (g *callGate) repeatPossible() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.running < g.repeatLimit
}

// callKey identifies what a call is for: the operation and its items.
type callKey [sha256.Size]byte

func newCallKey(operation string, items []CreateItemRequest) callKey {
	h := sha256.New()
	var buf [1024]byte
	number := func(n int) {
		binary.LittleEndian.PutUint64(buf[:], uint64(n))
		h.Write(buf[:8])
	}
	str := func(s string) {
		number(len(s))
		for len(s) > 0 { // not []byte(s), a copy that may be large
			n := copy(buf[:], s)
			h.Write(buf[:n])
			s = s[n:]
		}
	}
	str(operation)
	for i, it := range items {
		if i > 0 && it.Ref.ItemPath == items[i-1].Ref.ItemPath {
			number(-1) // most often all items have the path of their list
		} else {
			str(it.Ref.ItemPath)
		}
		str(it.Ref.ItemName)
	}
	return callKey(h.Sum(nil))
}

// pendingCall tracks one admitted call until the backend has returned AND
// its caller has stopped waiting, in whichever order.
type pendingCall struct {
	m      *Manager
	key    callKey
	gates  []admission
	onLate func() // runs when the call returns after it was given up

	mu       sync.Mutex
	finished bool
	givenUp  bool
	// notEntered says that the call got no slot of Config.MaxConcurrentBackendCalls
	// and was not made. Set on the call's goroutine before finish.
	notEntered bool
}

type admission struct {
	gate     *callGate
	repeated bool
}

// beginCall admits a call through all of gates, or through none, and takes
// a WaitGroup slot for it, so that Manager.Wait knows about the call even
// after it was abandoned. The caller must run finish when the backend has
// returned.
func (m *Manager) beginCall(key callKey, repeat bool, onLate func(), gates ...*callGate) (*pendingCall, error) {
	requests := make([]admission, len(gates))
	for i, g := range gates {
		requests[i] = admission{g, repeat}
	}
	return m.beginCallAs(key, onLate, requests...)
}

// beginCallAs is beginCall for a call that is a repeat for some gates only:
// repeated in requests is what to pass to admit.
func (m *Manager) beginCallAs(key callKey, onLate func(), requests ...admission) (*pendingCall, error) {
	c := &pendingCall{m: m, key: key, onLate: onLate}
	withdraw := func() {
		for _, a := range c.gates {
			a.gate.leave(key, a.repeated, false)
		}
	}
	for _, r := range requests {
		repeated, err := r.gate.admit(key, r.repeated, m.clock.Now(), m.log)
		if err != nil {
			withdraw()
			return nil, err
		}
		c.gates = append(c.gates, admission{r.gate, repeated})
	}
	// Under m.mu with the shutdown check, for the reason goTracked gives.
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.rootCtx.Err() != nil {
		withdraw()
		return nil, ErrShuttingDown
	}
	m.wg.Add(1)
	return c, nil
}

// finish is called on the call's own goroutine when the backend has
// returned.
//
// panicked is the text of its panic, if it did panic. If nobody waits for the
// call any more, that is logged here.
func (c *pendingCall) finish(operation, panicked string) {
	defer c.m.wg.Done()
	c.mu.Lock()
	c.finished = true
	late := c.givenUp
	for _, a := range c.gates {
		// A call that was not made says nothing about whether stuck ones answer.
		a.gate.leave(c.key, a.repeated && !c.notEntered, late)
	}
	c.mu.Unlock()
	if late && panicked != "" {
		c.m.reportPanic(operation, panicked)
	}
	for _, a := range c.gates {
		a.gate.logEnd(c.m.log)
	}
	if late && c.onLate != nil {
		c.onLate()
	}
}

// giveUp is called by a caller that stops waiting. It reports false if the
// backend has returned by then.
func (c *pendingCall) giveUp() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.finished {
		return false
	}
	c.givenUp = true
	for _, a := range c.gates {
		a.gate.abandon(c.key)
	}
	return true
}

// hasReturned reports, once the caller has stopped waiting, whether the
// backend has returned from the call. If it has not, onLate runs after it
// has. A call that was not given up has returned even if its goroutine has
// not got as far as finish.
func (c *pendingCall) hasReturned() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.finished || !c.givenUp
}

// errGoexit describes a call that did not return and did not panic.
var errGoexit = errors.New("the backend ended the goroutine it was called on (runtime.Goexit)")

// callBackend runs call on its own goroutine and waits for it until ctx is
// done, whether or not the backend respects ctx. The call must have been
// admitted (beginCall).
//
// It is made once it has a slot of Config.MaxConcurrentBackendCalls, which it
// keeps until it has returned. Waiting for that counts against ctx; if ctx is
// done first, call is not run and the error is a backendslots.ErrNotEntered.
//
// If the backend panics, so does callBackend, on the caller's goroutine. It
// does so with a string that includes the stack of the panic itself, which
// nobody could see otherwise, and which any logger can print. Ending the
// goroutine (runtime.Goexit) counts as a panic: the call has no result.
func callBackend[T any](ctx context.Context, c *pendingCall, operation string, call func() (T, error)) (T, error) {
	type result struct {
		v        T
		err      error
		panicked string
	}
	start := c.m.clock.Now()
	defer func() { c.m.metrics.ObserveBackendLatency(operation, c.m.clock.Now().Sub(start)) }()
	done := make(chan result, 1)
	ticket := c.m.calls.Ticket()
	go func() {
		var r result
		returned := false
		defer func() {
			c.notEntered = errors.Is(r.err, backendslots.ErrNotEntered)
			c.finish(operation, r.panicked)
		}()
		defer func() {
			if rec := recover(); rec != nil {
				r = result{panicked: fmt.Sprintf("%v\n%s", rec, debug.Stack())}
			} else if !returned {
				r = result{panicked: fmt.Sprintf("%v\n%s", errGoexit, debug.Stack())}
			}
			done <- r // before finish, so that giveUp's "false" means it is there
		}()
		if r.err = ctx.Err(); r.err == nil {
			if r.err = ticket.Enter(ctx); r.err == nil {
				defer ticket.Release() // first of all, however call ends
				r.v, r.err = call()
			}
		}
		returned = true
	}()

	var r result
	select {
	case r = <-done:
	case <-ctx.Done():
		if ticket.Abandon() {
			// The goroutine finishes c by itself; there is no call to leave behind.
			var zero T
			return zero, backendslots.NotEntered(ctx.Err())
		}
		if c.giveUp() {
			var zero T
			return zero, ctx.Err()
		}
		r = <-done
	}
	if r.panicked != "" {
		panic(r.panicked)
	}
	return r.v, r.err
}

// createCall makes one of Subscribe's own backend calls. A panic in it is
// re-raised here, on the request's goroutine.
func createCall[T any](ctx context.Context, m *Manager, key callKey, gate *callGate, call func(context.Context) (T, error)) (T, error) {
	c, err := m.beginCall(key, false, nil, gate)
	if err != nil {
		var zero T
		return zero, err
	}
	timeout := m.cfg.BackendTimeout
	if _, bounded := ctx.Deadline(); timeout <= 0 && !bounded {
		// Neither the configuration nor the request sets a limit, but
		// waiting forever is not an option.
		timeout = m.cfg.PollTimeout
	}
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	return callBackend(ctx, c, opSubscribe, func() (T, error) { return call(ctx) })
}

// errResultCount reports that a Read did not return one result per item.
//
// Results are matched to items by position alone (backend.Result). With
// one missing or one too many, it is unknowable from which position on
// they are shifted, and using those that are there can deliver one item's
// value, of good quality, as another's. So every item of the call fails,
// as it does for Read and Write.
var errResultCount = errors.New("the backend returned the wrong number of results")

// logResultCount logs an errResultCount with what is needed to find it.
func (m *Manager) logResultCount(operation string, requested, returned int) {
	m.log.Error("backend returned the wrong number of results; failing every item of the call",
		"operation", operation, "requested", requested, "returned", returned)
}

// errPollPanicked is what a poll read that panicked is reported as; the
// panic itself is logged where it is recovered.
var errPollPanicked = errors.New("subscription: the backend panicked")

// readForPoll makes one Read call for s, bounded by callTimeout. repeat and
// repeatOfAll say that the call counts as repeating a stuck one for the
// subscription's own limit and for that of all. If the call ran into the
// timeout, whether or not it returned just then, it is returned as hung, and
// err is set.
func (m *Manager) readForPoll(s *subState, items []*itemState, repeat, repeatOfAll bool) (results []backend.Result[backend.ItemSample], hung *pendingCall, err error) {
	c, err := m.beginCallAs(callKey{}, func() { s.stuckCallReturned(items) },
		admission{s.callGate, repeat}, admission{m.pollGate, repeatOfAll})
	if err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithTimeout(s.ctx, m.cfg.callTimeout())
	defer cancel()
	defer func() {
		// A panicking read is a failed read, and its items must say so like
		// after any other.
		if r := recover(); r != nil {
			m.reportPanic("pollOnce", r)
			results, hung, err = nil, nil, errPollPanicked
		}
	}()
	readItems := make([]backend.ReadRequestItem, len(items))
	for i, it := range items {
		readItems[i] = backend.ReadRequestItem{Ref: it.ref}
	}
	results, err = callBackend(ctx, c, opPoll, func() ([]backend.Result[backend.ItemSample], error) {
		return m.backend.Reader.Read(ctx, readItems)
	})
	// A read that was not made says nothing about its items.
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) && !errors.Is(err, backendslots.ErrNotEntered) {
		hung = c
	}
	return results, hung, err
}

// lendAfter is the fraction of callTimeout after which a read gives back
// its slot, if it may.
const lendAfter = 16

// pollSlot takes one of the MaxConcurrentPolls slots from sem. release
// must be called when the read is over; it may be called more than once.
//
// While calls are stuck, one that is slow to return is likely to be the next
// of those, and it gives its slot back early: otherwise all the
// subscriptions of a device that has just died would, one group of
// MaxConcurrentPolls after the other, block everybody else for a whole
// timeout each.
//
// But it stays inside the backend, and so counts as lent until it is over.
// There are only MaxConcurrentPolls slots to be lent as well. Without that
// limit a single item that hangs, anywhere, would let every read of the
// server into the device at once; one that does them in turn then fails
// them all. The price is that healthy subscriptions wait for a slot, and may
// report E_TIMEDOUT, until every subscription of a dead device has had its
// first hung read: about n/(2*MaxConcurrentPolls) timeouts for n of them.
//
// Together: at most 2*MaxConcurrentPolls reads with a slot from pollSem, and
// MaxConcurrentPolls from testSem, are running and have not timed out.
func (m *Manager) pollSlot(s *subState, sem chan struct{}, wait time.Duration) (release func(), err error) {
	select {
	case sem <- struct{}{}:
	default:
		var expired <-chan time.Time
		if wait > 0 {
			t := time.NewTimer(wait)
			defer t.Stop()
			expired = t.C
		}
		select {
		case sem <- struct{}{}:
		case <-s.ctx.Done():
			return nil, s.ctx.Err()
		case <-expired:
			return nil, errNoPollSlot
		}
	}
	var once sync.Once
	giveBack := func() { once.Do(func() { <-sem }) }
	if sem != m.pollSem || m.pollGate.stuckCalls() == 0 {
		return giveBack, nil
	}
	over := make(chan struct{})
	early := time.AfterFunc(m.cfg.callTimeout()/lendAfter, func() {
		select {
		case m.lentSem <- struct{}{}:
			giveBack()
			<-over
			<-m.lentSem
		case <-over:
		}
	})
	var end sync.Once
	return func() {
		early.Stop()
		end.Do(func() { close(over) })
		giveBack()
	}, nil
}
