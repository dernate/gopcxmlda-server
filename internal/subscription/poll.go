package subscription

import (
	"context"
	"errors"
	"math"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/internal/backendslots"
	"github.com/dernate/gopcxmlda-server/internal/quality"
	"github.com/dernate/gopcxmlda-server/internal/valuecheck"
	"github.com/dernate/gopcxmlda-server/telemetry"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// startRefreshing begins keeping s's items up to date: push-mode if the
// backend's Reader also implements backend.ChangeNotifier, poll-mode
// otherwise (see ADR-015).
// ctx is the caller's request context (Create's), used only to bound how
// long the push-mode handshake waits on the backend — never as the
// subscription's own lifetime, which is s.ctx. key identifies its
// WatchItems call.
func (m *Manager) startRefreshing(ctx context.Context, s *subState, key callKey) {
	if cn, ok := m.backend.Reader.(backend.ChangeNotifier); ok {
		m.startPush(ctx, s, cn, key)
		return
	}
	m.startPolling(s)
}

// startPolling begins (or, on a push-mode fallback, takes over) polling
// for s: every item is first due one tick of the fastest item's rate from
// now, and on its own revisedSamplingRate grid from there on.
func (m *Manager) startPolling(s *subState) {
	s.setFirstDue(m.clock.Now().Add(s.minSamplingRate()))
	s.setPushed(false)
	m.schedulePoll(s)
}

func (s *subState) setPushed(pushed bool) {
	s.mu.Lock()
	s.pushed, s.polling = pushed, !pushed
	s.mu.Unlock()
}

// setFirstDue places every item's first sample at first.
func (s *subState) setFirstDue(first time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, it := range s.items {
		it.mu.Lock()
		it.nextDue = first
		it.mu.Unlock()
	}
}

func (s *subState) minSamplingRate() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	minRate := time.Duration(0)
	for _, it := range s.items {
		if minRate == 0 || it.revisedSamplingRate < minRate {
			minRate = it.revisedSamplingRate
		}
	}
	if minRate <= 0 {
		minRate = time.Second
	}
	return minRate
}

// nextWake returns when s next has something to read, and false if there is
// nothing to wait for: every item is being read or a suspect that cannot
// be tested at present. s.mu must be held.
func (s *subState) nextWake() (time.Time, bool) {
	var next time.Time
	found := false
	earlier := func(t time.Time) {
		if !found || t.Before(next) {
			next, found = t, true
		}
	}
	if !s.polling && !s.pushed {
		return next, false
	}
	for _, it := range s.items {
		if it.reading || it.suspect || s.pushed && !it.wanted {
			continue
		}
		it.mu.Lock()
		earlier(it.nextDue)
		it.mu.Unlock()
	}
	if !s.testing {
		if items, due := s.nextTest(s.mgr.clock.Now()); items != nil {
			earlier(due)
		}
	}
	return next, found
}

// takeIfDue reports whether it is due at now and, if so, moves its
// nextDue on along the item's own sampling grid.
//
// The grid is anchored to when samples were DUE, never to when they
// actually ran. Deriving "due" from the time of the previous read instead
// compared one jittered timestamp with another: a tick that fired a few
// microseconds less late than its predecessor found the item "not due
// yet" and skipped it for a whole interval, which on a real clock lost
// around 40 % of all samples.
//
// An item that has fallen behind by more than a whole interval drops the
// slots it missed and keeps at most one that is immediately due: reading
// the same device several times in a row recovers no missed value, and a
// backend slower than the sampling rate must not build up a backlog.
func (it *itemState) takeIfDue(now time.Time) bool {
	it.mu.Lock()
	defer it.mu.Unlock()
	if now.Before(it.nextDue) {
		return false
	}
	rate := it.revisedSamplingRate
	if rate <= 0 {
		rate = time.Second // the same floor minSamplingRate applies
	}
	it.nextDue = it.nextDue.Add(rate)
	if behind := now.Sub(it.nextDue); behind >= rate {
		it.nextDue = it.nextDue.Add(behind.Truncate(rate))
	}
	return true
}

