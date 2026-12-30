// Package subscription implements the OPC XML-DA subscription lifecycle:
// Subscribe/SubscriptionPolledRefresh/SubscriptionCancel's shared engine.
// It has no knowledge of HTTP or XML encoding — only of backend and OPC
// XML-DA vocabulary types — see docs/architecture/subscription-model.md
// for the full design this package implements.
package subscription

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock"
	"github.com/dernate/gopcxmlda-server/internal/backendslots"
	"github.com/dernate/gopcxmlda-server/internal/repeated"
	"github.com/dernate/gopcxmlda-server/telemetry"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// Handle is an opaque, server-issued subscription identifier
// (ServerSubHandle on the wire).
type Handle string

// Config holds Manager's tunable limits, all implementation defaults —
// the specification mandates none of these numbers (ADR-020).
type Config struct {
	// MaxConcurrentSubscriptions caps how many subscriptions may exist at
	// once; 0 means unlimited.
	MaxConcurrentSubscriptions int
	// MaxConcurrentPolls bounds how many reads for polled subscriptions may
	// run at once, however many subscriptions are due at the same instant.
	// Zero or less means the default of 32, so the smallest limit is 1.
	//
	// The limit is exact as long as every read returns within its timeout.
	// While some have not, up to three times as many run at once: as many
	// again for reads that are slow and may be about to hang as well, and
	// as many for reads that test whether items answer again.
	//
	// For a device that takes n requests at once, polls stay within that
	// with n/3, rounded down, if n is 3 or more. For n = 1 or 2 there is no
	// such setting: 1 is the best choice, and still allows 3 reads at once
	// while something hangs. Do not set 0 there, which is 32.
	//
	// Reads and other calls that Subscribe makes are not counted here, nor
	// are the calls for Read, Write, Browse and so on. What bounds those is
	// the number of requests being processed, server.Config's
	// MaxConcurrentRequests, which also counts every waiting
	// SubscriptionPolledRefresh and so cannot be made small. No setting
	// therefore limits all calls to a device together. If that is needed,
	// above all for one that does a single request at a time, the backend
	// has to do it, with a mutex or semaphore of its own that stops waiting
	// when the call's context ends.
	//
	// Calls that were given up at their timeout and are still inside the
	// backend come on top. They exist only if the backend ignores its
	// context. There are at most 128 times this many altogether, or 4096
	// if that is more, however long it stays stuck, and at most 24 for one
	// subscription; what cannot be read for that reason reports E_TIMEDOUT.
	MaxConcurrentPolls int
	// ReapInterval is how often the abandonment reaper sweeps.
	ReapInterval time.Duration
	// ReapGraceMultiplier scales a subscription's ping rate to compute
	// its abandonment grace period (grace = pingRate * multiplier).
	ReapGraceMultiplier float64
	// DefaultSubscriptionPingRate is substituted whenever a client sends
	// SubscriptionPingRate=0 (REQ-SUBSCRIPTION-015, OQ-10).
	DefaultSubscriptionPingRate time.Duration
	// DefaultSamplingRate is the "server default rate" (§2.5.3, p.16) of an
	// item for which the client names none.
	DefaultSamplingRate time.Duration
	// MinSamplingRate is the shortest sampling interval any item gets,
	// whatever the client asks for or the backend offers, and the one for
	// "the fastest practical rate" (§2.5.3, p.15) if the backend names none.
	// Zero or less means that there is no such limit; the fastest rate then
	// is DefaultSamplingRate.
	MinSamplingRate time.Duration
	// MaxSubscriptionPingRate is the longest SubscriptionPingRate a
	// subscription gets; <= 0 means unlimited. The server "may reevaluate the
	// existence of the client at a rate faster than the SubscriptionPingRate
	// based on its own implementation, and resource constraints" (§3.5.1,
	// p.57).
	MaxSubscriptionPingRate time.Duration
	// MaxBufferedSamplesPerItem bounds how many buffered (undelivered)
	// changes one item may accumulate before the oldest are purged
	// (REQ-SUBSCRIPTION-007). The Latest Changed Value is always
	// retained regardless of this limit.
	MaxBufferedSamplesPerItem int
	// PollTimeout bounds each individual poll-mode backend.Reader.Read
	// call, and how long Create waits for backend.ChangeNotifier's
	// WatchItems. The engine stops waiting then even if the backend ignores
	// its context.
	PollTimeout time.Duration
	// BackendTimeout, if positive, lowers PollTimeout to at most this, and
	// bounds the reads Create makes itself. Otherwise those are bounded by
	// Create's context, or by PollTimeout if that has no deadline.
	// server.Config.BackendTimeout is forwarded here.
	BackendTimeout time.Duration
	// Calls bounds the calls inside the backend
	// (server.Config.MaxConcurrentBackendCalls); nil for no bound. Every call
	// of a backend method takes a ticket of it.
	Calls *backendslots.Limiter
	// MaxTotalSubscribedItems caps the number of subscribed items across
	// all subscriptions at once; <= 0 means unlimited. It exists because
	// the per-axis limits multiply: MaxConcurrentSubscriptions and the
	// server's per-subscription item cap together permit a live item
	// count neither limit alone suggests, and every item holds its own
	// last sample plus up to MaxBufferedSamplesPerItem buffered ones.
	MaxTotalSubscribedItems int
	// MaxTotalBufferedSamples caps the number of buffered (undelivered)
	// samples held across every subscribed item at once; <= 0 means
	// unlimited. It exists for the same reason MaxTotalSubscribedItems
	// does, one axis further out: MaxBufferedSamplesPerItem bounds one
	// item, and the product of the two bounds nothing anybody configured.
	// On exhaustion a buffering item keeps only its Latest Changed Value
	// (always retained, REQ-SUBSCRIPTION-007) and reports the loss through
	// DataBufferOverflow.
	MaxTotalBufferedSamples int
}

