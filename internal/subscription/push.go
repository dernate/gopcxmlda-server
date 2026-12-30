package subscription

import (
	"context"
	"errors"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock"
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
		reread := m.startReread(s, items)
		if !m.goTracked(func() {
			defer stopWatch()
			defer m.recoverBackgroundPanic("drainPush")
			m.drainPush(s, res.ch, byRef, items, reread)
		}) {
			stopWatch()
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
// Meanwhile it takes rereadWatched's result from reread, for the items the
// backend has not sent anything about since that read was started: it must
// not follow an event that may be more recent.
//
// The other way round, events that were still on their way when the read
// was made are dropped (admitEvent), and the items are read once more after
// one sampling period. If the events merely lagged behind, that read finds
// nothing new. If their timestamps are what is wrong — a device whose clock
// is behind the one that stamps its reads — it delivers what they were
// about.
func (m *Manager) drainPush(s *subState, ch <-chan backend.ChangeEvent, byRef map[backend.ItemRef][]*itemState,
	items []*itemState, reread <-chan []backend.Result[backend.ItemSample]) {
	seen := make(map[backend.ItemRef]bool)
	var verify clock.Timer
	var verifyAt <-chan time.Time
	defer func() {
		if verify != nil {
			verify.Stop()
		}
	}()
	arm := func() {
		verify = m.clock.NewTimer(s.minSamplingRate())
		verifyAt = verify.C()
	}
	for {
		select {
		case <-s.ctx.Done():
			return
		case ev, ok := <-ch:
			if !ok {
				if s.ctx.Err() == nil {
					m.log.Warn("subscription: push channel closed unexpectedly, falling back to polling", "handle", s.handle.Short())
					m.startPolling(s)
				}
				return
			}
			switch dropped := m.handlePushEvent(s, ev, byRef); {
			case !dropped:
				if seen != nil {
					seen[ev.Ref] = true
				}
			case verifyAt == nil:
				arm()
			}
		case results := <-reread:
			m.applyReread(s, items, results, seen)
			reread, seen = nil, nil
			s.rereads.Add(1)
		case <-verifyAt:
			if reread != nil {
				arm()
				continue
			}
			verify, verifyAt = nil, nil
			reread, seen = m.startReread(s, items), make(map[backend.ItemRef]bool)
		}
	}
}

// startReread runs rereadWatched in the background.
func (m *Manager) startReread(s *subState, items []*itemState) <-chan []backend.Result[backend.ItemSample] {
	// Buffered, so that the goroutine ends even if drainPush has.
	results := make(chan []backend.Result[backend.ItemSample], 1)
	m.goTracked(func() { results <- m.rereadWatched(s, items) })
	return results
}

// rereadWatched reads s's items once more after their watch has been set
// up. A change that fell between Subscribe's initial read and the start of
// the watch is in neither, and backends are not required to send an
// initial event; without this read, a value that changed in that gap and
// then stayed was never delivered.
func (m *Manager) rereadWatched(s *subState, items []*itemState) []backend.Result[backend.ItemSample] {
	release, err := m.pollSlot(s, m.pollSem, 0)
	if err != nil {
		return nil // cancelled
	}
	defer release()
	results, _, err := m.readForPoll(s, items, false, false)
	if err == nil && len(results) != len(items) {
		m.logResultCount(opPoll, len(items), len(results))
		return nil
	}
	if err != nil {
		m.log.Debug("subscription: reading the watched items failed", "handle", s.handle.Short(), "error", err.Error())
		return nil
	}
	return results
}

// applyReread applies rereadWatched's results to every item not in seen.
// Critical conditions are left out, and so are items that have one:
// reporting them is the watch's business, and nothing would take back one
// it does not know about.
func (m *Manager) applyReread(s *subState, items []*itemState, results []backend.Result[backend.ItemSample], seen map[backend.ItemRef]bool) {
	changed := false
	cmp := comparisons{}
	for i, res := range results {
		if seen[items[i].ref] || isFailure(res.ResultID) || !items[i].expectRead(res.Value) {
			continue
		}
		if applyUpdateMetered(items[i], res.Value, res.ResultID, res.DiagnosticInfo, m.cfg.MaxBufferedSamplesPerItem, m.budget, m.metrics, cmp) {
			changed = true
		}
	}
	if changed {
		s.notifyChanged()
	}
}

// expectRead reports whether a sample obtained by reading a watched item
// may be applied to it, and if so makes admitEvent hold back what is older.
func (it *itemState) expectRead(sample backend.ItemSample) bool {
	it.mu.Lock()
	defer it.mu.Unlock()
	if isFailure(it.lastResultID) || !sample.Timestamp.IsZero() && sample.Timestamp.Before(it.cached.Timestamp) {
		return false
	}
	it.readFloor = sample.Timestamp
	return true
}

// admitEvent decides what becomes of an event for it that sent a sample or,
// if fails, a critical condition, given that the item has also been read: "values for any specific item must be ordered by time
// for that item" (§2.5.4, p. 18), but events may lag behind a read.
//
// An event older than the last read is dropped. As soon as one is not, the
// backend has caught up, and the order of its events is its own business
// again; comparing timestamps any longer would silence an item whose clock
// is set back. With equal timestamps the event is let through: it may be a
// later change within the resolution of the clock, and dropping the last
// one would hide the present value. Without a timestamp there is nothing to
// go by.
//
// floor is the timestamp of the read, for the log, if ok is false.
//
// If the item has reported an error in the meantime, even an old event says
// that this is over. The value then is the one read, which is newer.
func (it *itemState) admitEvent(sent backend.ItemSample, fails bool) (sample backend.ItemSample, floor time.Time, ok bool) {
	it.mu.Lock()
	defer it.mu.Unlock()
	switch ts := sent.Timestamp; {
	case it.readFloor.IsZero() || ts.IsZero():
		return sent, floor, true
	case !ts.Before(it.readFloor):
		it.readFloor = time.Time{}
		return sent, floor, true
	case !fails && isFailure(it.lastResultID):
		return it.cached, floor, true
	}
	return sent, it.readFloor, false
}

// handlePushEvent processes one backend-supplied ChangeEvent, recovering
// from any panic inside it: this call reaches into third-party backend
// data (docs/backend-implementation.md), and this loop's own goroutine has
// no net/http per-request recover around it, so an unrecovered panic here
// would otherwise crash the whole process rather than just this one event.
//
// It reports whether the event was dropped as older than a read.
func (m *Manager) handlePushEvent(s *subState, ev backend.ChangeEvent, byRef map[backend.ItemRef][]*itemState) (dropped bool) {
	defer m.recoverBackgroundPanic("drainPush")
	its, ok := byRef[ev.Ref]
	if !ok {
		return false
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
		sample, floor, ok := it.admitEvent(ev.Sample, isFailure(resultID))
		if !ok {
			dropped = true
			// The client does not get what the event says, so the operator
			// has to be able to find out. A backend whose events are stamped
			// by a clock that is behind that of its Read loses them for as
			// long as that is so.
			m.problems.Log(m.clock.Now(), m.log.Warn, "late event", ev.Ref.ItemPath+" "+ev.Ref.ItemName,
				"subscription: a pushed event was dropped, it is older than a read of the item",
				"handle", s.handle.Short(), "itemPath", ev.Ref.ItemPath, "itemName", ev.Ref.ItemName,
				"eventTimestamp", ev.Sample.Timestamp, "readTimestamp", floor, "behind", floor.Sub(ev.Sample.Timestamp))
			continue
		}
		if applyUpdateMetered(it, sample, resultID, ev.DiagnosticInfo, m.cfg.MaxBufferedSamplesPerItem, m.budget, m.metrics, cmp) {
			changed = true
		}
	}
	if changed {
		s.notifyChanged()
	}
	return dropped
}