// schedulePoll arms s's poll timer for the earliest point at which anything
// is due, unless it is armed for that or an earlier one already. No
// goroutine exists while idle, only while a callback executes
// (docs/architecture/subscription-model.md, ADR-015). Not arming it for a
// cancelled or shut-down subscription is the cleanup path.
//
// stopPolling stops the timer on cancellation: an unstopped
// clock.Clock.AfterFunc timer keeps its closure — and through it the whole
// subState and every item's buffered data — reachable until it eventually
// fires, which for a slow sampling rate can be a long time after the
// subscription is already gone.
func (m *Manager) schedulePoll(s *subState) {
	s.mu.Lock()
	next, ok := s.nextWake()
	if !ok {
		s.mu.Unlock()
		return
	}
	m.armPoll(s, next)
}

// armPoll arms s's poll timer for next, unless it is armed for that or an
// earlier time already. s.mu must be held, and is released.
func (m *Manager) armPoll(s *subState, next time.Time) {
	if s.ctx.Err() != nil || s.armed && !s.armedFor.After(next) {
		s.mu.Unlock()
		return
	}
	superseded := s.timer
	s.timer, s.armed, s.armedFor = nil, true, next
	s.armGen++
	gen := s.armGen
	s.mu.Unlock()
	if superseded != nil {
		superseded.Stop()
	}

	// armTimer, not clock.AfterFunc directly: the WaitGroup counter is
	// taken when the timer is armed and released when its callback
	// finishes (or when Stop prevents it), so Manager.Wait cannot return
	// while a poll is pending or in flight. See armTimer's doc comment
	// for why counting from inside the callback was not enough. It takes
	// m.mu, which BeginShutdown holds while taking s.mu, so s.mu must not
	// be held here.
	//
	// max(..., 0) collapses a missed deadline into "fire again
	// immediately"; takeIfDue is what keeps that from turning into a
	// backlog.
	now := m.clock.Now()
	in := max(next.Sub(now), 0)
	t, armed := m.armTimer(in, func() { m.pollTick(s, gen, now.Add(in)) })
	if !armed {
		// The Manager is already shutting down; armTimer declined to take a
		// WaitGroup slot, so there is nothing to stop or record.
		return
	}
	s.mu.Lock()
	current := s.ctx.Err() == nil && s.armGen == gen
	if current && s.armed {
		s.timer = t
	}
	s.mu.Unlock()
	if !current {
		// Cancelled or superseded while this timer was being armed: nothing
		// else holds a reference to it, so stop it here.
		t.Stop()
	}
}

// stopPolling stops s's pending poll timer, if any. Called immediately
// after s.cancel() everywhere a subscription is terminated.
func (s *subState) stopPolling() {
	s.mu.Lock()
	t := s.timer
	s.timer, s.armed = nil, false
	s.armGen++
	s.mu.Unlock()
	if t != nil {
		t.Stop()
	}
}

// pollTick is the callback of the subscription's single shared timer
// (ADR-015: no per-item goroutine/timer), armed for the earliest point any
// one item is due. Only the items actually due are read: each keeps its
// own grid of due times (itemState.nextDue), so a slower item is neither
// read more often than its RevisedSamplingRate promises nor rounded up to
// a multiple of the fastest item's rate.
//
// The timer is armed again before anything is read. The items being read
// are left out until their read is over; the others keep their rate even
// if it hangs.
func (m *Manager) pollTick(s *subState, gen uint64, due time.Time) {
	now := m.clock.Now()
	s.mu.Lock()
	if s.ctx.Err() != nil || s.armGen != gen {
		s.mu.Unlock()
		return
	}
	s.timer, s.armed = nil, false
	var batch []*itemState
	var again time.Time // when the first item of batch is due the next time
	for _, it := range s.items {
		if !it.reading && !it.suspect && (!s.pushed || it.wanted) && it.takeIfDue(now) {
			it.begin(now)
			batch = append(batch, it)
			if next := it.dueAt(); len(batch) == 1 || next.Before(again) {
				again = next
			}
		}
	}
	if len(batch) > 0 {
		for _, it := range s.items {
			if !it.reading && !it.suspect && (!s.pushed || it.wanted) && it.takeIfAlmostDue(now, again) {
				it.begin(now)
				batch = append(batch, it)
			}
		}
	}
	test := s.takeTest(now)
	s.mu.Unlock()

	// How far past its due time this tick actually ran. A subscription
	// promises the client a RevisedSamplingRate, and that promise quietly
	// stops holding once the poll semaphore saturates or the backend slows
	// down — the subscription keeps working, just slower than it said.
	// Nothing else is able to notice that.
	if lag := now.Sub(due); lag > 0 {
		m.metrics.ObservePollLag(lag)
	}
	m.schedulePoll(s)
	if len(batch) > 0 {
		m.pollItems(s, batch)
		m.schedulePoll(s)
	}
	if test != nil {
		m.runTests(s, test)
		m.schedulePoll(s)
	}
}