// sampleBudget is the server-wide accounting for buffered samples
// (Config.MaxTotalBufferedSamples).
//
// It counts entries held in the buffers of items that have
// EnableBuffering set, or taken from there by a refresh whose delivery is
// not decided yet — and only those. A non-buffering item's single
// latest-value slot is deliberately outside the budget: it is bounded by
// the item count, which MaxTotalSubscribedItems already governs, and
// making it compete for this budget would let buffered history starve the
// plain change delivery every subscription depends on.
type sampleBudget struct {
	max int64 // <= 0: unlimited
	n   atomic.Int64
}

// acquire takes one slot, reporting false if the budget is exhausted.
func (b *sampleBudget) acquire() bool { return b.take(1) }

// take takes n slots, or none and reports false if the budget has no room for
// all of them.
func (b *sampleBudget) take(n int64) bool {
	if b == nil || b.max <= 0 {
		return true
	}
	if b.n.Add(n) > b.max {
		b.n.Add(-n)
		return false
	}
	return true
}

// add takes n slots unconditionally, past the budget if necessary. Used
// only for the one entry per item that is never given up: an item must be
// able to report its Latest Changed Value even under a full budget, and
// that floor is bounded by the item count rather than by this budget.
func (b *sampleBudget) add(n int64) {
	if b == nil || b.max <= 0 || n == 0 {
		return
	}
	b.n.Add(n)
}

// release returns n slots.
func (b *sampleBudget) release(n int64) {
	if b == nil || b.max <= 0 || n <= 0 {
		return
	}
	b.n.Add(-n)
}

// exceeded reports whether add has gone past the budget.
func (b *sampleBudget) exceeded() bool {
	return b != nil && b.max > 0 && b.n.Load() > b.max
}

// count reports the slots currently held. Test/diagnostic use only.
func (b *sampleBudget) count() int64 {
	if b == nil {
		return 0
	}
	return b.n.Load()
}

// WithDefaults returns a copy of c with every unset field replaced by its
// built-in default. Exported so server.Config — which forwards these
// fields — can resolve them from the one place their real values live,
// rather than restating the numbers and letting the two copies drift.
func (c Config) WithDefaults() Config { return c.withDefaults() }

