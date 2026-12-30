package subscription

import (
	"context"
	"errors"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/internal/backendslots"
)

// startPush begins push-mode refresh for s using cn: exactly one
// long-lived drain goroutine for the subscription's lifetime — the one
// documented, accepted goroutine cost of push efficiency (ADR-015). It
// falls back to poll-mode if the initial WatchItems call fails.
func (m *Manager) startPush(ctx context.Context, s *subState, cn backend.ChangeNotifier, key callKey) {
	s.mu.Lock()
	items := append([]*itemState(nil), s.items...)
	s.mu.Unlock()

	// byRef maps each backend.ItemRef to every itemState watching it — a
	// client may legally subscribe the same ItemRef under two different
	// ClientItemHandles; a plain map[ItemRef]*itemState would silently
	// keep only the last one, freezing the others at their Create-time
	// value for the subscription's whole lifetime.
	watchItems := make([]backend.WatchRequest, len(items))
	byRef := make(map[backend.ItemRef][]*itemState, len(items))
	for i, it := range items {
		watchItems[i] = backend.WatchRequest{
			Ref:                   it.ref,
			RequestedSamplingRate: it.revisedSamplingRate,
			Deadband:              it.deadband,
		}
		byRef[it.ref] = append(byRef[it.ref], it)
	}

	// cn.WatchItems is a call into third-party backend code with no
	// documented time bound, made while the client's Subscribe request is
	// waiting. The context handed to it must not be a short-lived one:
	// ChangeNotifier's contract ties the returned channel's lifetime to
	// that same ctx ("backend ... must close it when ctx is done"). So the
	// timeout below bounds how long Create WAITS, and watchCtx — a child
	// of s.ctx — is cancelled only if that wait is given up: this
	// subscription polls from then on, and a watch that comes about later
	// has to be told it is not wanted.
	watchCtx, stopWatch := context.WithCancel(s.ctx)
	call, err := m.beginCall(key, false, nil, m.optionalGate)
	if err != nil {
		stopWatch()
		// startPolling is a no-op if the reason is a shutdown.
		m.log.Warn("subscription: WatchItems not attempted, falling back to polling",
			"handle", s.handle.Short(), "error", err.Error())
		m.startPolling(s)
		return
	}
	type watchResult struct {
		ch  <-chan backend.ChangeEvent
		err error
	}
	resCh := make(chan watchResult)
	ticket := m.calls.Ticket()
	// giveUpWatch ends the waiting for WatchItems. The order matters: first
	// the call is kept from being made, if it has not been.
	giveUpWatch := func() {
		entered := !ticket.Abandon()
		stopWatch()
		if entered {
			call.giveUp()
		}
	}
	// A backend slower than the wait below leaves this goroutine running past
	// it, and Manager.Wait must still know about it. call covers only the
	// time inside WatchItems.
	tracked := m.goTracked(func() {
		res := watchResult{err: errGoexit}
		// Deferred, so that it is done also if WatchItems ends the goroutine.
		defer func() {
			select {
			case resCh <- res:
			case <-watchCtx.Done():
				// Nobody is waiting any more. The backend may already be
				// sending, and a send nobody receives would block it: take
				// everything until it closes the channel, as watchCtx tells
				// it to, or until the subscription ends.
				if res.err == nil {
					discardEvents(s.ctx, res.ch)
				}
			}
		}()
		defer call.finish("", "") // a panic has been logged by then
		// WatchItems is third-party backend code on a bare goroutine — no
		// net/http per-request recover exists here, so an unrecovered panic
		// would take the whole process down.
		defer func() {
			if rec := recover(); rec != nil {
				m.reportPanic("WatchItems", rec)
				res.err = errWatchPanicked
			}
		}()
		// The wait below bounds that for a slot, too, by abandoning ticket.
		if err := ticket.Enter(watchCtx); err != nil {
			res.err, call.notEntered = err, true
			return
		}
		defer ticket.Release()
		res.ch, res.err = cn.WatchItems(watchCtx, watchItems)
	})
	if !tracked { // shutting down
		stopWatch()
		call.finish("", "")
		return
	}

	// NewTimer + Stop rather than clock.After: the losing branch's timer
	// would otherwise stay armed for the rest of the wait with nothing
	// left to receive it.
	timeout := m.clock.NewTimer(m.cfg.callTimeout())
	defer timeout.Stop()

	select {
	case res := <-resCh:
		if res.err != nil {
			stopWatch()
			m.log.Warn("subscription: WatchItems failed, falling back to polling", "handle", s.handle.Short(), "error", res.err.Error())
			m.startPolling(s)
			return
		}
		s.setPushed(true)
		s.mu.Lock()
		s.applyCh, s.drainEnded = make(chan func()), make(chan struct{})
		s.mu.Unlock()
		s.readAfterWatch(items, m.clock.Now())
		m.goTracked(func() { m.pollItems(s, items) })
		if !m.goTracked(func() {
			defer close(s.drainEnded)
			defer stopWatch()
			defer m.recoverBackgroundPanic("drainPush")
			m.drainPush(s, res.ch, byRef)
		}) {
			stopWatch()
			close(s.drainEnded)
		}
		return
	case <-timeout.C():
		if ticket.Abandon() {
			m.log.Warn("subscription: WatchItems not called, falling back to polling", "handle", s.handle.Short(),
				"error", ticket.NotEntered(context.DeadlineExceeded).Error())
		} else {
			m.log.Warn("subscription: WatchItems did not respond in time, falling back to polling", "handle", s.handle.Short())
		}
	case <-s.ctx.Done():
		// The subscription was cancelled, or the server began shutting
		// down, while waiting on the backend. Not falling through to
		// startPolling matters twice over: this call runs synchronously
		// inside the client's Subscribe request, which would otherwise sit
		// here for the whole wait with nobody left to answer; and a poll
		// chain for an already-cancelled subscription only creates a timer
		// for stopPolling to tear down again.
		giveUpWatch()
		return
	case <-ctx.Done():
		// The Subscribe request itself was abandoned (client hung up, or
		// its own deadline elapsed). The subscription lives on — s.ctx is
		// still valid and the handle was already issued — so fall back to
		// poll mode rather than leaving it with no refresh source at all.
		if ticket.Abandon() {
			m.log.Warn("subscription: WatchItems not called, falling back to polling", "handle", s.handle.Short(),
				"error", ticket.NotEntered(ctx.Err()).Error())
		} else {
			m.log.Warn("subscription: Subscribe request ended while awaiting WatchItems, falling back to polling",
				"handle", s.handle.Short())
		}
	}
	giveUpWatch()
	m.startPolling(s)
}