// runTests makes the test of items, and then those that are due at once.
//
// It keeps its slot from one to the next for up to a timeout: with one test
// for each item, waiting for a slot every time behind the hanging tests of
// other subscriptions took hours. After that, or a test that hung, it is the
// turn of the others, or they would wait for this search to be over.
func (m *Manager) runTests(s *subState, items []*itemState) {
	release, retry := func() {}, false
	defer func() { release() }()
	var since time.Time
	for items != nil {
		s.mu.Lock()
		dead := items[0].dead
		s.mu.Unlock()
		if since.IsZero() || dead != retry || m.clock.Now().Sub(since) >= m.cfg.callTimeout() {
			release()
			var err error
			if release, err = m.testSlot(s, dead); err != nil { // cancelled
				release = func() {}
				s.mu.Lock()
				s.testing = false
				s.mu.Unlock()
				return
			}
			retry, since = dead, m.clock.Now()
		}
		m.testSuspects(s, items)
		s.mu.Lock()
		items = s.takeTest(m.clock.Now())
		s.mu.Unlock()
	}
}

// testSlot takes one of the slots for tests, which are separate because a
// test most likely blocks for a whole timeout. Retries of dead items may
// have only half of them: there can be one from every subscription at any
// time, for as long as a device is gone, and items that may be healthy must
// not wait for those.
func (m *Manager) testSlot(s *subState, retry bool) (release func(), err error) {
	if !retry {
		return m.pollSlot(s, m.testSem, 0)
	}
	releaseRetry, err := m.pollSlot(s, m.retrySem, 0)
	if err != nil {
		return nil, err
	}
	releaseTest, err := m.pollSlot(s, m.testSem, 0)
	if err != nil {
		releaseRetry()
		return nil, err
	}
	return func() { releaseTest(); releaseRetry() }, nil
}

// takeTest returns the items of the next test if that is due and none is in
// flight, for runTests. s.mu must be held.
func (s *subState) takeTest(now time.Time) []*itemState {
	if s.testing || s.ctx.Err() != nil {
		return nil
	}
	items, at := s.nextTest(now)
	if items == nil || now.Before(at) {
		return nil
	}
	s.testing = true
	for _, it := range items {
		it.skipTo(now)
		it.begin(now)
		it.reading = false // testing says it
	}
	return items
}

// earlyFraction of its sampling rate is how much too early an item may be
// read together with one that is due.
const earlyFraction = 10

// takeIfAlmostDue is takeIfDue for an item that will be due within a tenth
// of its rate, called when other items of the subscription are due anyway.
// An item that can wait until those are due again, at again, does.
//
// The client chooses the rates, and without this a thousand slightly
// different ones cost several hundred reads per second: hardly any two
// items are ever due at the same instant. As it is, no item is due again
// for at least a tenth of the fastest item's rate, so a subscription causes
// at most ten reads per period of its fastest item, however many rates it
// has.
//
// The item stays on its own grid of due times. It is sampled early or on
// time, never late, and exactly once per period, so its RevisedSamplingRate
// holds as promised: "Polling at rates faster than this rate is acceptable"
// (§2.5.3, p. 15).
func (it *itemState) takeIfAlmostDue(now, again time.Time) bool {
	return it.dueAt().Before(again) && it.takeIfDue(now.Add(it.revisedSamplingRate/earlyFraction))
}

func (it *itemState) dueAt() time.Time {
	it.mu.Lock()
	defer it.mu.Unlock()
	return it.nextDue
}

// skipTo moves nextDue on along the item's grid until it is after now.
func (it *itemState) skipTo(now time.Time) {
	for it.takeIfDue(now) {
	}
}

