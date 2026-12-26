package subscription

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// ErrBusy is returned when one or more requested subscriptions are
// already being polled by another concurrent PolledRefresh call
// (REQ-SUBSCRIPTION-009) — a whole-operation SOAP fault (E_BUSY) at the
// server layer.
var ErrBusy = errors.New("subscription: one or more requested subscriptions are already being polled")

// ErrNoSubscription is returned when none of the requested handles are
// valid (REQ-SUBSCRIPTION-008) — a whole-operation SOAP fault
// (E_NOSUBSCRIPTION) at the server layer.
var ErrNoSubscription = errors.New("subscription: none of the requested handles are valid")

// RefreshRequest is the input to Manager.PolledRefresh.
type RefreshRequest struct {
	Handles []Handle
	// HoldTime is absolute; nil means "return immediately" (the basic
	// polling approach, §2.5.1 — WaitTime is then ignored,
	// REQ-SUBSCRIPTION-005).
	HoldTime       *time.Time
	WaitTime       time.Duration
	ReturnAllItems bool
}

// RefreshItemResult is one item's outcome in a RefreshSubscriptionResult.
type RefreshItemResult struct {
	Ref              backend.ItemRef
	ClientItemHandle string
	// ReqType echoes the type this item was subscribed with, for the
	// server layer's coercion step; nil if the client requested none.
	ReqType *xmlda.QName
	// Sample is meaningful only if HaveSample is true.
	Sample backend.ItemSample
	// HaveSample is false when this entry reports an abnormal condition
	// rather than a value — i.e. whenever ResultID is a critical E_ code.
	// An S_ code is a success-with-caveat that accompanies a usable value
	// (§2.6), so those entries carry both. The server layer must not build
	// a wire Value from Sample when HaveSample is false.
	HaveSample bool
	// ResultID is the item's condition at the time this entry was
	// recorded; the zero ErrorCode means the item was healthy. A non-zero
	// S_ code still leaves HaveSample true.
	ResultID xmlda.ErrorCode
	// DiagnosticInfo is the backend's per-item diagnostic text for this
	// entry, so the server layer can honor
	// RequestOptions.ReturnDiagnosticInfo here exactly as it does for
	// Read and Write.
	DiagnosticInfo string

	item *itemState // whose entry this is; an item's entries are adjacent
}

// RefreshSubscriptionResult is one polled subscription's changed (or, if
// ReturnAllItems, all) items.
type RefreshSubscriptionResult struct {
	Handle Handle
	Items  []RefreshItemResult
}

// RefreshResult is the outcome of PolledRefresh.
type RefreshResult struct {
	// DataBufferOverflow reports that changes were purged from at least
	// one item's buffer. The items concerned carry
	// xmlda.SuccessDataQueueOverflow on one of their entries.
	DataBufferOverflow bool
	InvalidHandles     []Handle
	Subscriptions      []RefreshSubscriptionResult

	drained []drainedItem // to be put back if r is not delivered
	purged  int           // changes given up by KeepLatest
}

// KeepLatest reduces r to the last entry of each item, for a reply that has
// no room for all of them. It reports false, leaving r as it is, if there is
// nothing to leave out.
//
// It is what the specification provides for changes that cannot all be kept
// "due to resource limitations" (§3.6.2 p. 65): the most recent one of each
// item is delivered, DataBufferOverflow is set, and the items that lost
// others carry xmlda.SuccessDataQueueOverflow, unless their last entry has a
// condition of its own to report.
func (r *RefreshResult) KeepLatest() bool {
	purged := 0
	for i := range r.Subscriptions {
		items := r.Subscriptions[i].Items
		var kept []RefreshItemResult
		for first := 0; first < len(items); {
			last := first
			for last+1 < len(items) && items[last+1].item == items[first].item {
				last++
			}
			e := items[last]
			if last > first {
				purged += last - first
				if e.ResultID.IsZero() {
					e.ResultID = xmlda.SuccessDataQueueOverflow
				}
			}
			kept = append(kept, e)
			first = last + 1
		}
		r.Subscriptions[i].Items = kept
	}
	if purged == 0 {
		return false
	}
	r.purged += purged
	r.DataBufferOverflow = true
	return true
}