// errWatchPanicked is reported for a WatchItems call that panicked; the
// panic itself is logged where it is recovered.
var errWatchPanicked = errors.New("subscription: WatchItems panicked")

// discardEvents receives and drops from ch until it is closed or ctx is
// done.
func discardEvents(ctx context.Context, ch <-chan backend.ChangeEvent) {
	for {
		select {
		case <-ctx.Done():
			return
		case _, ok := <-ch:
			if !ok {
				return
			}
		}
	}
}

// drainPush drains ch until s is cancelled or the backend closes ch,
// whichever comes first — the two conditions documented on
// backend.ChangeNotifier.WatchItems as its exit contract. A close that
// happens for any reason *other* than s.ctx being done (the backend's own
// connection dropping, or an error path on its side) falls back to
// poll-mode instead of silently going stale forever, the same way a
// failed initial WatchItems call already does in startPush.
//
// It also says which of the watched items are to be read (below), and records
// the outcome of those reads, between events: so the result of a read never
// follows an event that has been received while it was being made.
func (m *Manager) drainPush(s *subState, ch <-chan backend.ChangeEvent, byRef map[backend.ItemRef][]*itemState) {
	for {
		select {
		case <-s.ctx.Done():
			return
		case record := <-s.applyCh:
			record()
		case ev, ok := <-ch:
			if !ok {
				if s.ctx.Err() == nil {
					m.log.Warn("subscription: push channel closed unexpectedly, falling back to polling", "handle", s.handle.Short())
					m.startPolling(s)
				}
				return
			}
			late, inOrder := m.handlePushEvent(s, ev, byRef)
			s.heard(inOrder)
			if len(late) > 0 {
				m.askRead(s, late)
			}
		}
	}
}