// pollItems reads items and records the outcome.
func (m *Manager) pollItems(s *subState, items []*itemState) {
	var hung *pendingCall
	defer m.readOver(s) // last
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, it := range items {
			it.reading = false
		}
		if hung != nil {
			s.suspect(items, hung, m.clock.Now())
		}
	}()
	defer m.recoverBackgroundPanic("pollOnce")

	var results []backend.Result[backend.ItemSample]
	release, err := m.pollSlot(s, m.pollSem, 3*m.cfg.callTimeout())
	if err == nil {
		results, hung, err = m.readForPoll(s, items, false, false)
		release()
	}
	if s.ctx.Err() != nil {
		// Cancelled meanwhile: whatever the read returned (most likely the
		// cancellation itself) says nothing about the items.
		hung = nil
		return
	}
	m.applyRead(s, items, results, err)
}

// testSuspects reads items to find out whether they answer again. The caller
// holds a slot for it.
func (m *Manager) testSuspects(s *subState, items []*itemState) {
	// Within the subscription, a test repeats the read of the item that is
	// stuck. Across all of them only the retry of a dead item counts as a
	// repeat: any other item may well be healthy, and as many subscriptions
	// as there are with a dead item must be able to find that out.
	s.mu.Lock()
	repeat, retry := false, false
	for _, it := range items {
		repeat = repeat || !it.returned
		retry = retry || it.dead && !it.returned
	}
	s.mu.Unlock()
	defer m.readOver(s) // last
	defer func() {
		s.mu.Lock()
		s.testing = false
		s.mu.Unlock()
	}()
	defer m.recoverBackgroundPanic("pollOnce")

	start := m.clock.Now()
	results, hung, err := m.readForPoll(s, items, repeat, retry)
	took := m.clock.Now().Sub(start)
	if s.ctx.Err() != nil {
		return
	}
	// First, so that an item is not read by anybody else until its result
	// has been recorded.
	m.applyRead(s, items, results, err)
	now := m.clock.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case hung != nil:
		s.testHung(items, hung, now)
	case errors.Is(err, errCallRefused), errors.Is(err, backendslots.ErrNotEntered):
		// Nothing was learned about the items. Whether the limit across all
		// subscriptions has room again is cheap to ask.
		s.suspects.notBefore = now.Add(m.cfg.callTimeout())
	default:
		s.testAnswered(items, took)
	}
}

// applyRead records the outcome of a read of items, or of a read that was not
// made (err), in the way of the subscription's mode.
func (m *Manager) applyRead(s *subState, items []*itemState, results []backend.Result[backend.ItemSample], err error) {
	s.mu.Lock()
	pushed := s.pushed
	s.mu.Unlock()
	if pushed {
		m.recordReread(s, items, results, err)
		return
	}
	m.applyPoll(s, items, results, err)
}

// applyPoll records the outcome of a read of items, or of a read that was
// not made (err).
func (m *Manager) applyPoll(s *subState, items []*itemState, results []backend.Result[backend.ItemSample], err error) {
	miscounted := err == nil && len(results) != len(items)
	if miscounted {
		err = errResultCount
	}
	// failed is what every item reports if there is an error.
	//
	// The server then no longer knows the state of any item in the read.
	// That is a change the client must learn about (§2.5.1: "value and/or
	// quality changes"): leaving the items alone kept presenting their last
	// value as good for as long as the device stayed unreachable. The same
	// mapping turns this error into a fault for Read and into the item's
	// condition for a push-mode ChangeEvent.Err.
	var failed backend.Result[backend.ItemSample]
	if err != nil {
		failed.ResultID = backend.ErrorCodeFor(err)
	}

	changed := false
	cmp := comparisons{}
	for i, it := range items {
		res := failed
		if err == nil {
			res = results[i]
		}
		if applyUpdateMetered(it, res.Value, res.ResultID, res.DiagnosticInfo, m.cfg.MaxBufferedSamplesPerItem, m.budget, m.metrics, cmp) {
			changed = true
		}
	}
	switch {
	case err == nil:
	case !changed:
		// Logged as a problem when the condition appears, not again on every
		// tick for as long as it lasts.
		m.log.Debug("subscription poll failed", "handle", s.handle.Short(), "resultID", failed.ResultID.Local, "error", err.Error())
	case miscounted:
		m.logResultCount(opPoll, len(items), len(results))
	default:
		m.log.Warn("subscription poll failed", "handle", s.handle.Short(), "resultID", failed.ResultID.Local, "error", err.Error())
	}
	if changed {
		s.notifyChanged()
	}
}