func (c Config) withDefaults() Config {
	if c.MaxConcurrentPolls <= 0 {
		c.MaxConcurrentPolls = 32
	}
	if c.ReapInterval <= 0 {
		c.ReapInterval = 10 * time.Second
	}
	if c.ReapGraceMultiplier <= 0 {
		c.ReapGraceMultiplier = 2.0
	}
	if c.DefaultSubscriptionPingRate <= 0 {
		c.DefaultSubscriptionPingRate = 60 * time.Second
	}
	if c.DefaultSamplingRate <= 0 {
		c.DefaultSamplingRate = time.Second
	}
	if c.MaxBufferedSamplesPerItem <= 0 {
		c.MaxBufferedSamplesPerItem = 100
	}
	if c.PollTimeout <= 0 {
		c.PollTimeout = 30 * time.Second
	}
	return c
}

// callTimeout is how long a poll or a WatchItems call may take.
func (c Config) callTimeout() time.Duration {
	if c.BackendTimeout > 0 {
		return min(c.PollTimeout, c.BackendTimeout)
	}
	return c.PollTimeout
}

// Manager owns every active subscription's state: storage, poll/push
// scheduling, Hold+Wait blocking, buffering, and the abandonment reaper.
// See docs/architecture/subscription-model.md.
type Manager struct {
	mu   sync.RWMutex
	subs map[Handle]*subState
	// totalItems is the number of subscribed items across every entry in
	// subs, maintained by Create and terminate so the server-wide item
	// budget needs no map scan under the lock. Guarded by mu.
	totalItems int

	// waits numbers the items that begin to wait (itemState.waitsSince).
	waits atomic.Uint64

	cfg     Config
	clock   clock.Clock
	backend backend.Backend
	// calls is Config.Calls.
	calls   *backendslots.Limiter
	log     telemetry.Logger
	metrics telemetry.Metrics

	rootCtx    context.Context
	rootCancel context.CancelFunc
	wg         sync.WaitGroup

	// pollSem holds the MaxConcurrentPolls slots, testSem those for reads
	// of suspects (suspects.go), of which retrySem limits those for retries
	// of dead ones (testSlot), and lentSem those that slow reads have given
	// back early (pollSlot).
	pollSem, testSem, retrySem, lentSem chan struct{}
	// pollGate, createGate and optionalGate are the hard limits on calls
	// inside the backend: for polls, for Subscribe's reads, and for
	// ReviseSamplingRates and WatchItems. rangeGate is that for the
	// GetProperties of Manager.deadbands. It has its own, because a
	// subscription whose WatchItems is refused is polled for all its life, and
	// that is too much to pay for a range.
	pollGate, createGate, optionalGate, rangeGate *callGate

	// budget bounds buffered samples across every subscription
	// (Config.MaxTotalBufferedSamples).
	budget *sampleBudget

	// reapTimer is the pending abandonment-reaper timer, guarded by mu and
	// stopped by BeginShutdown (see reaper.go).
	reapTimer clock.Timer

	// problems limits what is logged about single items.
	problems     repeated.Events
	shutdownOnce sync.Once
}

