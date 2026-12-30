package subscription

import (
	"cmp"
	"context"
	"errors"
	"slices"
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

// ErrFaulted is what the function passed to PolledRefreshFunc returns if it
// has answered the client with a fault instead of the result.
var ErrFaulted = errors.New("subscription: the client was answered with a fault")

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

	// Seq tells the entry apart from all others of the result.
	Seq int
	// owed says that Reduce has left out the value, and that a later refresh
	// has to report it (ReturnAllItems).
	owed bool
	// TooLarge says that no reply has room for the value, and Reduce has put
	// E_OUTOFMEMORY in its place.
	TooLarge bool

	item *itemState // whose entry this is; an item's entries are adjacent
	// inLine is the item's waitsSince.
	inLine uint64
	// waitsSince is that of the item, but 0 for ReturnAllItems, which has to
	// report all of them. If it is not 0, Reduce may leave the entry for the
	// next refresh.
	waitsSince uint64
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
	// Alone may be set for Reduce, to the room there is for the entries of a
	// single subscription if the reply has no other.
	Alone int64
	// TextRoom may be set for Reduce, to what a reply has to have in addition as
	// soon as one of its items says E_OUTOFMEMORY.
	TextRoom int64

	all     bool          // the request had ReturnAllItems
	sending []sendingItem // what settle needs
	purged  int           // changes left out by Reduce
}

// PolledRefresh is PolledRefreshFunc for a caller that cannot fail to
// deliver the result.
func (m *Manager) PolledRefresh(ctx context.Context, req RefreshRequest) (RefreshResult, error) {
	return m.polledRefresh(ctx, req, func(*RefreshResult) error { return nil })
}

// PolledRefreshFunc implements SubscriptionPolledRefresh (§3.6). It passes
// the result to deliver, which returns nil if the client has got it.
//
// If it returns an error, or panics, the client's next refresh reports the
// same changes again, followed by those recorded since. Where the buffer
// limits have no room for both, the oldest are purged, which that refresh
// reports like any other overflow. ErrFaulted as the
// error says that the client did get an answer, only not this one: an
// answer keeps a subscription alive ("since the last response to a refresh
// service call", §2.5.4), a lost one does not.
//
// The subscriptions count as being polled until deliver returns: another
// refresh in between gets ErrBusy, rather than later changes without the
// earlier ones. deliver therefore must not let the client see the end of
// the reply before it returns. The result must not be used afterwards if it
// was not delivered.
//
// It blocks according to req.HoldTime/WaitTime/ReturnAllItems
// (docs/architecture/subscription-model.md), and unblocks immediately once
// the last of the requested subscriptions has been cancelled or the server
// shuts down (REQ-SUBSCRIPTION-010), or if ctx is done. As long as one of
// them is still active, cancelling others does not cut the call short
// (§3.7.1); they are reported in InvalidHandles.
func (m *Manager) PolledRefreshFunc(ctx context.Context, req RefreshRequest, deliver func(*RefreshResult) error) error {
	_, err := m.polledRefresh(ctx, req, deliver)
	return err
}