// applyUpdate records one poll/push outcome for it if it represents a
// change worth reporting, buffering it if EnableBuffering is set. It
// reports whether anything changed.
//
// resultID is the backend's per-item condition for this outcome. A
// non-zero one is a change in its own right (the item just became
// unreadable) and is recorded *without* overwriting the last good sample,
// so the client is told what went wrong instead of being handed a blank
// value dressed up as Good quality. A condition that persists across
// polls is reported once, not on every tick; recovery back to a zero
// resultID always counts as a change, since the client must learn the
// item is healthy again.
func applyUpdate(it *itemState, sample backend.ItemSample, resultID xmlda.ErrorCode, diagnosticInfo string, maxBuffer int, budget *sampleBudget) bool {
	return applyUpdateMetered(it, sample, resultID, diagnosticInfo, maxBuffer, budget, nil, nil)
}

// applyUpdateMetered is applyUpdate with somewhere to report discarded
// samples. metrics may be nil (tests, and the direct applyUpdate entry
// point). cmp is shared by the items that are updated together; it may be nil.
func applyUpdateMetered(it *itemState, sample backend.ItemSample, resultID xmlda.ErrorCode, diagnosticInfo string, maxBuffer int, budget *sampleBudget, metrics telemetry.Metrics, cmp comparisons) bool {
	it.mu.Lock()
	defer it.mu.Unlock()
	return it.apply(sample, resultID, diagnosticInfo, maxBuffer, budget, metrics, cmp)
}

// apply is applyUpdateMetered with it.mu held.
func (it *itemState) apply(sample backend.ItemSample, resultID xmlda.ErrorCode, diagnosticInfo string, maxBuffer int, budget *sampleBudget, metrics telemetry.Metrics, cmp comparisons) bool {
	// The subscription was terminated while this update was in flight;
	// its buffers have already been returned to the server-wide budget.
	// Acquiring more here would leak them (see itemState.released).
	if it.released {
		return false
	}

	// The state before the first pending entry, if this becomes it.
	var before update
	if it.enableBuffering && len(it.buffer) == 0 {
		before = it.current()
		before.sample = it.last
	}

	var changed bool
	var u update
	switch {
	// Only a failure means "this outcome carries no usable
	// value". An S_ code is a non-critical exception whose value IS
	// useful (§2.6: "For non-critical exceptions the returned value IS
	// useful, although the client may need to react to an abnormal
	// condition") — the same rule server/itemvalue.go's hasUsableValue
	// applies to Read/Write/Subscribe and create.go applies
	// to a Subscribe's initial read. Treating every non-zero code as
	// "no sample" here silenced an item reporting a persistent S_CLAMP
	// for the whole lifetime of its subscription: the first poll reported
	// the code, and every later one compared equal to it and so counted
	// as unchanged.
	case isFailure(resultID):
		changed = resultID != it.lastResultID
		u = update{resultID: resultID, diagnosticInfo: diagnosticInfo}
	default:
		// Recovering from a reported condition is always a change, even
		// if the value happens to be identical to the last good one.
		// A changed result code is a change in its own right — recovering
		// from an E_ condition, but also moving between S_ codes or in and
		// out of one, which the client must be told about even when the
		// value itself compares equal.
		changed = resultID != it.lastResultID || !it.haveLast ||
			cmp.sampleChanged(it.last, sample, it.band)
		if changed {
			// it.last is the last value REPORTED to the client, not the
			// last value read — that is what a deadband is defined
			// against. Advancing it on a suppressed reading turned the
			// deadband into a rate-of-change filter: with a drift of half
			// the band per poll, every single step compares against
			// the previous reading, stays under the band, and the value
			// walks any distance without the client ever being told.
			//
			// With no deadband this is behaviorally identical to the
			// unconditional assignment, since "unchanged" then means the
			// values compare equal anyway.
			it.last = sample
		}
		it.haveLast = true
		it.cached = sample
		if at := timeOf(sample, it.newest); at.After(it.newest) {
			it.newest = at
		}
		u = update{sample: sample, haveSample: true, resultID: resultID, diagnosticInfo: diagnosticInfo}
	}
	it.lastResultID = resultID
	it.lastDiagnosticInfo = diagnosticInfo
	if !changed {
		return false
	}
	u.at = it.newest
	if it.enableBuffering {
		if len(it.buffer) == 0 {
			it.base = before
		}
		it.store(append(it.buffer, u), maxBuffer, budget, metrics)
	} else {
		it.buffer = []update{u} // only the latest value; outside the budget
	}
	return true
}