// NewManager constructs a Manager. clk, log, and metrics may be nil, in
// which case clock.Real{}, telemetry.NoopLogger(), and
// telemetry.NoopMetrics() are used respectively.
func NewManager(be backend.Backend, clk clock.Clock, log telemetry.Logger, metrics telemetry.Metrics, cfg Config) *Manager {
	cfg = cfg.withDefaults()
	if clk == nil {
		clk = clock.Real{}
	}
	if log == nil {
		log = telemetry.NoopLogger()
	}
	if metrics == nil {
		metrics = telemetry.NoopMetrics()
	}
	ctx, cancel := context.WithCancel(context.Background())
	m := &Manager{
		subs:       make(map[Handle]*subState),
		cfg:        cfg,
		clock:      clk,
		backend:    be,
		log:        log,
		metrics:    metrics,
		calls:      cfg.Calls,
		rootCtx:    ctx,
		rootCancel: cancel,
		pollSem:    make(chan struct{}, cfg.MaxConcurrentPolls),
		testSem:    make(chan struct{}, cfg.MaxConcurrentPolls),
		retrySem:   make(chan struct{}, max(1, cfg.MaxConcurrentPolls/2)),
		lentSem:    make(chan struct{}, cfg.MaxConcurrentPolls),
		budget:     &sampleBudget{max: int64(cfg.MaxTotalBufferedSamples)},
	}
	gate := func(name string, limit int) *callGate {
		return newCallGate(name, limit, limit/2, lastRepeats, cfg.callTimeout())
	}
	m.pollGate = gate("polls", max(minPollCalls, callsPerPollSlot*cfg.MaxConcurrentPolls))
	m.createGate = gate("Subscribe reads", maxCreateCalls)
	m.optionalGate = gate("Subscribe rates and watches", maxCreateCalls)
	m.rangeGate = gate("Subscribe ranges", maxRangeCalls)
	m.startReaper()
	return m
}

// update is one recorded change to a subscribed item: either a new
// sample (haveSample true, resultID zero or a non-critical S_ code that
// accompanies it) or a critical per-item condition reported by the
// backend while the subscription was live (resultID an E_ code,
// haveSample false — e.g. the item vanished from the address space, or
// its watch broke).
//
// Carrying the condition alongside the sample is what keeps a failing
// item from being reported to the client as a Good-quality change: a
// backend's per-item ResultID is a first-class outcome of every refresh,
// exactly as it is for Read (docs/backend-implementation.md), not
// something the subscription engine may discard.
type update struct {
	sample     backend.ItemSample
	resultID   xmlda.ErrorCode
	haveSample bool
	// diagnosticInfo is the backend's per-item diagnostic text for this
	// outcome, kept so RequestOptions.ReturnDiagnosticInfo can be honored
	// on SubscriptionPolledRefresh exactly as it is on Read and Write.
	diagnosticInfo string
	// at is what the pending changes of an item are ordered by: the newest
	// time known of the item when the entry was recorded (itemState.newest),
	// or, for a late event, its own timestamp.
	at time.Time
}

