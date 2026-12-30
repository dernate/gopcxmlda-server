package subscription

import (
	"context"
	"errors"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/internal/backendslots"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// ErrTooManySubscriptions is returned by Create when
// Config.MaxConcurrentSubscriptions has been reached — a whole-operation
// SOAP fault at the server layer (E_OUTOFMEMORY is the closest standard
// code; REQ-LIMITS-001, ADR-020: this limit is an implementation policy,
// not a specification requirement).
var ErrTooManySubscriptions = errors.New("subscription: maximum number of concurrent subscriptions reached")

// ErrTooManyItems is returned by Create when Config.MaxTotalSubscribedItems
// would be exceeded — the server-wide item budget, distinct from the
// per-subscription and per-request item limits the server layer enforces.
// Mapped to the same E_OUTOFMEMORY fault as ErrTooManySubscriptions.
var ErrTooManyItems = errors.New("subscription: maximum number of subscribed items across all subscriptions reached")

// ErrShuttingDown is returned by Create once BeginShutdown has run: the
// Manager will accept no new subscriptions. The server layer maps this to
// an E_SERVERSTATE fault (the specification's code for "the server cannot
// perform this operation in its current state"), not the E_FAIL that a
// bare context.Canceled would otherwise produce.
var ErrShuttingDown = errors.New("subscription: server is shutting down")

// CreateItemRequest is one item requested in a Create call.
type CreateItemRequest struct {
	Ref              backend.ItemRef
	ClientItemHandle string
	// RequestedSamplingRate is the rate the client asks for. Zero or less
	// means that it names none, and gets Config.DefaultSamplingRate.
	RequestedSamplingRate time.Duration
	// FastestSamplingRate says that the client asks for "the fastest
	// practical rate" (§2.5.3, p.15), which is a rate of 0 on the wire.
	// RequestedSamplingRate is ignored then.
	//
	// backend.RateRequest has it the other way round: there 0 is the fastest
	// rate, as in the protocol, and Default marks a missing one. A backend
	// reads that type, while this one is filled in, and what is left out here
	// must not come to the greatest load there is.
	FastestSamplingRate bool
	// Deadband is 0-100, in percent of the item's engineering unit range,
	// see Manager.deadbands.
	Deadband        float64
	EnableBuffering bool
	// ReqType is the client's requested value type for this item
	// (§3.1.3's hierarchical ReqType, which SubscribeRequestItemList and
	// SubscribeRequestItem both carry). This engine stores it and hands
	// it back on every result; it never coerces itself — that is pure
	// xmlda.Value logic the server layer applies on the way out, exactly
	// as it does for Read.
	ReqType *xmlda.QName
}

// CreateRequest is the input to Manager.Create (the Subscribe operation's
// engine-facing shape).
type CreateRequest struct {
	Items               []CreateItemRequest
	ReturnValuesOnReply bool
	// SubscriptionPingRate is milliseconds-equivalent as a Duration; 0
	// means "use the server's own default" (REQ-SUBSCRIPTION-015).
	SubscriptionPingRate time.Duration
	// CheckItem, if set, is asked about every item the backend could read,
	// with its index in Items and its initial sample, before anything is
	// subscribed. A critical E_ code rejects the item just as if the
	// backend had returned it. The server layer uses it to turn down a
	// ReqType the item can never be converted to.
	CheckItem func(i int, sample backend.ItemSample) xmlda.ErrorCode
}

// CreateItemResult is one item's outcome from Create.
type CreateItemResult struct {
	ClientItemHandle    string
	RevisedSamplingRate time.Duration
	// ReqType echoes the requested type, for the server layer's coercion
	// step; nil if the client requested none.
	ReqType *xmlda.QName
	// ResultID is the zero ErrorCode iff this item was valid and is now
	// part of the subscription.
	ResultID xmlda.ErrorCode
	// Sample and HaveSample are populated iff ReturnValuesOnReply was
	// true and this item was valid.
	Sample     backend.ItemSample
	HaveSample bool
	// DiagnosticInfo is the backend's per-item diagnostic text for this
	// item's outcome, carried through so the server layer can honor
	// RequestOptions.ReturnDiagnosticInfo on Subscribe exactly as it does
	// on Read and Write.
	DiagnosticInfo string

	item  *itemState // nil if there is none
	first update     // its value, or what its read returned instead
}

// CreateResult is the outcome of Create. Handle is "" iff no item was
// valid — no subscription was created (REQ-SUBSCRIPTION-002).
type CreateResult struct {
	Handle Handle
	Items  []CreateItemResult
}

// Create validates req's items via backend.Reader.Read and, if at least
// one is valid, creates a new subscription and begins refreshing it:
// push-mode if the backend's Reader also implements
// backend.ChangeNotifier, poll-mode otherwise. A non-nil error is a
// whole-operation failure (the initial Read call failed); it is not used
// for per-item conditions, which are reported via each item's ResultID.
func (m *Manager) Create(ctx context.Context, req CreateRequest) (CreateResult, error) {
	// Advisory only, not atomic with the real insert below: this lets an
	// obviously-over-limit request fail fast without an unnecessary
	// backend.Reader.Read call. Two concurrent Create calls can both pass
	// this check before either has inserted — that race is closed by the
	// authoritative re-check under m.mu immediately before the insert.
	if m.cfg.MaxConcurrentSubscriptions > 0 && m.count() >= m.cfg.MaxConcurrentSubscriptions {
		return CreateResult{}, ErrTooManySubscriptions
	}

	readItems := make([]backend.ReadRequestItem, len(req.Items))
	for i, it := range req.Items {
		readItems[i] = backend.ReadRequestItem{Ref: it.Ref}
	}
	results, err := createCall(ctx, m, newCallKey("Read", req.Items), m.createGate,
		func(ctx context.Context) ([]backend.Result[backend.ItemSample], error) {
			return m.backend.Reader.Read(ctx, readItems)
		})
	if err != nil {
		return CreateResult{}, err
	}

	if len(results) != len(readItems) {
		m.logResultCount(opSubscribe, len(readItems), len(results))
		results = make([]backend.Result[backend.ItemSample], len(readItems))
		for i := range results {
			results[i].ResultID = backend.ErrorCodeFor(errResultCount)
		}
	} else {
		// The results are used after more calls into the backend, which can
		// take long. Everywhere else they are copied or used at once.
		results = slices.Clone(results)
	}

	pingRate := req.SubscriptionPingRate
	if pingRate <= 0 {
		pingRate = m.cfg.DefaultSubscriptionPingRate
	}
	if longest := m.cfg.MaxSubscriptionPingRate; longest > 0 {
		pingRate = min(pingRate, longest)
	}

	rates := m.negotiateSamplingRates(ctx, req.Items)

	bands, rangesNotAsked := m.deadbands(ctx, req.Items, results)

	var items []*itemState
	out := CreateResult{Items: make([]CreateItemResult, len(req.Items))}
	for i, it := range req.Items {
		res := results[i]
		rate := rates[i].granted
		// A success-with-caveat code from the initial read (S_CLAMP,
		// S_DATAQUEUEOVERFLOW) still describes a readable item, so it is
		// subscribed like any other; only a critical E_ code excludes it.
		// Treating every non-zero code as "invalid" silently dropped items
		// the backend had explicitly said were usable.
		usable := !isFailure(res.ResultID)
		resultID := res.ResultID
		if usable && req.CheckItem != nil {
			if code := req.CheckItem(i, res.Value); code.IsError() {
				usable, resultID = false, code
			}
		}
		if usable && rates[i].unsupported {
			// §3.5.2's own signal for "you asked for a rate I cannot do;
			// here is the one you get". A success code, so the item stays
			// subscribed and keeps delivering values. It replaces one of the
			// backend's, which is about the value: only this reply can say
			// that the rate is another.
			resultID = xmlda.SuccessUnsupportedRate
		}
		itemResult := CreateItemResult{
			ClientItemHandle:    it.ClientItemHandle,
			RevisedSamplingRate: rate,
			ReqType:             it.ReqType,
			ResultID:            resultID,
			DiagnosticInfo:      res.DiagnosticInfo,
		}
		if usable {
			itemResult.item = &itemState{
				ref:                 it.Ref,
				clientItemHandle:    it.ClientItemHandle,
				revisedSamplingRate: rate,
				deadband:            it.Deadband,
				band:                bands[i],
				enableBuffering:     it.EnableBuffering,
				reqType:             it.ReqType,
				haveLast:            true,
				last:                res.Value,
				cached:              res.Value,
				newest:              timeOf(res.Value, time.Time{}),
				floor:               timeOf(res.Value, time.Time{}),
				// The backend's code, not resultID: S_UNSUPPORTEDRATE
				// answers the Subscribe and says nothing about the value.
				lastResultID:       res.ResultID,
				lastDiagnosticInfo: res.DiagnosticInfo,
			}
			itemResult.first = update{sample: res.Value, haveSample: true, resultID: res.ResultID, diagnosticInfo: res.DiagnosticInfo,
				at: itemResult.item.newest}
			items = append(items, itemResult.item)
			if req.ReturnValuesOnReply {
				itemResult.Sample = res.Value
				itemResult.HaveSample = true
			}
		}
		out.Items[i] = itemResult
	}

	if len(items) == 0 {
		return out, nil // Handle stays "" — no subscription created
	}

	// The subscription's context carries the REQUEST's values, not
	// context.Background()'s.
	//
	// Everything a backend needs to authorize a call — the identity an
	// HTTP middleware put in the request context, a tenant, a trace — is
	// carried as context values, and Read, Write, Browse and
	// GetProperties all deliver them because the request context is what
	// reaches the backend. Building the subscription's own context from
	// m.rootCtx instead meant the Subscribe-time validation read carried
	// the caller's identity and every poll and every WatchItems after it
	// carried none: a mandatory-access-control backend authorized once and
	// then served an anonymous caller for the life of the subscription,
	// and one that correctly refused the anonymous poll made the
	// subscription go quiet with no way to see why.
	//
	// WithoutCancel keeps the values and drops the request's own
	// cancellation and deadline, which is exactly right: a subscription
	// outlives the Subscribe call that created it. Its lifetime is
	// governed by the cancel below — and BeginShutdown now calls that
	// explicitly for every subscription, since m.rootCtx is no longer an
	// ancestor that could propagate to it.
	ctx2, cancel := context.WithCancel(context.WithoutCancel(ctx))
	s := &subState{
		handle:              newHandle(),
		mgr:                 m,
		ctx:                 ctx2,
		cancel:              cancel,
		returnValuesOnReply: req.ReturnValuesOnReply,
		items:               items,
		pingRate:            pingRate,
		lastPolledAt:        m.clock.Now(),
		changedCh:           make(chan struct{}),
		callGate:            newCallGate("one subscription's polls", maxCallsPerSubscription, maxCallsPerSubscription*3/4, 0, 0),
	}

	// The shutdown check and the limit re-check must both happen in the
	// same critical section as the insert itself — otherwise either can
	// race a concurrent BeginShutdown/Create the same way the old
	// pre-Read-call-only limit check did (ADR-007 calls for an atomic
	// reject-if-over-limit check "at insert time", not merely "before the
	// backend call"). BeginShutdown holds this same mutex while calling
	// rootCancel (see manager.go), so if it wins the race, the check
	// below is guaranteed to observe m.rootCtx already cancelled; if
	// Create wins, the subscription is fully, normally registered before
	// any concurrent shutdown can proceed — never a half-registered,
	// orphaned entry that nothing would otherwise clean up (the reaper's
	// own chain stops rescheduling once shutdown begins).
	m.mu.Lock()
	if m.rootCtx.Err() != nil {
		m.mu.Unlock()
		cancel()
		return CreateResult{}, ErrShuttingDown
	}
	if m.cfg.MaxConcurrentSubscriptions > 0 && len(m.subs) >= m.cfg.MaxConcurrentSubscriptions {
		m.mu.Unlock()
		cancel()
		return CreateResult{}, ErrTooManySubscriptions
	}
	// The server-wide item budget, checked in the same critical section
	// for the same reason as the subscription count: a limit only on the
	// number of subscriptions says nothing about how much memory they
	// hold between them.
	if m.cfg.MaxTotalSubscribedItems > 0 &&
		m.totalItemsLocked()+len(items) > m.cfg.MaxTotalSubscribedItems {
		m.mu.Unlock()
		cancel()
		return CreateResult{}, ErrTooManyItems
	}
	m.subs[s.handle] = s
	m.totalItems += len(items)
	m.mu.Unlock()
	m.metrics.SetActiveSubscriptions(m.count())
	if rangesNotAsked != nil {
		rangesNotAsked(s.handle)
	}

	if !req.ReturnValuesOnReply {
		// The client does not have these values yet. Were the item to keep
		// its own, it would never hear of it. Only now, because the slots of
		// the sample budget are returned with the subscription.
		for _, it := range items {
			it.owe(m.waits.Add(1), m.cfg.MaxBufferedSamplesPerItem, m.budget, m.metrics)
		}
	}

	m.startRefreshing(ctx, s, newCallKey("WatchItems", req.Items))

	out.Handle = s.handle
	return out, nil
}

// Owe has the next refresh report the values of items, which are from a
// CreateResult of a request with ReturnValuesOnReply, but were left out of the
// reply. It is for use before the client gets the handle.
func (m *Manager) Owe(items []CreateItemResult) {
	for _, r := range items {
		if r.item != nil {
			r.item.oweFirst(r.first, m.waits.Add(1), m.cfg.MaxBufferedSamplesPerItem, m.budget, m.metrics)
		}
	}
}

// Cancel cancels the subscription identified by handle, freeing its
// resources and invalidating the handle for future PolledRefresh calls.
// If handle was part of an in-flight, still-blocked multi-handle
// PolledRefresh call, that call goes on for the other handles and returns
// immediately only if this was the last active one (§3.7.1). Cancelling an unknown or
// already-cancelled handle is a safe, idempotent no-op (returns false)
// rather than an error — REQ-SUBSCRIPTION-014, open-questions.md OQ-9.
func (m *Manager) Cancel(handle Handle) bool {
	found := m.terminate(handle)
	if found {
		m.metrics.SetActiveSubscriptions(m.count())
	}
	return found
}

// grantedRate is the sampling rate an item gets.
type grantedRate struct {
	granted time.Duration
	// unsupported is set if the client asked for another one. Asking for the
	// fastest is not asking for a particular one: "the server may respond
	// with … some value which represents the fastest practical rate" (§2.5.3,
	// p.17). Naming none is even less.
	unsupported bool
}

// negotiateSamplingRates decides at which rate each item is sampled.
func (m *Manager) negotiateSamplingRates(ctx context.Context, items []CreateItemRequest) []grantedRate {
	shortest := max(m.cfg.MinSamplingRate, 0)
	reqs := make([]backend.RateRequest, len(items))
	for i, it := range items {
		reqs[i] = backend.RateRequest{Ref: it.Ref, RequestedSamplingRate: it.RequestedSamplingRate}
		switch {
		case it.FastestSamplingRate:
			reqs[i].RequestedSamplingRate = 0
		case it.RequestedSamplingRate <= 0:
			reqs[i].RequestedSamplingRate, reqs[i].Default = max(m.cfg.DefaultSamplingRate, shortest), true
		default:
			reqs[i].RequestedSamplingRate = max(it.RequestedSamplingRate, shortest)
		}
	}
	revised := m.reviseSamplingRates(ctx, items, reqs)
	out := make([]grantedRate, len(items))
	for i, r := range reqs {
		rate := r.RequestedSamplingRate
		if rate == 0 {
			rate = shortest
		}
		if rate == 0 {
			rate = m.cfg.DefaultSamplingRate
		}
		// A zero or negative revision is "no opinion", not "sample
		// instantly": a rate of zero would make this item due on every
		// single tick of its subscription's shared timer.
		if revised != nil && revised[i] > 0 {
			rate = max(revised[i], shortest)
		}
		named := items[i].RequestedSamplingRate
		out[i] = grantedRate{granted: rate, unsupported: named > 0 && !items[i].FastestSamplingRate && rate != named}
	}
	return out
}

// reviseSamplingRates asks the backend, if it implements
// backend.SamplingRateReviser, which of the requested rates it can
// actually achieve. It returns one rate per item, or nil if there is no
// usable answer.
//
// Every failure mode here falls back to the requested rates rather than
// failing the Subscribe: a backend that cannot answer the question, or
// answers it with the wrong number of entries, is a reason to serve the
// subscription at the rate the client named — not a reason to refuse it.
func (m *Manager) reviseSamplingRates(ctx context.Context, items []CreateItemRequest, reqs []backend.RateRequest) []time.Duration {
	reviser, ok := m.backend.Reader.(backend.SamplingRateReviser)
	if !ok {
		return nil
	}
	forBackend := slices.Clone(reqs) // which may change them; reqs is needed again
	rates, err := createCall(ctx, m, newCallKey("ReviseSamplingRates", items), m.optionalGate,
		func(ctx context.Context) ([]time.Duration, error) {
			return reviser.ReviseSamplingRates(ctx, forBackend)
		})
	if err != nil {
		m.log.Warn("subscription: ReviseSamplingRates failed, honoring the requested rates",
			"error", err.Error())
		return nil
	}
	if len(rates) != len(reqs) {
		m.log.Warn("subscription: ReviseSamplingRates returned the wrong number of rates, honoring the requested rates",
			"requested", len(reqs), "returned", len(rates))
		return nil
	}
	return rates
}

// deadbands returns for each item how far its value has to move to be of
// interest, in the units of the value: Deadband is "the percentage of full
// engineering unit range of an item's value" (§3.5.1, p.57). It is 0, for any
// change, where no deadband is asked for or the range is not known. The
// specification has no other measure to take in that case, and a change too
// many does less harm than one the client never hears of.
//
// The range is that of the properties highEU and lowEU (§3.1.10, p.41). They
// are asked for once, so a later change of the range does not count.
//
// A Subscribe does not wait long for them, and leaves time for the calls that
// come after this one: without a range it only reports more, but if its request
// ends before WatchItems has answered, the subscription is never pushed.
//
// If GetProperties got no slot of Config.MaxConcurrentBackendCalls, notAsked
// logs that, for the subscription made of items; else it is nil.
func (m *Manager) deadbands(ctx context.Context, items []CreateItemRequest,
	read []backend.Result[backend.ItemSample]) (bands []float64, notAsked func(Handle)) {
	bands = make([]float64, len(items))
	if m.backend.Properties == nil {
		return bands, nil
	}
	high, low := xmlda.QName{Space: xmlda.Namespace, Local: "highEU"}, xmlda.QName{Space: xmlda.Namespace, Local: "lowEU"}
	var asked []int
	var askedItems []CreateItemRequest
	var reqs []backend.PropertyRequest
	for i, it := range items {
		if it.Deadband > 0 && !isFailure(read[i].ResultID) {
			asked, askedItems = append(asked, i), append(askedItems, it)
			reqs = append(reqs, backend.PropertyRequest{Ref: it.Ref, Names: []xmlda.QName{high, low}, IncludeValues: true})
		}
	}
	if len(asked) == 0 {
		return bands, nil
	}
	wait := maxRangeWait
	if deadline, ok := ctx.Deadline(); ok {
		wait = min(wait, time.Until(deadline)/4)
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	results, err := createCall(ctx, m, newCallKey("GetProperties", askedItems), m.rangeGate,
		func(ctx context.Context) ([]backend.Result[[]backend.Property], error) {
			return m.backend.Properties.GetProperties(ctx, reqs)
		})
	// Any client can cause these with every Subscribe.
	problem := func(kind, msg string, args ...any) {
		m.problems.Log(m.clock.Now(), m.log.Warn, kind, "GetProperties", msg, args...)
	}
	switch {
	case errors.Is(err, backendslots.ErrNotEntered):
		var names []string
		for _, it := range askedItems[:min(len(askedItems), namedItems)] {
			names = append(names, shortName(it.Ref))
		}
		cause, count := err.Error(), len(askedItems)
		// The handle is not there yet. The ranges are not asked for again.
		//
		// The handle is the subject, so of many subscriptions within a
		// repeated.LogInterval the first repeated.MaxSubjects and one more
		// are named. The others are in the "count" of a summary, which is
		// logged with the first problem after the interval, or at shutdown.
		return bands, func(handle Handle) {
			m.problems.Log(m.clock.Now(), m.log.Warn, "range not called", handle.Short(),
				"subscription: GetProperties for the engineering unit ranges was not called, ignoring the deadbands",
				"handle", handle.Short(), "items", count, "first", strings.Join(names, ", "), "error", cause)
		}
	case errors.Is(err, context.DeadlineExceeded):
		problem("range timeout", "subscription: GetProperties did not return the engineering unit ranges in time, ignoring the deadbands",
			"error", err.Error())
		return bands, nil
	case err != nil:
		problem("range error", "subscription: GetProperties for the engineering unit ranges failed, ignoring the deadbands",
			"error", err.Error())
		return bands, nil
	case len(results) != len(reqs):
		problem("range count", "subscription: GetProperties returned the wrong number of results, ignoring the deadbands",
			"requested", len(reqs), "returned", len(results))
		return bands, nil
	}
	for n, i := range asked {
		limits := map[xmlda.QName]float64{}
		for _, p := range results[n].Value {
			if name := p.QName(); (name == high || name == low) && !isFailure(p.ResultID) {
				if v, ok := p.Value.NumericAsFloat64(); ok {
					limits[name] = v
				}
			}
		}
		if size := limits[high] - limits[low]; len(limits) == 2 && size > 0 && !math.IsInf(size, 0) {
			bands[i] = items[i].Deadband / 100 * size
		}
	}
	return bands, nil
}

// namedItems is how many items a log line about several names.
const namedItems = 5

// shortName is an item's name, with its path, for a log line.
func shortName(ref backend.ItemRef) string {
	const most = 100
	name := ref.ItemName
	if ref.ItemPath != "" {
		name = ref.ItemPath + " " + name
	}
	if len(name) > most {
		name = name[:most] + "..."
	}
	return strconv.QuoteToASCII(name)
}