// store makes next, which is not empty, the pending changes of it, an item
// with EnableBuffering, within the buffer limits. next is in the order of
// delivery and may share its array with it.buffer. it.mu must be held.
func (it *itemState) store(next []update, maxBuffer int, budget *sampleBudget, metrics telemetry.Metrics) {
	if growth := int64(len(next) - len(it.buffer)); growth <= 0 {
		budget.release(-growth)
	} else if !budget.take(growth) {
		// The server-wide buffered-sample budget is exhausted
		// (Config.MaxTotalBufferedSamples). Collapse to the Latest Changed
		// Value — the one entry REQ-SUBSCRIPTION-007 retains regardless of
		// any limit — and flag any loss so the next reply carries
		// DataBufferOverflow. Degrading this item rather than refusing the
		// update keeps change delivery working under memory pressure; the
		// alternative is a subscription that silently goes stale.
		switch n := int64(len(it.buffer)); {
		case n > 1:
			budget.release(n - 1)
		case n == 0:
			budget.add(1)
		}
		if dropped := len(next) - 1; dropped > 0 {
			// Only then is anything lost: an item whose buffer was empty
			// still delivers its one change.
			it.overflowed = true
			if metrics != nil {
				metrics.IncDroppedSamples(dropped)
			}
		}
		if len(next) > 1 {
			it.base = next[len(next)-2]
		}
		it.buffer = []update{next[len(next)-1]}
		return
	}
	it.buffer = next
	if over := len(it.buffer) - maxBuffer; over > 0 {
		// Oldest purged first; the Latest Changed Value (the most recent
		// entry) is always retained (REQ-SUBSCRIPTION-007).
		it.base = it.buffer[over-1]
		it.buffer = it.buffer[over:]
		budget.release(int64(over))
		it.overflowed = true
		if metrics != nil {
			metrics.IncDroppedSamples(over)
		}
	}
}

// owe records the item's present value as a change, whatever it is. since is
// from Manager.waits.
func (it *itemState) owe(since uint64, maxBuffer int, budget *sampleBudget, metrics telemetry.Metrics) {
	it.mu.Lock()
	defer it.mu.Unlock()
	it.waitsSince, it.haveLast = since, false
	it.apply(it.cached, it.lastResultID, it.lastDiagnosticInfo, maxBuffer, budget, metrics, nil)
}

// oweFirst puts first, the value the item was created with, before the changes
// recorded since. The item's reference for changes is first already.
func (it *itemState) oweFirst(first update, since uint64, maxBuffer int, budget *sampleBudget, metrics telemetry.Metrics) {
	it.mu.Lock()
	defer it.mu.Unlock()
	if it.released {
		return
	}
	it.waitsSince = since
	first.notAfter(it.floor)
	switch {
	case !it.enableBuffering:
		if len(it.buffer) == 0 {
			it.buffer = []update{first}
		}
	case len(it.buffer) == 0:
		budget.add(1) // like any latest value, whatever the budget is
		it.buffer = []update{first}
	case len(it.buffer) < maxBuffer && budget.acquire():
		it.buffer = append([]update{first}, it.buffer...)
	default: // the oldest goes first
		it.base = first
		it.overflowed = true
		if metrics != nil {
			metrics.IncDroppedSamples(1)
		}
	}
}

// arrayExceedsDeadband applies the deadband element-wise to two numeric
// arrays of the same shape, reporting whether any element crossed it. The
// second return value is false when this comparison does not apply — the
// values are not both numeric arrays, or their lengths differ, in which
// case a changed shape is a change in its own right and the caller's
// ordinary comparison decides.
func arrayExceedsDeadband(prev, next xmlda.Value, band float64) (changed, applicable bool) {
	pa, err := prev.Array()
	if err != nil {
		return false, false
	}
	na, err := next.Array()
	if err != nil {
		return false, false
	}
	if pa.ElemType() != na.ElemType() || pa.Len() != na.Len() {
		return false, false
	}
	pv, pok := pa.NumericFloat64s()
	nv, nok := na.NumericFloat64s()
	if !pok || !nok {
		return false, false
	}
	for i := range pv {
		if scalarExceedsDeadband(pv[i], nv[i], band) {
			return true, true
		}
	}
	return false, true
}