// The reads of watched items.
//
// The items of a pushed subscription are read once after the watch has been set
// up: a change that fell between Subscribe's initial read and the start of the
// watch is in neither, and backends are not required to send an initial event.
//
// An item of which an event has come late, older than a value already known of
// it (itemState.arrive), is read again one sampling period of its own later:
// that item, no other. If the events merely lagged behind or were out of order,
// an event in order follows, which brings the present value, so that nothing is
// read (heard). If their timestamps are what is wrong — a device whose clock is
// behind the one that stamps its reads — none does, and the read delivers what
// they were about. A read so made that is followed by a late event again has
// not helped much: the next one waits 2, 4, 8 sampling periods and so on, up
// to verifyCap, until an event in order ends that. It matters as well that a
// read returns a value newer than the events still under way, and so makes them
// late: reading whenever one is would go on losing them.
//
// The poll engine makes these reads, of the items that are itemState.wanted,
// and it treats them as it does polled ones: one that does not answer becomes
// a suspect and is read by itself (suspects.go), and one that fails is read
// again no sooner than its sampling rate allows. That goes on for as long as
// the read is needed: until the item has been read once or has had an event in
// order, and while a late event has not been followed up.

// verifyCap is the longest that the read after a late event is put off, unless
// the item's sampling period is longer.
const verifyCap = time.Minute

// recordReread has applyReread run on the goroutine of drainPush, or runs it
// itself if there is none any more.
func (m *Manager) recordReread(s *subState, items []*itemState, results []backend.Result[backend.ItemSample], err error) {
	s.mu.Lock()
	applyCh, drainEnded := s.applyCh, s.drainEnded
	s.mu.Unlock()
	if applyCh == nil {
		m.applyReread(s, items, results, err)
		return
	}
	done := make(chan struct{})
	record := func() {
		defer close(done)
		defer m.recoverBackgroundPanic("drainPush")
		m.applyReread(s, items, results, err)
	}
	select {
	case applyCh <- record:
		<-done
	case <-drainEnded:
		if s.ctx.Err() == nil {
			record()
		}
	}
}

// readAfterWatch marks items, all of a subscription whose watch has just been
// set up, as being read, for pollItems.
func (s *subState) readAfterWatch(items []*itemState, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, it := range items {
		it.wanted, it.unread = true, true
		it.mu.Lock()
		it.nextDue = now
		it.mu.Unlock()
		it.takeIfDue(now)
		it.begin(now)
	}
}

// begin marks it as part of a read that starts at now, after takeIfDue or
// skipTo. The subState's mu must be held.
func (it *itemState) begin(now time.Time) {
	it.reading = true
	it.askedBefore = it.asked
	if !it.unread {
		it.verified++
	}
	it.readAt = now
	it.mu.Lock()
	defer it.mu.Unlock()
	it.began, it.notBefore = readStart{events: it.events, lates: it.lates, late: it.late}, it.nextDue
}

// verifyDue returns when it is to be read for an event that comes late at now:
// a sampling period later, and after reads that late events have followed, no
// sooner than 2, 4, 8 ... periods after the last one, at most verifyCap. The
// subState's mu must be held.
func (it *itemState) verifyDue(now time.Time) time.Time {
	period := it.revisedSamplingRate
	if period <= 0 {
		period = time.Second // as in takeIfDue
	}
	wait := period
	for n := it.verified; n > 0 && wait < verifyCap; n-- {
		wait = min(2*wait, verifyCap)
	}
	return latest(now.Add(period), it.readAt.Add(wait))
}