// PolledRefresh is PolledRefreshFunc for a caller that cannot fail to
// deliver the result.
func (m *Manager) PolledRefresh(ctx context.Context, req RefreshRequest) (RefreshResult, error) {
	return m.polledRefresh(ctx, req, func(*RefreshResult) bool { return true })
}

// PolledRefreshFunc implements SubscriptionPolledRefresh (§3.6). It passes
// the result to deliver, which reports whether the client has got it.
//
// If it has not, or if deliver panics, the changes are put back, in front of
// what has been recorded since, so that the client's next refresh reports
// them. Where the buffer limits do not allow that, the oldest are purged,
// which that refresh reports like any other overflow.
//
// The subscriptions count as being polled until deliver returns: another
// refresh in between gets ErrBusy, rather than later changes without the
// earlier ones.
//
// It blocks
// according to req.HoldTime/WaitTime/ReturnAllItems
// (docs/architecture/subscription-model.md), and unblocks immediately once
// the last of the requested subscriptions has been cancelled or the server
// shuts down (REQ-SUBSCRIPTION-010), or if ctx is done. As long as one of
// them is still active, cancelling others does not cut the call short
// (§3.7.1); they are reported in InvalidHandles.
func (m *Manager) PolledRefreshFunc(ctx context.Context, req RefreshRequest, deliver func(*RefreshResult) bool) error {
	_, err := m.polledRefresh(ctx, req, deliver)
	return err
}

func (m *Manager) polledRefresh(ctx context.Context, req RefreshRequest, deliver func(*RefreshResult) bool) (RefreshResult, error) {
	if len(req.Handles) == 0 {
		return RefreshResult{}, ErrNoSubscription
	}

	m.mu.RLock()
	seen := make(map[Handle]struct{}, len(req.Handles))
	subs := make([]*subState, 0, len(req.Handles))
	var invalid []Handle
	for _, h := range req.Handles {
		// A handle repeated within one request must be deduplicated here:
		// otherwise the same *subState would be visited twice below, and
		// the busy-flag acquisition loop would CAS against the flag it
		// just set on the first visit, self-triggering a false ErrBusy
		// rather than reflecting an actual concurrent conflict.
		if _, dup := seen[h]; dup {
			continue
		}
		seen[h] = struct{}{}
		if s, ok := m.subs[h]; ok {
			subs = append(subs, s)
		} else {
			invalid = append(invalid, h)
		}
	}
	m.mu.RUnlock()

	if len(subs) == 0 {
		return RefreshResult{InvalidHandles: invalid}, ErrNoSubscription
	}

	// Non-blocking busy-flag acquisition across all requested handles;
	// release whatever was acquired on any failure or on return
	// (REQ-SUBSCRIPTION-009).
	acquired := make([]*subState, 0, len(subs))
	defer func() {
		for _, s := range acquired {
			// lastPolledAt is refreshed on the way out as well as on the
			// way in: the specification measures abandonment "since the
			// last response to a refresh service call" (§2.5.4), not
			// since the request arrived. For a long Hold+Wait the two are
			// a minute or more apart, and only the later one reflects
			// when the client actually got its answer.
			s.touchPolledAt(m.clock.Now())
			atomic.StoreInt32(&s.busyFlag, 0)
		}
	}()
	for _, s := range subs {
		if !atomic.CompareAndSwapInt32(&s.busyFlag, 0, 1) {
			return RefreshResult{}, ErrBusy
		}
		acquired = append(acquired, s)
	}

	now := m.clock.Now()
	for _, s := range subs {
		s.touchPolledAt(now)
	}

	// callCtx bounds every fan-in goroutine spawned below to this call's
	// own lifetime, however it returns — the mechanism that keeps them
	// self-cleaning regardless of which case fires (see fanIn's doc).
	callCtx, callCancel := context.WithCancel(ctx)
	defer callCancel()

	if req.HoldTime != nil {
		holdDur := max(req.HoldTime.Sub(now), 0)
		cancelled := allClosed(callCtx, cancelChans(subs))

		// Phase 1: hold unconditionally — no early return on change here.
		select {
		case <-m.clock.After(holdDur):
		case <-cancelled:
			// Nothing left to wait for.
			callCancel()
			return m.deliver(m.snapshotResult(subs, invalid, req.ReturnAllItems), deliver), nil
		case <-ctx.Done():
			return RefreshResult{}, ctx.Err()
		}

		if !req.ReturnAllItems {
			// Snapshot each subscription's *current* changedCh generation
			// before checking hasPendingChanges, not after: applySample
			// always appends to it.buffer before calling notifyChanged (in
			// both poll.go and push.go), so if a change lands in the
			// window between these two steps, either hasPendingChanges
			// below still observes the already-appended buffer (caught
			// there), or notifyChanged closes exactly the channel
			// generation captured here (caught by fanIn below, since a
			// closed channel is immediately selectable). Checking
			// hasPendingChanges first and only then snapshotting the
			// channel (the previous order) could capture the *new*
			// generation after the swap, missing the close of the old one
			// and stalling for the full WaitTime despite data already
			// being ready.
			pendingChangeCh := changedChans(subs)
			if !hasPendingChanges(subs) {
				// Phase 2: wait up to WaitTime for a change, early return
				// on change (REQ-SUBSCRIPTION-005/006). Skipped entirely
				// if a change already occurred during the hold phase
				// itself — s.changedCh is edge-triggered (closed once,
				// then replaced), so a change during Phase 1 would
				// otherwise go undetected by a fan-in set up only now,
				// forcing a pointless full WaitTime wait despite the data
				// already being ready.
				changed := fanIn(callCtx, pendingChangeCh)
				select {
				case <-changed:
				case <-m.clock.After(req.WaitTime):
				case <-cancelled:
				case <-ctx.Done():
					return RefreshResult{}, ctx.Err()
				}
			}
		}
	}
	// HoldTime == nil: return immediately, no waiting at all.

	callCancel() // delivering may take long
	return m.deliver(m.snapshotResult(subs, invalid, req.ReturnAllItems), deliver), nil
}