// itemState is one subscribed item's mutable state, private to the
// subState that owns it.
type itemState struct {
	ref                 backend.ItemRef
	clientItemHandle    string
	revisedSamplingRate time.Duration
	deadband            float64 // as requested, in percent
	band                float64 // deadband in the units of the value, see Manager.deadbands
	enableBuffering     bool
	// reqType is the client's requested value type, carried through
	// untouched so every result can report it back to the server layer,
	// which is where coercion happens.
	reqType *xmlda.QName

	mu sync.Mutex
	// haveLast reports whether last holds a real sample. It stays true
	// (and last keeps the last good sample) across an abnormal condition,
	// so recovering from one is evaluated against the last value the
	// client actually saw rather than against a synthetic blank.
	//
	// last only moves to a value that a ReturnAllItems refresh reported once
	// the client is known to have it (settle).
	//
	// last is the reference a new sample is compared with to decide
	// whether it is a change, and what a deadband is measured from. It is
	// therefore NOT necessarily the item's present value; cached is.
	haveLast bool
	last     backend.ItemSample
	// cached is the most recent good sample, whether or not it counted as
	// a change — the specification's "cache value" (§2.5.4), which is what
	// ReturnAllItems reports. Its timestamp says when the value was last
	// checked, not when it last changed (§2.5.5).
	cached backend.ItemSample
	// newest, floor and late are the times that order the changes of a pushed
	// item, see order.go. base is the state before the first entry of buffer,
	// if that is not empty.
	newest, floor, late time.Time
	// events counts the pushed events that were not late, lates those that
	// were. began is what they and late were when the latest read of a watched
	// item began.
	events, lates uint64
	began         readStart
	base          update
	// lastDiagnosticInfo accompanies lastResultID, so a ReturnAllItems
	// reply can report the condition with the same detail a change reply
	// carries.
	lastDiagnosticInfo string
	// lastResultID is the item's currently-reported condition, the zero
	// ErrorCode while it is healthy. Compared against each new poll/push
	// outcome so a persistent critical failure is reported once rather
	// than on every tick; a non-critical S_ code does not suppress the
	// value it accompanies (see applyUpdate).
	lastResultID xmlda.ErrorCode
	buffer       []update // pending, undelivered changes; oldest first
	overflowed   bool     // changes have been purged from buffer since the last delivery
	// waitsSince is not 0 if the client was subscribed without the item's
	// value, or a reply had no room for any of its changes, and not everything
	// recorded since then has been delivered. It is from Manager.waits: the
	// item with the smallest has waited longest.
	waitsSince uint64
	// released reports that this item's subscription has been terminated
	// and its buffered samples already returned to the server-wide budget
	// (releaseBuffers). An applyUpdate whose s.ctx check passed just
	// before the cancellation would otherwise acquire budget slots
	// afterwards and write them into a buffer nobody will ever drain —
	// leaking those slots permanently, until the budget refuses buffering
	// to live subscriptions on behalf of dead ones.
	released bool
	// nextDue is when this item is next to be read from the backend in
	// poll mode (startPolling, takeIfDue). It advances by
	// revisedSamplingRate from one DUE time to the next, never from the
	// time a read actually ran, which is what keeps every item on its own
	// rate within the subscription's single shared timer chain (ADR-015).
	nextDue time.Time

	// Guarded by the subState's mu, not by mu above.
	reading bool // a poll that includes this item is in flight
	suspect bool // its read hung; read only by testSuspects
	// dead says that a read of only this suspect hung, returned that a hung
	// read of it has returned, and none of only this item is stuck since.
	dead, returned bool
	// For the reads of a watched item (push.go). wanted says that it is to be
	// read, unread that it has neither been read since the watch began nor had
	// an event in order, failed that its latest read failed. asked counts the
	// requests for a read, askedBefore is its value when the latest read
	// began, and notBefore is when a polled item would be read after that one.
	wanted, unread, failed bool
	asked, askedBefore     uint32
	notBefore              time.Time
	// readAt is when the latest read began, verified how many reads have been
	// made for late events since the last event in order (verifyDue).
	readAt   time.Time
	verified int
}

// subState is one subscription's full state.
type subState struct {
	handle Handle
	mgr    *Manager

	ctx    context.Context
	cancel context.CancelFunc

	returnValuesOnReply bool

	mu           sync.Mutex
	items        []*itemState
	pingRate     time.Duration
	lastPolledAt time.Time
	// answeredAt is lastPolledAt from before the refresh in progress, set
	// and used only by the holder of busyFlag.
	answeredAt time.Time
	changedCh  chan struct{}
	// timer is the pending poll-mode timer, stopped on cancellation so a
	// terminated subscription is not kept reachable until its next tick
	// (see schedulePoll/stopPolling in poll.go). armed says that there is
	// one, or is about to be, for the time armedFor; armGen identifies it.
	timer    clock.Timer
	armed    bool
	armedFor time.Time
	armGen   uint64
	// pushed reports that the backend is delivering changes by itself
	// (push mode), so that an item without a new event is known to be
	// unchanged up to now; polling, that this engine reads the items. At
	// most one is set.
	pushed, polling bool
	// rereads counts the reads of watched items that have been dealt with.
	rereads atomic.Int32
	// applyCh takes what drainPush is to record of a read of watched items,
	// while drainEnded is open. Both are set once, when the watch begins.
	applyCh    chan func()
	drainEnded chan struct{}

	// suspects are the items whose reads hung, testing says that a test of
	// some is in flight (suspects.go).
	suspects suspects
	testing  bool
	// callGate limits this subscription's own polls inside the backend.
	callGate *callGate

	busyFlag int32 // accessed via sync/atomic; guards E_BUSY (REQ-SUBSCRIPTION-009)
}