// askRead asks for the items of s of which an event has just come late to be
// read (verifyDue), those that have failed no sooner than their sampling rate
// allows. Suspects keep to their tests' times.
//
// It does not look at the other items, so that a late event costs no more in a
// large subscription than in a small one.
func (m *Manager) askRead(s *subState, items []*itemState) {
	now := m.clock.Now()
	var next time.Time // the earliest read that this asks for anew
	suspect := false
	s.mu.Lock()
	for _, it := range items {
		it.asked++
		switch {
		case it.suspect:
			suspect = true
		case it.reading:
			// Its end arms the timer (readOver).
			it.setDue(it.verifyDue(now))
		case !it.wanted:
			due := it.verifyDue(now)
			it.setDue(due)
			if due := it.dueAt(); next.IsZero() || due.Before(next) {
				next = due
			}
		}
		it.wanted = true
	}
	switch {
	case suspect:
		s.mu.Unlock()
		m.schedulePoll(s) // when a test is due is for nextTest to say
	case !next.IsZero():
		m.armPoll(s, next)
	default:
		s.mu.Unlock()
	}
}

// setDue sets when it, asked for by askRead, is next to be read. The
// subState's mu must be held.
func (it *itemState) setDue(due time.Time) {
	it.mu.Lock()
	defer it.mu.Unlock()
	if it.failed {
		due = latest(due, it.notBefore)
	}
	it.nextDue = due
}

// heard records that items have had an event in order. That brings their
// present value, so that a read which a late event has asked for is taken back,
// and the waits between such reads start over. The read after the watch has
// been set up is not taken back; but if it fails there is nothing left that it
// would have to make up for.
func (s *subState) heard(items []*itemState) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, it := range items {
		if !it.unread {
			it.verified = 0
			it.askedBefore = it.asked // a read under way need not be repeated
			if !it.reading {
				it.wanted = false
			}
		}
		it.unread = false
		if it.suspect {
			it.wanted = false
		}
	}
}

// applyReread records the outcome of a read of watched items, or of a read that
// was not made (err). A failure changes nothing for the client: what the watch
// says about an item stands.
func (m *Manager) applyReread(s *subState, items []*itemState, results []backend.Result[backend.ItemSample], err error) {
	if err == nil && len(results) != len(items) {
		err = errResultCount
	}
	switch {
	case err == nil:
	// Bounded: they can come back every sampling period, for every
	// subscription of a device.
	case errors.Is(err, backendslots.ErrNotEntered), errors.Is(err, errCallRefused), errors.Is(err, errNoPollSlot):
		m.problems.Log(m.clock.Now(), m.log.Warn, "re-read not called", s.handle.Short(),
			"subscription: Read of the watched items not called", "handle", s.handle.Short(), "error", err.Error())
	default:
		m.problems.Log(m.clock.Now(), m.log.Warn, "re-read", s.handle.Short(),
			"subscription: reading the watched items failed", "handle", s.handle.Short(), "error", err.Error())
	}

	changed := false
	cmp := comparisons{}
	for i, it := range items {
		if err != nil || isFailure(results[i].ResultID) {
			unverified := it.unverified()
			s.mu.Lock()
			needed := unverified || it.unread
			it.failed, it.wanted = true, needed || it.asked != it.askedBefore
			it.mu.Lock()
			it.nextDue = latest(it.nextDue, it.notBefore)
			it.mu.Unlock()
			s.mu.Unlock()
			if needed && err == nil {
				m.problems.Log(m.clock.Now(), m.log.Warn, "re-read item", it.ref.ItemPath+" "+it.ref.ItemName,
					"subscription: a watched item could not be read, it is tried again",
					"handle", s.handle.Short(), "itemPath", it.ref.ItemPath, "itemName", it.ref.ItemName,
					"resultID", results[i].ResultID.Local)
			}
			continue
		}
		new, setBack := it.reread(results[i], m.cfg.MaxBufferedSamplesPerItem, m.budget, m.metrics, cmp)
		changed = changed || new
		s.mu.Lock()
		it.failed, it.unread, it.wanted = false, false, it.asked != it.askedBefore
		s.mu.Unlock()
		if !setBack.IsZero() {
			m.problems.Log(m.clock.Now(), m.log.Warn, "clock set back", it.ref.ItemPath+" "+it.ref.ItemName,
				"subscription: a read of a watched item is older than a value known of it, the item's time goes back",
				"handle", s.handle.Short(), "itemPath", it.ref.ItemPath, "itemName", it.ref.ItemName,
				"readTimestamp", results[i].Value.Timestamp, "previousTimestamp", setBack)
		}
	}
	if changed {
		s.notifyChanged()
	}
}