// deliver passes res to f and puts its changes back if f does not deliver
// them. The busy flags of all of its subscriptions must be held.
func (m *Manager) deliver(res RefreshResult, f func(*RefreshResult) bool) RefreshResult {
	delivered := false
	defer func() {
		if !delivered {
			for _, d := range res.drained {
				m.putBack(d)
			}
			return
		}
		if res.purged > 0 {
			m.metrics.IncDroppedSamples(res.purged)
		}
	}()
	delivered = f(&res)
	return res
}

// drainedItem is what snapshotResult took from an item.
type drainedItem struct {
	it         *itemState
	updates    []update
	overflowed bool
	last       backend.ItemSample
}

// putBack undoes the draining of an item whose changes were not delivered.
//
// Nobody can be waiting for them: only another refresh of the subscription
// would, and that is refused while its busy flag is held.
func (m *Manager) putBack(d drainedItem) {
	it := d.it
	it.mu.Lock()
	defer it.mu.Unlock()
	if it.released {
		return
	}
	newer := len(it.buffer) > 0
	it.overflowed = it.overflowed || d.overflowed
	switch {
	case len(d.updates) == 0:
	case !it.enableBuffering:
		if !newer { // only the latest value
			it.buffer = d.updates
		}
	default:
		room := min(len(d.updates), m.cfg.MaxBufferedSamplesPerItem-len(it.buffer))
		kept := 0
		for kept < room && m.budget.acquire() {
			kept++
		}
		if kept == 0 && !newer {
			// The Latest Changed Value is retained regardless of any limit
			// (REQ-SUBSCRIPTION-007).
			m.budget.add(1)
			kept = 1
		}
		purged := len(d.updates) - kept
		it.buffer = append(d.updates[purged:len(d.updates):len(d.updates)], it.buffer...)
		if purged > 0 {
			it.overflowed = true
			m.metrics.IncDroppedSamples(purged)
		}
	}
	if newer {
		return // it.last is the newest change's
	}
	// The client has not seen the value withCurrent took as the reference
	// for the next change. What was compared with it in the meantime, and
	// suppressed by a deadband, is a change if it differs enough from the
	// one the client did see.
	it.last = d.last
	if it.haveLast && !it.lastResultID.IsError() {
		it.apply(it.cached, it.lastResultID, it.lastDiagnosticInfo, m.cfg.MaxBufferedSamplesPerItem, m.budget, m.metrics)
	}
}