func newHandle() Handle {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand.Read on the standard reader does not fail in
		// practice on any supported platform; a panic here would only
		// ever fire under a broken OS entropy source, which is not a
		// condition this library can recover from meaningfully.
		panic("subscription: crypto/rand.Read failed: " + err.Error())
	}
	return Handle(hex.EncodeToString(b[:]))
}

// notifyChanged wakes every current SubscriptionPolledRefresh call
// blocked waiting on this subscription's changedCh.
func (s *subState) notifyChanged() {
	s.mu.Lock()
	old := s.changedCh
	s.changedCh = make(chan struct{})
	s.mu.Unlock()
	close(old)
}

func (s *subState) changedChan() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.changedCh
}

func (s *subState) touchPolledAt(now time.Time) {
	s.mu.Lock()
	s.lastPolledAt = now
	s.mu.Unlock()
}

// isBusy reports whether a SubscriptionPolledRefresh call currently holds
// this subscription (REQ-SUBSCRIPTION-009's busy flag). Read by the
// abandonment reaper, which must never terminate a subscription a client
// is actively polling — see reapOnce.
func (s *subState) isBusy() bool {
	return atomic.LoadInt32(&s.busyFlag) != 0
}

// Shutdown cancels every subscription's context (unblocking any in-flight
// PolledRefresh call and halting poll/push scheduling immediately) and
// then waits for background goroutines to exit, bounded by ctx.
//
// Callers using this alongside an HTTP server must call the cancellation
// step before http.Server.Shutdown so in-flight long-poll handlers are
// already unblocked before the HTTP server starts waiting for them — see
// docs/architecture/architecture.md.
func (m *Manager) Shutdown(ctx context.Context) error {
	m.BeginShutdown()
	return m.Wait(ctx)
}

// BeginShutdown cancels every subscription's context without waiting for
// background goroutines to exit. Idempotent.
//
// Cancellation is explicit per subscription rather than by propagation
// from m.rootCtx: a subscription's context carries the values of the
// Subscribe request that created it (context.WithoutCancel — see Create),
// so it has no cancellable ancestor here. m.rootCtx still gates whether
// NEW subscriptions and timers may be created at all, which is what the
// check under this same mutex is for.
//
// rootCancel is called while holding m.mu — the same mutex Create's
// atomic shutdown-check-and-insert holds (see create.go) — so a Create
// call and a BeginShutdown call can never interleave: whichever
// acquires m.mu first fully completes (either registering a normal,
// tracked subscription, or cancelling before any subscription created
// afterward can be inserted) before the other proceeds. cancel() itself
// only closes channels and propagates to already-derived child contexts
// synchronously; it never calls back into application code that might
// try to reacquire m.mu, so this is not a deadlock risk.
func (m *Manager) BeginShutdown() {
	m.shutdownOnce.Do(func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.rootCancel()
		// Cancelling the contexts stops the poll/reap chains from
		// *rescheduling*, but an already-armed timer still holds its
		// closure (and everything it captures) until it fires. Stop them
		// explicitly so a shut-down Manager releases its subscriptions
		// immediately rather than at the next tick.
		if m.reapTimer != nil {
			m.reapTimer.Stop()
			m.reapTimer = nil
		}
		for _, s := range m.subs {
			// Cancelled explicitly rather than by propagation: a
			// subscription's context is derived from the Subscribe
			// request's values (see Create), so m.rootCtx is no longer
			// its ancestor and cancelling the root no longer reaches it.
			s.cancel()
			s.stopPolling()
		}
	})
	m.problems.Flush(m.clock.Now())
}

// Wait blocks until every background goroutine this Manager started has
// exited, or ctx is done first.
func (m *Manager) Wait(ctx context.Context) error {
	defer func() { m.problems.Flush(m.clock.Now()) }()
	done := make(chan struct{})
	go func() {
		m.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Count returns the current number of active subscriptions. Exported
// because it is the one number an embedding application needs for a
// health or diagnostics endpoint, and because a test outside this package
// otherwise has no way to assert that a subscription was cleaned up.
func (m *Manager) Count() int { return m.count() }

// count returns the current number of active subscriptions.
func (m *Manager) count() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.subs)
}