// readOver ends a read of items of a subscription that has been watched: it
// counts it, once everything about it has been recorded, and arms the timer for
// what it has left to be read. A subscription that has never been watched is
// left alone, its timer is pollTick's business.
func (m *Manager) readOver(s *subState) {
	s.mu.Lock()
	watched, pushed := s.drainEnded != nil, s.pushed
	s.mu.Unlock()
	if !watched {
		return
	}
	// Also after a fallback to polling meanwhile, which found the items being
	// read.
	m.schedulePoll(s)
	if pushed {
		s.rereads.Add(1)
	}
}

// handlePushEvent processes one backend-supplied ChangeEvent, recovering
// from any panic inside it: this call reaches into third-party backend
// data (docs/backend-implementation.md), and this loop's own goroutine has
// no net/http per-request recover around it, so an unrecovered panic here
// would otherwise crash the whole process rather than just this one event.
//
// It returns the items for which the event came late (arrival.late), and those
// for which it did not.
func (m *Manager) handlePushEvent(s *subState, ev backend.ChangeEvent, byRef map[backend.ItemRef][]*itemState) (late, inOrder []*itemState) {
	defer m.recoverBackgroundPanic("drainPush")
	its, ok := byRef[ev.Ref]
	if !ok {
		return nil, nil
	}
	// A broken item watch is reported to the client as that item's
	// ResultID on the next SubscriptionPolledRefresh, not merely logged:
	// the client is the only party that can react to one of its subscribed
	// items having gone away, and it cannot do so if the condition never
	// leaves the server's log. backend.ErrorCodeFor is the same mapping
	// the server layer applies to a whole-operation backend error.
	resultID := ev.ResultID
	if ev.Err != nil && !resultID.IsError() {
		resultID = backend.ErrorCodeFor(ev.Err)
	}
	if isFailure(resultID) {
		cause := ""
		if ev.Err != nil {
			cause = ev.Err.Error()
		}
		// One lost device can break the watch of every item, again and again.
		m.problems.Log(m.clock.Now(), m.log.Warn, "watch", ev.Ref.ItemPath+" "+ev.Ref.ItemName, "subscription: item watch broke",
			"handle", s.handle.Short(), "itemPath", ev.Ref.ItemPath, "itemName", ev.Ref.ItemName,
			"resultID", resultID.Local, "error", cause)
	}
	changed := false
	cmp := comparisons{}
	for _, it := range its {
		a := it.arrive(ev.Sample, resultID, ev.DiagnosticInfo, m.cfg.MaxBufferedSamplesPerItem, m.budget, m.metrics, cmp)
		changed = changed || a.changed
		if a.late {
			late = append(late, it)
		} else {
			inOrder = append(inOrder, it)
		}
		if a.dropped {
			// The client does not get what the event says, so the operator
			// has to be able to find out. A backend whose events are stamped
			// by a clock that is behind that of its Read loses them for as
			// long as that is so.
			m.problems.Log(m.clock.Now(), m.log.Warn, "late event", ev.Ref.ItemPath+" "+ev.Ref.ItemName,
				"subscription: a pushed event was dropped, it is older than a value of the item already put into a reply",
				"handle", s.handle.Short(), "itemPath", ev.Ref.ItemPath, "itemName", ev.Ref.ItemName,
				"eventTimestamp", ev.Sample.Timestamp, "deliveredTimestamp", a.floor, "behind", a.floor.Sub(ev.Sample.Timestamp))
		}
	}
	if changed {
		s.notifyChanged()
	}
	return late, inOrder
}