func (m *Manager) polledRefresh(ctx context.Context, req RefreshRequest, deliver func(*RefreshResult) error) (RefreshResult, error) {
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
	unanswered := false // the client gets no reply to this call
	now := m.clock.Now()
	defer func() {
		for _, a := range acquired {
			// lastPolledAt is refreshed on the way out as well as on the
			// way in: the specification measures abandonment "since the
			// last response to a refresh service call" (§2.5.4), not
			// since the request arrived. For a long Hold+Wait the two are
			// a minute or more apart, and only the later one reflects
			// when the client actually got its answer. If it got none, the
			// time of the last one that it did get counts again.
			if unanswered {
				a.touchPolledAt(a.answeredAt)
			} else {
				a.touchPolledAt(m.clock.Now())
			}
			atomic.StoreInt32(&a.busyFlag, 0)
		}
	}()
	for _, s := range subs {
		if !atomic.CompareAndSwapInt32(&s.busyFlag, 0, 1) {
			return RefreshResult{}, ErrBusy
		}
		acquired = append(acquired, s)
		s.mu.Lock()
		s.answeredAt = s.lastPolledAt
		s.mu.Unlock()
	}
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
			return m.deliver(subs, m.snapshotResult(subs, invalid, req.ReturnAllItems), deliver, &unanswered), nil
		case <-ctx.Done():
			unanswered = errors.Is(ctx.Err(), context.Canceled)
			return RefreshResult{}, ctx.Err()
		}

		if !req.ReturnAllItems {
			// Phase 2: wait up to WaitTime for a change, early return on
			// change (REQ-SUBSCRIPTION-005/006).
			//
			// Each round snapshots every subscription's *current* changedCh
			// generation before it checks hasPendingChanges, not after:
			// applySample always appends to it.buffer before calling
			// notifyChanged (in both poll.go and push.go), so if a change
			// lands in the window between these two steps, either
			// hasPendingChanges still observes the already-appended buffer,
			// or notifyChanged closes exactly the channel generation
			// captured here. The other way round it could capture the *new*
			// generation after the swap, missing the close of the old one
			// and stalling for the full WaitTime despite data already being
			// ready.
			//
			// For the same reason a signal may be late: the refresh before
			// this one has already taken the change it is for. Then there is
			// nothing to report, and the wait goes on.
			waited := m.clock.After(req.WaitTime)
			for waiting := true; waiting; {
				pending := changedChans(subs)
				if hasPendingChanges(subs) {
					break
				}
				roundCtx, endRound := context.WithCancel(callCtx)
				select {
				case <-fanIn(roundCtx, pending):
				case <-waited:
					waiting = false
				case <-cancelled:
					waiting = false
				case <-ctx.Done():
					endRound()
					unanswered = errors.Is(ctx.Err(), context.Canceled)
					return RefreshResult{}, ctx.Err()
				}
				endRound()
			}
		}
	}
	// HoldTime == nil: return immediately, no waiting at all.

	callCancel() // delivering may take long
	return m.deliver(subs, m.snapshotResult(subs, invalid, req.ReturnAllItems), deliver, &unanswered), nil
}

// deliver passes res to f and settles what becomes of its changes. The busy
// flags of all of its subscriptions must be held.
func (m *Manager) deliver(subs []*subState, res RefreshResult, f func(*RefreshResult) error, unanswered *bool) RefreshResult {
	err := errDeliveryPanicked
	defer func() {
		changes := 0
		for _, si := range res.sending {
			changes += len(si.updates)
			m.settle(si, err == nil)
		}
		if err == nil {
			if res.purged > 0 {
				m.metrics.IncDroppedSamples(res.purged)
			}
			return
		}
		*unanswered = !errors.Is(err, ErrFaulted)
		m.metrics.IncSubscriptionError("refresh_not_delivered")
		m.log.Info("a refresh was not delivered; its changes are kept for the next one",
			"handle", subs[0].handle.Short(), "subscriptions", len(subs), "changes", changes, "error", err.Error())
	}()
	err = f(&res)
	return res
}

var errDeliveryPanicked = errors.New("subscription: building the reply panicked")

// Short returns enough of h to tell subscriptions apart in a log. The whole
// of it is all that a client needs to poll or cancel one.
func (h Handle) Short() string {
	if len(h) <= 8 {
		return string(h)
	}
	return string(h[:8]) + "..."
}

// sendingItem is what a refresh took from an item, until it is known
// whether the client has got it. Its updates go on counting against the
// sample budget: they are still held in memory.
type sendingItem struct {
	it         *itemState
	updates    []update
	overflowed bool
	// base is that of the item if updates is not empty (itemState.base).
	base update
	// current is set for a ReturnAllItems refresh, which reports the item's
	// present value whether or not that counts as a change.
	current *backend.ItemSample
	// later is how many of the updates, counted from the newest, Reduce has
	// left for the next refresh, and purged how many of them, counted from the
	// oldest, it has left out for good. marked says that what is sent has
	// S_DATAQUEUEOVERFLOW. All three are for a refresh that was reduced.
	later, purged int
	marked        bool
	// owed says that a ReturnAllItems refresh had no value for the item
	// (Postpone), so that the next one has to have it whether or not it changes.
	owed bool
}

// lost reports whether changes of the item are missing.
func (si *sendingItem) lost() bool { return si.overflowed || si.purged > 0 }

// lostLater reports whether it is for a later refresh to say so, if they are.
func (si *sendingItem) lostLater() bool { return (si.later > 0 || si.owed) && !si.marked }