// totalItemsLocked returns the number of subscribed items across every
// live subscription. m.mu must be held.
//
// It reads a counter maintained by the two places that change the set of
// live subscriptions (Create's insert and terminate's delete) rather than
// summing the map. Each subscription's item slice is fixed at Create time
// and never changes afterwards (OPC XML-DA has no "add item to existing
// subscription" operation), so a counter cannot drift from the map.
//
// Summing the map was correct but ran under the global write lock on
// every single Subscribe: at the default ceiling of 10 000 subscriptions
// that is a 10 000-entry scan blocking every other subscription
// operation, for a number the manager can just as well carry along.
func (m *Manager) totalItemsLocked() int { return m.totalItems }

// armTimer arms a clock.Clock.AfterFunc timer whose callback is tracked
// by m.wg for its whole lifetime — from the moment it is armed, not from
// the moment it fires.
//
// sync.WaitGroup requires that a positive Add which takes the counter off
// zero happens before Wait. Calling Add as the callback's first statement
// does not satisfy that: between "the timer fired and its goroutine was
// scheduled" and "the callback executed its first line" the counter is
// still zero, so a concurrent Wait can return while a backend call is
// about to start. Timer.Stop does not close the window either — it
// reports false precisely when the callback has already begun.
//
// Counting from arming closes it. The returned timer's Stop releases the
// counter when, and only when, it actually prevented the callback from
// running; otherwise the callback releases it on the way out. Exactly one
// of the two happens, and sync.Once makes a double release impossible
// even under a racing Stop.
//
// Self-rescheduling chains (schedulePoll, scheduleReap) arm the next
// timer from inside the current callback, before its deferred release
// runs, so the counter never dips to zero between links.
//
// The Add itself happens under m.mu, together with a shutdown check, and
// that pairing is what makes the whole scheme safe rather than merely
// well-intentioned. sync.WaitGroup forbids an Add that takes the counter
// off zero from racing a Wait, and Create used to be able to do exactly
// that: it releases m.mu after inserting the subscription and only then
// calls startRefreshing, so a BeginShutdown+Wait that won the mutex in
// between could observe a zero counter, return — and race this Add. The
// race detector reported it, and sync.WaitGroup itself can panic on it
// ("Add called concurrently with Wait"). BeginShutdown calls rootCancel
// while holding this same mutex, so once shutdown has begun no further
// Add can pass the check below, and Wait has nothing left to race.
//
// The returned Timer is nil, and ok false, when shutdown has already
// begun: there is no point arming a timer whose callback would only
// observe a cancelled context and return.
func (m *Manager) armTimer(d time.Duration, f func()) (clock.Timer, bool) {
	m.mu.Lock()
	if m.rootCtx.Err() != nil {
		m.mu.Unlock()
		return nil, false
	}
	m.wg.Add(1)
	m.mu.Unlock()

	var once sync.Once
	release := func() { once.Do(m.wg.Done) }
	t := m.clock.AfterFunc(d, func() {
		defer release()
		f()
	})
	return &trackedTimer{inner: t, release: release}, true
}

// goTracked starts f on a background goroutine tracked by m.wg, taking
// the WaitGroup slot under m.mu together with the shutdown check — the
// same pairing armTimer relies on, and for exactly the same reason.
//
// sync.WaitGroup forbids a positive Add that takes the counter off zero
// from racing a Wait. Create releases m.mu after inserting the
// subscription and only then calls startRefreshing, so a
// BeginShutdown+Wait that won the mutex in between could otherwise
// observe a zero counter, return — and race the Add that startPush's
// goroutines perform. BeginShutdown calls rootCancel while holding this
// same mutex, so once shutdown has begun no further Add can pass the
// check below, and Wait has nothing left to race.
//
// Reports false, having started nothing, when shutdown has already
// begun: the subscription's own context is cancelled by then, so there
// is no work left for f to do.
func (m *Manager) goTracked(f func()) bool {
	m.mu.Lock()
	if m.rootCtx.Err() != nil {
		m.mu.Unlock()
		return false
	}
	m.wg.Add(1)
	m.mu.Unlock()
	go func() {
		defer m.wg.Done()
		f()
	}()
	return true
}