func cancelChans(subs []*subState) []<-chan struct{} {
	chans := make([]<-chan struct{}, len(subs))
	for i, s := range subs {
		chans[i] = s.ctx.Done()
	}
	return chans
}

// hasPendingChanges reports whether any item across subs already has a
// buffered, undelivered change.
func hasPendingChanges(subs []*subState) bool {
	for _, s := range subs {
		s.mu.Lock()
		items := append([]*itemState(nil), s.items...)
		s.mu.Unlock()
		for _, it := range items {
			it.mu.Lock()
			has := len(it.buffer) > 0
			it.mu.Unlock()
			if has {
				return true
			}
		}
	}
	return false
}

func changedChans(subs []*subState) []<-chan struct{} {
	chans := make([]<-chan struct{}, len(subs))
	for i, s := range subs {
		chans[i] = s.changedChan()
	}
	return chans
}

// fanIn returns a channel that closes as soon as any of chans fires, or
// when callCtx is done — whichever comes first. Every spawned goroutine
// exits via callCtx.Done(), so the caller cancelling callCtx (typically
// via defer, immediately before returning) is what keeps these
// goroutines bounded to one call's lifetime, however that call returns.
//
// One handle — by far the most common shape of a real
// SubscriptionPolledRefresh — spawns no goroutine at all: the single
// channel already IS the "any of these fired" signal, since every channel
// fanned in here is close-only. That matters because these goroutines are
// per handle per in-flight call, which is the one place in this server
// where a client's request size multiplies against its request
// concurrency.
func fanIn(callCtx context.Context, chans []<-chan struct{}) <-chan struct{} {
	if len(chans) == 1 {
		return chans[0]
	}
	out := make(chan struct{})
	var once sync.Once
	for _, ch := range chans {
		go func(ch <-chan struct{}) {
			select {
			case <-ch:
				once.Do(func() { close(out) })
			case <-callCtx.Done():
			}
		}(ch)
	}
	return out
}

// allClosed returns a channel that closes once every one of chans is
// closed. Like fanIn, it spawns nothing for a single channel, and what it
// spawns otherwise — one goroutine, however many channels — ends with
// callCtx.
func allClosed(callCtx context.Context, chans []<-chan struct{}) <-chan struct{} {
	if len(chans) == 1 {
		return chans[0]
	}
	out := make(chan struct{})
	go func() {
		for _, ch := range chans {
			select {
			case <-ch:
			case <-callCtx.Done():
				return
			}
		}
		close(out)
	}()
	return out
}