// settle ends the delivery of si.
//
// Nobody can be waiting for the changes that it makes available: only
// another refresh of the subscription would, and that is refused while its
// busy flag is held.
func (m *Manager) settle(si sendingItem, delivered bool) {
	it := si.it
	it.mu.Lock()
	defer it.mu.Unlock()
	if delivered {
		switch {
		case si.later == 0 && si.owed:
			if it.waitsSince == 0 {
				it.waitsSince = m.waits.Add(1)
			}
		case si.later == 0:
			it.waitsSince = 0
		default:
			sent := len(si.updates) - si.later
			if it.waitsSince == 0 || sent > si.purged {
				it.waitsSince = m.waits.Add(1) // behind those that got nothing
			}
			if it.enableBuffering {
				m.budget.release(int64(sent))
			}
			// What is left is put back like after a loss.
			if sent > 0 {
				si.base = si.updates[sent-1]
			}
			si.updates, si.overflowed, delivered = si.updates[sent:], si.lost() && si.lostLater(), false
		}
	}
	// Nothing that is put back may come after what arrives from now on, also
	// if the item's time has been set back since it was taken.
	if !delivered {
		si.base.notAfter(it.floor)
		for i := range si.updates {
			si.updates[i].notAfter(it.floor)
		}
	}
	held := 0 // budget slots of si.updates
	if it.enableBuffering {
		held = len(si.updates)
	}
	switch {
	case delivered:
		m.budget.release(int64(held))
		if si.current != nil && len(it.buffer) == 0 {
			// Only now does the client have this value, so only now is the
			// next change measured from it (it.last), beginning with what
			// the item has come to in the meantime.
			it.last = *si.current
			it.haveLast = !si.owed
			it.overflowed = it.overflowed || si.owed && si.lost() && si.lostLater()
			it.apply(it.cached, it.lastResultID, it.lastDiagnosticInfo, m.cfg.MaxBufferedSamplesPerItem, m.budget, m.metrics, nil)
		}
	case it.released:
		m.budget.release(int64(held))
	case !it.enableBuffering:
		if len(it.buffer) == 0 { // only the latest value
			it.buffer = si.updates
		}
	default:
		it.overflowed = it.overflowed || si.overflowed
		if len(si.updates) > 0 {
			it.base = si.base
		}
		all := append(si.updates[:len(si.updates):len(si.updates)], it.buffer...)
		over := len(all) - m.cfg.MaxBufferedSamplesPerItem
		if over <= 0 && len(si.updates) > 0 && len(it.buffer) > 0 && m.budget.exceeded() {
			// With its buffer taken away, the item was entitled to a slot
			// for its latest change even beyond the budget. Kept, there
			// would be another one for each reply that gets lost.
			over = 1
		}
		if over > 0 {
			it.base = all[over-1]
			all = all[over:]
			m.budget.release(int64(over))
			it.overflowed = true
			m.metrics.IncDroppedSamples(over)
		}
		it.buffer = all
	}
}

// InLine returns all entries of r in the order in which the caller should spend
// on them what it has only a limited amount of: those of the items that have
// waited longest first, and an item's own in the order of their changes. The
// pointers are into r, and valid until it is changed.
func (r *RefreshResult) InLine() []*RefreshItemResult {
	var out []*RefreshItemResult
	for _, s := range r.Subscriptions {
		for i := range s.Items {
			out = append(out, &s.Items[i])
		}
	}
	slices.SortStableFunc(out, compareInLine)
	return out
}

func compareInLine(a, b *RefreshItemResult) int {
	return cmp.Compare(a.inLine-1, b.inLine-1) // 0, not waiting, comes last
}