// scalarExceedsDeadband is the single-value deadband rule, shared by the
// scalar and the element-wise array comparison so the two can never
// disagree: "'Uninteresting' value changes are those which are less than the
// Deadband" (§2.5.3, p.17).
//
// NaN compares false against everything, so it cannot take part in that. A
// transition into or out of it is a change, two in a row are none.
func scalarExceedsDeadband(pf, nf, band float64) bool {
	pNaN, nNaN := math.IsNaN(pf), math.IsNaN(nf)
	if pNaN || nNaN {
		return pNaN != nNaN
	}
	return pf != nf && math.Abs(nf-pf) >= band
}

// comparisons are the arrays that have been compared since it was made, with the
// outcome. It is for the items that get their samples at the same time.
//
// An array can have any number of elements, and a client can subscribe to the
// same item as often as the limits allow. Without this, each of them cost a
// comparison of its own. As it is, the work for a poll does not grow with the
// number of items that get the same array and had the same one before. A backend
// that makes a new array for every result has done as much work as it causes.
//
// nil remembers nothing.
type comparisons map[comparison]bool

type comparison struct {
	prev, next any // valuecheck.ElementsOf
	band       float64
}

// valueChanged is sampleChanged for the values alone, both of which are sent.
func (c comparisons) valueChanged(prev, next *xmlda.Value, band float64) bool {
	key := comparison{valuecheck.ElementsOf(prev), valuecheck.ElementsOf(next), band}
	if c == nil || key.prev == nil || key.next == nil {
		return valueChanged(*prev, *next, band)
	}
	changed, known := c[key]
	if !known {
		changed = valueChanged(*prev, *next, band)
		c[key] = changed
	}
	return changed
}

func sampleChanged(prev, next backend.ItemSample, band float64) bool {
	return comparisons(nil).sampleChanged(prev, next, band)
}

// sampleChanged reports whether next differs meaningfully from prev: any
// quality change always counts; a change of a numeric value counts if it is no
// smaller than band, which is in the units of the value; any other one counts,
// as all do if band is 0. A value that is not
// sent because of its quality is no value for the client, so what it is does
// not count.
func (c comparisons) sampleChanged(prev, next backend.ItemSample, band float64) bool {
	if prev.Quality.QualityField() != next.Quality.QualityField() ||
		prev.Quality.LimitField() != next.Quality.LimitField() ||
		prev.Quality.VendorField() != next.Quality.VendorField() {
		return true
	}
	if sent := valueIsSent(next); !sent || !valueIsSent(prev) {
		return sent != valueIsSent(prev)
	}
	return c.valueChanged(&prev.Value, &next.Value, band)
}

func valueChanged(prev, next xmlda.Value, band float64) bool {
	if prev.Equal(next) {
		return false // whatever the band, and without converting an array for it
	}
	if band > 0 {
		// §3.5.1: "The deadband will also apply to array types. The entire
		// array is returned if any array element exceeds the deadband
		// threshold." Falling through to a plain equality comparison for
		// arrays meant a deadbanded client got every single element change
		// — the exact flood it had asked the server to suppress.
		if changed, ok := arrayExceedsDeadband(prev, next, band); ok {
			return changed
		}
		pf, pok := prev.NumericAsFloat64()
		nf, nok := next.NumericAsFloat64()
		if pok && nok {
			return scalarExceedsDeadband(pf, nf, band)
		}
	}
	return true
}

// isFailure reports whether an outcome with code c is a failure of the item, so
// that what sample comes with it is not to be used. It is the opposite of
// hasUsableValue in package server.
func isFailure(c xmlda.ErrorCode) bool { return !c.IsZero() && !c.IsSuccess() }

// valueIsSent reports whether a client gets sample's value. It is the rule
// of the function of the same name in package server, which builds the reply.
func valueIsSent(sample backend.ItemSample) bool {
	return sample.Value.IsValid() && !sample.Value.IsNil() && quality.ResolveValuePresence(sample.Quality, true)
}