// trackedTimer is armTimer's return value: a clock.Timer whose Stop also
// releases the WaitGroup counter armTimer took.
//
// The underlying timer is held in a named field rather than embedded, so
// Reset cannot be inherited by accident: armTimer's accounting is a
// one-shot arm/fire-or-stop pair, and resetting a stopped timer would
// re-arm a callback whose counter has already been released — a
// WaitGroup counter going negative, which panics. Nothing in this
// package resets a timer, and this makes that a compile-time fact
// instead of a comment.
type trackedTimer struct {
	inner   clock.Timer
	release func()
}

// Stop stops the underlying timer, releasing the WaitGroup counter if the
// callback was actually prevented from running.
func (t *trackedTimer) Stop() bool {
	stopped := t.inner.Stop()
	if stopped {
		t.release()
	}
	return stopped
}

// Reset is not supported on a wg-tracked timer; see trackedTimer.
func (t *trackedTimer) Reset(time.Duration) bool {
	panic("subscription: trackedTimer.Reset is not supported — arm a new timer via armTimer instead")
}

// C returns the underlying timer's channel. An AfterFunc timer's channel
// never fires (clock.Timer's own contract); this exists only to satisfy
// the interface.
func (t *trackedTimer) C() <-chan time.Time { return t.inner.C() }

// recoverBackgroundPanic recovers a panic occurring within op, a
// background call that reaches into third-party backend/telemetry code
// this library cannot fully trust (docs/backend-implementation.md) —
// turning what would otherwise be a process-crashing unrecovered panic (no
// net/http per-request recover exists on these bare goroutines) into a
// logged, contained failure. Call as `defer m.recoverBackgroundPanic("op")`
// at the top of the function whose body should be protected.
func (m *Manager) recoverBackgroundPanic(op string) {
	if r := recover(); r != nil {
		m.reportPanic(op, r)
	}
}

// reportPanic counts and logs a recovered panic.
func (m *Manager) reportPanic(op string, r any) {
	m.metrics.IncSubscriptionError("panic")
	m.log.Error("subscription: recovered panic in background call", "op", op, "panic", fmt.Sprint(r))
}

// terminate removes handle from the manager and cancels its context, the
// single mechanism used by Cancel and the reaper alike. It is a no-op
// (not an error) if handle is not found — see REQ-SUBSCRIPTION-014.
func (m *Manager) terminate(handle Handle) bool {
	m.mu.Lock()
	s, ok := m.subs[handle]
	if ok {
		delete(m.subs, handle)
		m.totalItems -= len(s.items)
	}
	m.mu.Unlock()
	if !ok {
		return false
	}
	s.cancel()
	s.stopPolling()
	s.releaseBuffers(m.budget)
	return true
}

// releaseBuffers returns every budgeted buffered sample this subscription
// still holds. Called on every path that removes a subscription — without
// it the server-wide budget leaks by the undelivered backlog of each
// cancelled or reaped subscription, and eventually refuses buffering to
// live ones on behalf of subscriptions that no longer exist.
func (s *subState) releaseBuffers(b *sampleBudget) {
	s.mu.Lock()
	items := append([]*itemState(nil), s.items...)
	s.mu.Unlock()
	for _, it := range items {
		it.mu.Lock()
		if it.enableBuffering {
			b.release(int64(len(it.buffer)))
		}
		it.buffer = nil
		// Set under the same lock that guards the release above, so an
		// applyUpdate racing this cannot slip a budget acquisition in
		// between the two.
		it.released = true
		it.mu.Unlock()
	}
}