// Postpone leaves the entries with these Seq for a later refresh, because the
// caller cannot put their values into the reply, and with each of them the later
// ones of the same item. They are not lost: they are recorded as waiting, like
// those that Reduce has no room for, and go first the next time.
//
// After a ReturnAllItems refresh, which has to report every item, they stay in r
// for the caller to say why there is no value. The item's value is reported again
// by the next refresh, even if it does not change.
//
// Like Reduce it is for use by the function passed to PolledRefreshFunc only, and
// can be called again if the first result was not used.
func (r *RefreshResult) Postpone(seqs map[int]bool) {
	if len(seqs) == 0 && !r.all {
		return
	}
	type left struct {
		entries, sent int
		marked        bool
	}
	items := map[*itemState]left{}
	for i := range r.Subscriptions {
		s := &r.Subscriptions[i]
		var kept []RefreshItemResult
		for first := 0; first < len(s.Items); {
			end := first + 1
			for end < len(s.Items) && s.Items[end].item == s.Items[first].item {
				end++
			}
			entries := s.Items[first:end]
			first = end
			l := left{entries: len(entries), sent: len(entries)}
			if at := slices.IndexFunc(entries, func(e RefreshItemResult) bool { return seqs[e.Seq] || e.owed }); at >= 0 {
				l.sent = at
			}
			l.marked = slices.ContainsFunc(entries[:l.sent], isMarked)
			items[entries[0].item] = l
			if !r.all {
				kept = append(kept, entries[:l.sent]...)
			}
		}
		if !r.all {
			s.Items = kept
		}
	}
	for i := range r.sending {
		si := &r.sending[i]
		l, ok := items[si.it]
		if !ok {
			continue
		}
		switch n := l.entries - l.sent; {
		case !r.all && n == 0:
			continue
		case !r.all:
			si.later += n
		case n == 0:
			si.later, si.owed = 0, false
			continue
		case si.it.enableBuffering:
			// The present value may follow the changes as one more entry.
			added := l.entries + si.purged - len(si.updates)
			si.later, si.owed = max(n-added, 0), true
		default:
			si.later, si.owed = len(si.updates), true
		}
		si.marked = l.marked
	}
	r.DataBufferOverflow = slices.ContainsFunc(r.sending, func(si sendingItem) bool { return si.lost() && !si.lostLater() })
	if !r.all {
		r.Subscriptions = slices.DeleteFunc(r.Subscriptions, func(s RefreshSubscriptionResult) bool { return len(s.Items) == 0 })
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

// snapshotResult takes each subscription's changed/buffered items (or, if
// returnAllItems, every item's current value) into a RefreshResult, for
// deliver to settle.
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
	result := RefreshResult{InvalidHandles: invalid, all: returnAllItems}
	entries := 0
	compared := comparisons{}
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
			si := sendingItem{it: it, updates: it.buffer, overflowed: it.overflowed, base: it.base}
			updates := it.buffer
			if returnAllItems {
				updates = it.withCurrent(pushed, m.clock.Now(), compared)
				if it.haveLast {
					current := it.cached
					si.current = &current
				}
			}
			if len(it.buffer) > 0 || returnAllItems {
				result.sending = append(result.sending, si)
			}
			waitsSince := it.waitsSince
			if returnAllItems {
				waitsSince = 0
			}
			unmarked := it.overflowed
			for _, u := range updates {
				if unmarked && !isFailure(u.resultID) {
					// "The individual items will indicate whether they were
					// impacted by this resource limitation" (§3.6.2). On
					// the oldest entry left, because that is where the
					// purged ones are missing — or on the first one after
					// it that has a value. A success code of the backend's
					// gives way: that something is lost matters more.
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
					Seq:              entries,
					item:             it,
					inLine:           it.waitsSince,
					waitsSince:       waitsSince,
				})
				entries++
			}
			it.buffer = nil
			// What has been taken for a reply has been handed out.
			switch {
			case returnAllItems:
				it.floor = it.newest
			case len(updates) > 0 && updates[len(updates)-1].at.After(it.floor):
				it.floor = updates[len(updates)-1].at
			}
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
func (it *itemState) withCurrent(pushed bool, now time.Time, compared comparisons) []update {
	// An item currently in an abnormal condition reports that condition,
	// not its stale last value dressed up as current. isFailure, not
	// "non-zero": an S_ code accompanies a usable value (§2.6).
	current := it.current()
	if !isFailure(it.lastResultID) {
		if !it.haveLast {
			return it.buffer
		}
		if pushed && len(it.buffer) == 0 {
			current.sample.Timestamp = now
		}
	}
	if !it.enableBuffering || len(it.buffer) == 0 {
		return []update{current}
	}
	newest := it.buffer[len(it.buffer)-1]
	if newest.resultID == current.resultID && newest.haveSample == current.haveSample &&
		(!newest.haveSample || !compared.sampleChanged(newest.sample, current.sample, 0)) {
		return it.buffer
	}
	return append(it.buffer[:len(it.buffer):len(it.buffer)], current)
}
