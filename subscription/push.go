package subscription

import (
	"context"
	"errors"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// startPush begins push-mode refresh for s using cn: exactly one
// long-lived drain goroutine for the subscription's lifetime — the one
// documented, accepted goroutine cost of push efficiency (ADR-008). It
// falls back to poll-mode if the initial WatchItems call fails.
func (m *Manager) startPush(ctx context.Context, s *subState, cn backend.ChangeNotifier) {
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
	call, err := m.beginCall(m.createGate)
	if err != nil {
		stopWatch()
		// startPolling is a no-op if the reason is a shutdown.
		m.log.Warn("subscription: WatchItems not attempted, falling back to polling",
			"handle", string(s.handle), "error", err.Error())
		m.startPolling(s)
		return
	}
	type watchResult struct {
		ch  <-chan backend.ChangeEvent
		err error
	}
	resCh := make(chan watchResult)
	// beginCall took a WaitGroup slot, which call.finish returns: a backend
	// slower than the wait below leaves this goroutine running past it, and
	// Manager.Wait must still know about it.
	go func() {
		if !call.start() {
			return // given up already, and settle has returned the slot
		}
		defer call.finish()
		res := watchResult{err: errWatchPanicked}
		func() {
			// WatchItems is third-party backend code on a bare goroutine —
			// no net/http per-request recover exists here, so an
			// unrecovered panic would take the whole process down.
			defer m.recoverBackgroundPanic("WatchItems")
			res.ch, res.err = cn.WatchItems(watchCtx, watchItems)
		}()
		select {
		case resCh <- res:
		case <-watchCtx.Done():
			// Nobody is waiting any more. The backend may already be
			// sending, and a send nobody receives would block it: take
			// everything until it closes the channel, as watchCtx tells it
			// to, or until the subscription ends.
			if res.err == nil {
				discardEvents(s.ctx, res.ch)
			}
		}
	}()

	// NewTimer + Stop rather than clock.After: the losing branch's timer
	// would otherwise stay armed for the rest of the wait with nothing
	// left to receive it.
	timeout := m.clock.NewTimer(m.cfg.callTimeout())
	defer timeout.Stop()

	select {
	case res := <-resCh:
		call.delivered()
		if res.err != nil {
			stopWatch()
			m.log.Warn("subscription: WatchItems failed, falling back to polling", "handle", string(s.handle), "error", res.err.Error())
			m.startPolling(s)
			return
		}
		s.setPushed(true)
		// Buffered, so that this goroutine ends even if drainPush has.
		reread := make(chan []backend.Result[backend.ItemSample], 1)
		m.goTracked(func() { reread <- m.rereadWatched(s, items) })
		if !m.goTracked(func() {
			defer stopWatch()
			defer m.recoverBackgroundPanic("drainPush")
			m.drainPush(s, res.ch, byRef, items, reread)
		}) {
			stopWatch()
		}
		return
	case <-timeout.C():
		m.log.Warn("subscription: WatchItems did not respond in time, falling back to polling", "handle", string(s.handle))
	case <-s.ctx.Done():
		// The subscription was cancelled, or the server began shutting
		// down, while waiting on the backend. Not falling through to
		// startPolling matters twice over: this call runs synchronously
		// inside the client's Subscribe request, which would otherwise sit
		// here for the whole wait with nobody left to answer; and a poll
		// chain for an already-cancelled subscription only creates a timer
		// for stopPolling to tear down again.
		stopWatch()
		call.settle()
		return
	case <-ctx.Done():
		// The Subscribe request itself was abandoned (client hung up, or
		// its own deadline elapsed). The subscription lives on — s.ctx is
		// still valid and the handle was already issued — so fall back to
		// poll mode rather than leaving it with no refresh source at all.
		m.log.Warn("subscription: Subscribe request ended while awaiting WatchItems, falling back to polling",
			"handle", string(s.handle))
	}
	stopWatch()
	call.settle()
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
// backend has not sent anything about by then: an event is at least as
// recent as that read, and must not be followed by an older value.
func (m *Manager) drainPush(s *subState, ch <-chan backend.ChangeEvent, byRef map[backend.ItemRef][]*itemState,
	items []*itemState, reread <-chan []backend.Result[backend.ItemSample]) {
	seen := make(map[backend.ItemRef]bool)
	for {
		select {
		case <-s.ctx.Done():
			return
		case ev, ok := <-ch:
			if !ok {
				if s.ctx.Err() == nil {
					m.log.Warn("subscription: push channel closed unexpectedly, falling back to polling", "handle", string(s.handle))
					m.startPolling(s)
				}
				return
			}
			if seen != nil {
				seen[ev.Ref] = true
			}
			m.handlePushEvent(s, ev, byRef)
		case results := <-reread:
			m.applyReread(s, items, results, seen)
			reread, seen = nil, nil
		}
	}
}

// rereadWatched reads s's items once more after their watch has been set
// up. A change that fell between Subscribe's initial read and the start of
// the watch is in neither, and backends are not required to send an
// initial event; without this read, a value that changed in that gap and
// then stayed was never delivered.
func (m *Manager) rereadWatched(s *subState, items []*itemState) []backend.Result[backend.ItemSample] {
	select {
	case m.pollSem <- struct{}{}:
		defer func() { <-m.pollSem }()
	case <-s.ctx.Done():
		return nil
	}
	readItems := make([]backend.ReadRequestItem, len(items))
	for i, it := range items {
		readItems[i] = backend.ReadRequestItem{Ref: it.ref}
	}
	results, err := m.readForPoll(s, readItems)
	if err != nil {
		m.log.Debug("subscription: reading the watched items failed", "handle", string(s.handle), "error", err.Error())
		return nil
	}
	return results
}

// applyReread applies rereadWatched's results to every item not in seen.
// Critical conditions are left out: reporting them is the watch's business,
// and nothing would take back one it does not know about.
func (m *Manager) applyReread(s *subState, items []*itemState, results []backend.Result[backend.ItemSample], seen map[backend.ItemRef]bool) {
	changed := false
	for i, res := range results {
		if i >= len(items) || seen[items[i].ref] || res.ResultID.IsError() {
			continue
		}
		if applyUpdateMetered(items[i], res.Value, res.ResultID, res.DiagnosticInfo, m.cfg.MaxBufferedSamplesPerItem, m.budget, m.metrics) {
			changed = true
		}
	}
	if changed {
		s.notifyChanged()
	}
}

// handlePushEvent processes one backend-supplied ChangeEvent, recovering
// from any panic inside it: this call reaches into third-party backend
// data (docs/backend-implementation.md), and this loop's own goroutine has
// no net/http per-request recover around it, so an unrecovered panic here
// would otherwise crash the whole process rather than just this one event.
func (m *Manager) handlePushEvent(s *subState, ev backend.ChangeEvent, byRef map[backend.ItemRef][]*itemState) {
	defer m.recoverBackgroundPanic("drainPush")
	its, ok := byRef[ev.Ref]
	if !ok {
		return
	}
	// A broken item watch is reported to the client as that item's
	// ResultID on the next SubscriptionPolledRefresh, not merely logged:
	// the client is the only party that can react to one of its subscribed
	// items having gone away, and it cannot do so if the condition never
	// leaves the server's log. backend.ErrorCodeFor is the same mapping
	// the server layer applies to a whole-operation backend error, so a
	// backend signalling e.g. FaultAccessDenied gets E_ACCESS_DENIED here
	// too rather than a flat E_FAIL.
	resultID := xmlda.ErrorCode{}
	if ev.Err != nil {
		resultID = backend.ErrorCodeFor(ev.Err)
		m.log.Warn("subscription: item watch broke",
			"handle", string(s.handle), "resultID", resultID.Local, "error", ev.Err.Error())
	}
	changed := false
	for _, it := range its {
		if applyUpdateMetered(it, ev.Sample, resultID, ev.DiagnosticInfo, m.cfg.MaxBufferedSamplesPerItem, m.budget, m.metrics) {
			changed = true
		}
	}
	if changed {
		s.notifyChanged()
	}
}