// snapshotResult drains each subscription's changed/buffered items (or,
// if returnAllItems, every item's current value) into a RefreshResult.
//
// A subscription cancelled while this very call was blocked (ctx.Err() !=
// nil) is reported in InvalidHandles, exactly as a handle that was
// already unknown when the call started: from the client's side the two
// are the same fact ("this handle is no longer usable"), and
// InvalidServerSubHandles is the field the specification gives for
// saying so. Omitting it entirely — the previous behavior — returned a
// formally successful, completely empty response that a client reads as
// "no changes", leaving it to discover the subscription is gone only on
// the next poll.
func (m *Manager) snapshotResult(subs []*subState, invalid []Handle, returnAllItems bool) RefreshResult {
	result := RefreshResult{InvalidHandles: invalid}
	for _, s := range subs {
		if s.ctx.Err() != nil {
			result.InvalidHandles = append(result.InvalidHandles, s.handle)
			continue
		}
		s.mu.Lock()
		items := append([]*itemState(nil), s.items...)
		pushed := s.pushed
		s.mu.Unlock()

		var itemResults []RefreshItemResult
		overflow := false
		for _, it := range items {
			it.mu.Lock()
			if len(it.buffer) > 0 || it.overflowed || returnAllItems {
				result.drained = append(result.drained, drainedItem{it, it.buffer, it.overflowed, it.last})
			}
			updates := it.buffer
			if returnAllItems {
				updates = it.withCurrent(pushed, m.clock.Now())
			}
			unmarked := it.overflowed
			for _, u := range updates {
				if unmarked && u.resultID.IsZero() {
					// "The individual items will indicate whether they were
					// impacted by this resource limitation" (§3.6.2). On
					// the oldest entry left, because that is where the
					// purged ones are missing — or on the first one after
					// it that does not already carry a condition.
					u.resultID = xmlda.SuccessDataQueueOverflow
					unmarked = false
				}
				itemResults = append(itemResults, RefreshItemResult{
					Ref:              it.ref,
					ClientItemHandle: it.clientItemHandle,
					ReqType:          it.reqType,
					Sample:           u.sample,
					HaveSample:       u.haveSample,
					ResultID:         u.resultID,
					DiagnosticInfo:   u.diagnosticInfo,
					item:             it,
				})
			}
			m.releaseItemBuffer(it)
			if it.overflowed {
				overflow = true
				it.overflowed = false
			}
			it.mu.Unlock()
		}
		if overflow {
			result.DataBufferOverflow = true
		}
		if len(itemResults) > 0 || returnAllItems {
			result.Subscriptions = append(result.Subscriptions, RefreshSubscriptionResult{
				Handle: s.handle,
				Items:  itemResults,
			})
		}
	}
	return result
}

// withCurrent returns what a ReturnAllItems refresh reports for it: "all
// current values (and any buffered values if EnableBuffering)" (§3.6.1),
// each once and each with the timestamp §2.5.5's table gives it. it.mu
// must be held.
//
//   - A sampled item reports its latest sample, whose timestamp has moved
//     on with every poll even if the value has not ("10, t8").
//   - An exception-based item that changed reports the change with its own
//     timestamp ("3, t3"); one that did not reports its last value with the
//     present time ("1, t2"), as a Read would.
//   - With EnableBuffering, the changes recorded since the last refresh
//     come first. The newest of them normally IS the current value and is
//     not repeated; it is followed by the current one only where the two
//     differ, which is when a deadband suppressed the latest movement.
func (it *itemState) withCurrent(pushed bool, now time.Time) []update {
	current := update{resultID: it.lastResultID, diagnosticInfo: it.lastDiagnosticInfo}
	// An item currently in an abnormal condition reports that condition,
	// not its stale last value dressed up as current. IsError, not
	// "non-zero": an S_ code accompanies a usable value (§2.6).
	if !it.lastResultID.IsError() {
		if !it.haveLast {
			return it.buffer
		}
		current.haveSample, current.sample = true, it.cached
		if pushed && len(it.buffer) == 0 {
			current.sample.Timestamp = now
		}
		// The client now has this value, so the next change is measured
		// from it.
		it.last = it.cached
	}
	if !it.enableBuffering || len(it.buffer) == 0 {
		return []update{current}
	}
	newest := it.buffer[len(it.buffer)-1]
	if newest.resultID == current.resultID && newest.haveSample == current.haveSample &&
		(!newest.haveSample || !sampleChanged(newest.sample, current.sample, 0)) {
		return it.buffer
	}
	return append(it.buffer[:len(it.buffer):len(it.buffer)], current)
}

// releaseItemBuffer empties it's delivered buffer and returns its slots to
// the server-wide budget. it.mu must be held.
//
// Only a buffering item's entries were ever counted (see sampleBudget), so
// only those are returned; miscounting here is how a budget starts
// refusing buffering to live items on behalf of samples that were
// delivered long ago.
func (m *Manager) releaseItemBuffer(it *itemState) {
	if it.enableBuffering {
		m.budget.release(int64(len(it.buffer)))
	}
	it.buffer = nil
}
