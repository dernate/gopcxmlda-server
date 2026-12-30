// Package server provides the HTTP-facing composition root for an OPC
// XML-DA server built on this library: an http.Handler (Handler) plus an
// optional net/http.Server convenience wrapper (Server). This is the only
// package that imports both internal/soap and internal/wire — see
// docs/architecture/package-structure.md.
package server

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock"
	"github.com/dernate/gopcxmlda-server/internal/backendslots"
	"github.com/dernate/gopcxmlda-server/internal/repeated"
	"github.com/dernate/gopcxmlda-server/internal/soap"
	"github.com/dernate/gopcxmlda-server/internal/subscription"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/telemetry"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// Handler is an http.Handler implementing the OPC XML-DA SOAP endpoint.
//
// Server is the simplest way to serve it. An application that mounts it in
// an http.Server of its own has to provide what Server does beside: the
// timeouts for headers and idle connections (Config.ReadHeaderTimeout,
// Config.IdleTimeout), and what Config.ResponseWriteTimeout says about the
// send buffer and HTTP/2, which net/http offers over TLS unless
// http.Server.Protocols says otherwise.
type Handler struct {
	cfg     Config
	backend backend.Backend
	clk     clock.Clock
	log     telemetry.Logger
	metrics telemetry.Metrics
	subs    *subscription.Manager

	// responses does nothing outside of the schema validation of all
	// responses the tests cause; see capture_on.go.
	responses responseCapture

	// statusVal/statusFresh/statusOK memoize the pre-dispatch server
	// status for Config.StatusCacheTTL — see statusFor.
	//
	// statusLock is a buffered channel of capacity 1 rather than a
	// sync.Mutex, because the lock is deliberately held across the backend
	// call and a caller must be able to give up on it. sync.Mutex has no
	// cancellable Lock, so waiting on one with a context meant parking a
	// goroutine per waiter — and against a backend that ignores ctx and
	// never returns, those goroutines never came back either: the request
	// itself timed out and freed its MaxConcurrentRequests slot, so the
	// leak scaled with the request RATE and nothing bounded it. A channel
	// send composes with ctx.Done() in one select and costs no goroutine.
	statusLock chan struct{}
	// statusTicket is that of the fetch for the cache in flight, so that
	// requests that give it up can tell whether the backend was called; nil
	// without Config.MaxConcurrentBackendCalls.
	statusTicket atomic.Pointer[backendslots.Ticket]
	statusVal    backend.ServerStatus
	statusFresh  time.Time
	statusOK     bool
	// lastCheck is the outcome of the last completed status fetch, failed
	// ones included; nil before the first. Apart from the cache, so that
	// Stats can read it while a fetch holds the lock.
	lastCheck atomic.Pointer[backendCheck]
	// statusWarnOnce keeps a backend that reports an invalid ServerStatus
	// from logging the same complaint on every single request.
	statusWarnOnce sync.Once
	// versionWarnOnce does the same for a missing ProductVersion.
	versionWarnOnce sync.Once
	// timestampWarnOnce does the same for items without a timestamp: a
	// backend that sets none does so for each item, on every request.
	timestampWarnOnce sync.Once
	// droppedValueWarnOnce does the same for values that are not sent
	// because of their quality.
	droppedValueWarnOnce sync.Once
	// problems limits what logItemProblem and the functions that use it
	// write.
	problems repeated.Events
	// created stands in for a StartTime the backend does not report.
	created time.Time
	// invalidState holds the undefined ServerState the backend last
	// reported (a string), or "" while its state is valid — see
	// checkedState.
	invalidState atomic.Value
	// lastStatus is what the backend last reported, however old, and nil
	// before it did; see faultWriter and statusByDeadline.
	lastStatus atomic.Pointer[backend.ServerStatus]
	// loggedCodes and loggedLocales are what noteCode and noteUntranslated
	// have logged.
	loggedCodes, loggedLocales onceEach

	// cpKey authenticates Browse continuation points. Generated per
	// Handler and never persisted — see continuation.go.
	cpKey []byte

	// shuttingDown flips once BeginShutdown/Shutdown has been called, so a
	// readiness probe can fail before the server starts refusing work —
	// otherwise the load balancer keeps sending requests until the last
	// moment. See Stats/HealthHandler.
	shuttingDown atomic.Bool

	// calls is the bound of Config.MaxConcurrentBackendCalls, shared with subs;
	// nil when there is none.
	calls *backendslots.Limiter

	// reqSem bounds in-flight requests (Config.MaxConcurrentRequests);
	// nil when the limit is disabled.
	reqSem chan struct{}
	// pollSem is the sub-budget SubscriptionPolledRefresh draws from on
	// top of reqSem (Config.MaxConcurrentPolledRefresh); nil when that
	// limit is disabled. A long poll holds its slot for up to
	// MaxPolledRefreshWait, so without a class of its own it starves
	// every operation that answers in milliseconds.
	pollSem chan struct{}
	// memory is the budget for what requests in flight buffer
	// (Config.MaxBufferedBytes).
	memory *memoryBudget
	// origins refuses cross-site requests and unwanted host names.
	origins *originPolicy
}

// normalizeStatus checks a backend-supplied ServerStatus for the
// invariants the wire format depends on, logs once if any is violated,
// and substitutes the one default that keeps the response schema-valid.
//
// backend.Backend.Validate only checks that the capabilities are non-nil;
// nothing validated what GetStatus actually returned. An empty State is
// the consequential one: ReplyBase omits the attribute when it is empty,
// and ServerState is use="required" in the schema — so a single forgotten
// field in a backend made EVERY response this server produced
// schema-invalid, with nothing anywhere reporting it.
//
// §3.2.2 requires "valid values for all of the items". For a missing
// StartTime there is one: this Handler is the server a client sees, so the
// time it was created is when that was started, and it is constant. (The
// attribute is mandatory, and the zero time would claim the year 1.) A
// missing ProductVersion or list of locales is reported but not replaced,
// as only the application knows them; the schema allows both to be absent.
func (h *Handler) normalizeStatus(st backend.ServerStatus) backend.ServerStatus {
	// It is kept, while the backend may go on to use its slice.
	st.SupportedLocaleIDs = slices.Clone(st.SupportedLocaleIDs)
	h.logAlteredText("ProductVersion", "", st.ProductVersion)
	h.logAlteredText("StatusInfo", "", st.StatusInfo)
	h.logAlteredText("VendorInfo", "", st.VendorInfo)
	for _, id := range st.SupportedLocaleIDs {
		h.logAlteredText("SupportedLocaleIDs", "", id) // RevisedLocaleID is one of them
	}
	if problems := validateServerStatus(st); len(problems) > 0 {
		h.statusWarnOnce.Do(func() {
			h.log.Error("backend GetStatus returned an incomplete ServerStatus; "+
				"see backend.ServerStatus's field documentation",
				"problems", strings.Join(problems, "; "))
		})
	}
	if st.ProductVersion == "" {
		// Apart from the above, because the reply is valid without it.
		h.versionWarnOnce.Do(func() {
			h.log.Warn("backend GetStatus reports no ProductVersion; clients will not see one, " +
				"though the specification expects \"Major.Minor.Build\"")
		})
	}
	if st.State == "" {
		st.State = xmlda.ServerStateRunning
	}
	if st.StartTime.IsZero() {
		st.StartTime = h.created
	}
	st.State = h.checkedState(st.State)
	h.lastStatus.Store(&st)
	return st
}

// checkedState returns s if it is one of the six states §3.1.7 defines,
// and "failed" otherwise.
//
// Any other value makes every reply schema-invalid and, worse, passes the
// state check of every operation. What the backend meant is unknown, but
// it did say something; a misspelt "Failed" or "Suspended" must not count
// as operational. Under "failed" the server rejects all calls "except
// GetStatus with a SOAP fault" (§2.6), so clients get no doubtful data and
// can still ask for the state. It is logged each time a new invalid value
// appears, not on every request.
func (h *Handler) checkedState(s xmlda.ServerState) xmlda.ServerState {
	switch s {
	case xmlda.ServerStateRunning, xmlda.ServerStateFailed, xmlda.ServerStateNoConfig,
		xmlda.ServerStateSuspended, xmlda.ServerStateTest, xmlda.ServerStateCommFault:
		h.invalidState.Store("")
		return s
	}
	if h.invalidState.Swap(string(s)) != string(s) {
		h.log.Error("backend GetStatus returned a ServerState that does not exist; treating it as \"failed\"",
			"state", string(s))
	}
	return xmlda.ServerStateFailed
}

// validateServerStatus lists the ways st violates the invariants
// backend.ServerStatus documents, or nil if it holds none.
func validateServerStatus(st backend.ServerStatus) []string {
	var problems []string
	if st.State == "" {
		problems = append(problems, "State is empty (ServerState is required on every reply; assuming \"running\")")
	}
	if st.StartTime.IsZero() {
		problems = append(problems, "StartTime is the zero time (REQ-STATUS-003 requires the real process start time; using the time this Handler was created)")
	}
	if len(st.SupportedLocaleIDs) == 0 {
		problems = append(problems, "SupportedLocaleIDs is empty (REQ-STATUS-004 requires at least one entry)")
	}
	return problems
}

// requiresFault applies Config.RequiresFault, or DefaultRequiresFault when
// the application supplied none.
func (h *Handler) requiresFault(op string, state xmlda.ServerState) (bool, xmlda.ErrorCode) {
	if h.cfg.RequiresFault != nil {
		refuse, code := h.cfg.RequiresFault(op, state)
		if refuse {
			code = h.sendableFaultCode(op, code)
		}
		return refuse, code
	}
	return DefaultRequiresFault(op, state)
}

// acquireRequestSlot takes one of Config.MaxConcurrentRequests in-flight
// slots, reporting false if none is free. The returned release function is
// a no-op when the limit is disabled, so callers can defer it
// unconditionally.
func (h *Handler) acquireRequestSlot() (release func(), ok bool) {
	return acquire(h.reqSem)
}

// acquireOperationSlot takes the per-class slot an operation needs on top
// of its general request slot. Only SubscriptionPolledRefresh has one:
// it is the only operation that holds its slot for a duration the client
// chooses (up to Config.MaxPolledRefreshWait), so it is the only one that
// can starve the rest.
func (h *Handler) acquireOperationSlot(opName string) (release func(), ok bool) {
	if opName != "SubscriptionPolledRefresh" {
		return func() {}, true
	}
	return acquire(h.pollSem)
}

// acquire takes one slot from sem, or reports false if none is free. A nil
// sem means the limit is disabled.
func acquire(sem chan struct{}) (release func(), ok bool) {
	if sem == nil {
		return func() {}, true
	}
	select {
	case sem <- struct{}{}:
		return func() { <-sem }, true
	default:
		return func() {}, false
	}
}

// statusFor returns the server status ServeHTTP uses to evaluate
// Config.RequiresFault before dispatching opName (REQ-SERVER-002),
// reusing a recent fetch for up to Config.StatusCacheTTL.
//
// GetStatus is deliberately exempt: that operation *is* the status
// question, so it always gets a live read, which handleGetStatus then
// uses directly rather than re-fetching. Every other operation only
// needs State, which does not change on a millisecond scale — and
// without memoization each of them costs an extra backend GetStatus
// call, doubling the load on a backend that reaches a device to answer
// one.
//
// The lock is held across the backend call deliberately: that collapses
// a burst of concurrent requests into a single fetch, which is the point
// of the cache, rather than letting every miss start its own. A backend
// error is never cached — the next request retries.
func (h *Handler) statusFor(ctx context.Context, opName string) (backend.ServerStatus, error) {
	if h.cfg.StatusCacheTTL < 0 || opName == "GetStatus" {
		st, err := observeBackend(ctx, h, "GetStatus", h.cfg.BackendTimeout, func(ctx context.Context) (backend.ServerStatus, error) {
			return h.backend.Status.GetStatus(ctx)
		})
		if err != nil {
			h.noteBackend(st, err)
			return backend.ServerStatus{}, err
		}
		st = h.normalizeStatus(st)
		h.noteBackend(st, nil)
		// A live read supersedes whatever the cache holds: a state change
		// observed here must not be masked by an older entry.
		h.storeStatus(ctx, st)
		return st, nil
	}
	// Acquiring the cache lock is itself cancellable, so a client that has
	// already hung up is never parked behind a backend it will not hear
	// from.
	select {
	case h.statusLock <- struct{}{}:
	case <-ctx.Done():
		return backend.ServerStatus{}, h.statusGivenUp(ctx)
	}
	now := h.clk.Now()
	if h.statusOK && now.Sub(h.statusFresh) < h.cfg.StatusCacheTTL {
		st := h.statusVal
		<-h.statusLock
		return st, nil
	}

	// The lock is released by the FETCH, not by whoever is waiting for it.
	//
	// That distinction is the whole point of holding it across the backend
	// call: it collapses a burst into one fetch. Releasing it when a
	// waiter gives up instead let the next request start a second fetch
	// against a backend that had not answered the first, so that the calls
	// stuck in a backend that does not answer grew with the request rate.
	// Held until the fetch ends, there is one fetch at a time, and the other
	// requests give up cheaply below. The fetch ends with the call, or after
	// BackendTimeout: a GetStatus that ignores its context is then left
	// behind, and the next request starts another. So its stuck calls grow by
	// one per BackendTimeout, without limit; with a negative BackendTimeout
	// there is never more than one.
	done := make(chan statusFetch, 1)
	go func() {
		var f statusFetch
		// This goroutine is outside ServeHTTP's recover, so a panic in the
		// backend — which observeBackend re-raises here — would end the
		// whole process. It becomes an error for whoever is waiting, and
		// it is logged here because by now that may be nobody. Whatever
		// happens, the lock is released and the waiter answered.
		defer func() {
			if rec := recover(); rec != nil {
				h.logPanic("GetStatus", rec)
				f = statusFetch{err: errBackendPanicked}
			}
			h.noteBackend(f.st, f.err)
			h.answerFetch(done, f)
		}()
		// Detached from the request's deadline on purpose. This fetch
		// serves whoever asks next as much as the request that started
		// it, and — more importantly — the lock must stay held until the
		// fetch ends, not until the first waiter's 50 ms elapses.
		// Bounding it by the request context instead released the lock
		// while the backend was still stuck, so the next request started
		// another fetch, and the count of permanently-blocked goroutines
		// grew with the request rate. BackendTimeout is what bounds it, and its
		// context is cancelled when it ends, answered or given up.
		fetchCtx, endFetch := context.WithCancel(context.WithoutCancel(ctx))
		defer endFetch()
		ticket := h.calls.Ticket()
		h.statusTicket.Store(ticket)
		defer h.statusTicket.Store(nil)
		f.st, f.err = observeTicket(fetchCtx, h, "GetStatus", h.cfg.BackendTimeout, ticket,
			func(ctx context.Context) (backend.ServerStatus, error) {
				return h.backend.Status.GetStatus(ctx)
			})
		if f.err == nil {
			f.st = h.normalizeStatus(f.st)
			h.statusVal, h.statusFresh, h.statusOK = f.st, now, true
		}
	}()

	select {
	case f := <-done:
		if f.err != nil {
			return backend.ServerStatus{}, f.err
		}
		return f.st, nil
	case <-ctx.Done():
		return backend.ServerStatus{}, h.statusGivenUp(ctx)
	}
}

// statusGivenUp is the error of a request that stops waiting for the fetch of
// the state.
func (h *Handler) statusGivenUp(ctx context.Context) error {
	if t := h.statusTicket.Load(); t.Waiting() {
		return t.NotEntered(ctx.Err())
	}
	return ctx.Err()
}

// statusFetch is the outcome of one GetStatus call.
type statusFetch struct {
	st  backend.ServerStatus
	err error
}

// answerFetch ends a fetch: it releases statusLock and answers the waiter,
// in this order. The request the waiter serves may be over as soon as it is
// answered, and Stats must not find a fetch in flight then.
func (h *Handler) answerFetch(done chan<- statusFetch, f statusFetch) {
	<-h.statusLock
	done <- f
}

// storeStatus records st as the current cached status, unless ctx is done
// first — the same cancellable acquisition statusFor uses, so a client
// that has hung up never waits on a backend it will not hear from.
func (h *Handler) storeStatus(ctx context.Context, st backend.ServerStatus) {
	select {
	case h.statusLock <- struct{}{}:
	case <-ctx.Done():
		return
	}
	h.statusVal, h.statusFresh, h.statusOK = st, h.clk.Now(), true
	<-h.statusLock
}

// backendCheck is the outcome of a status fetch, for Stats.
type backendCheck struct {
	up    bool
	state xmlda.ServerState
	at    time.Time
}

// noteBackend records how a status fetch ended.
func (h *Handler) noteBackend(st backend.ServerStatus, err error) {
	if errors.Is(err, context.Canceled) {
		return // the client hung up, which says nothing about the backend
	}
	h.lastCheck.Store(&backendCheck{up: err == nil, state: st.State, at: h.clk.Now()})
}

// checkSOAPAction compares the request's SOAPAction header against the
// value conventional for the operation the body actually contains, and
// logs a mismatch at debug level.
//
// It never rejects. Dispatch is by body element name, which is the
// authoritative and more robust signal, and real clients are careless
// here: some omit the header, some send it unquoted, some send an empty
// string (which SOAP 1.1 explicitly permits as "no intent expressed").
// Faulting on any of that would break interoperability for no protocol
// benefit. But a header that names a *different* operation than the body
// is a genuine client bug worth being able to see, and until now
// wire.Operation.SOAPAction was computed for all eight operations and
// then never read by anything.
func (h *Handler) checkSOAPAction(r *http.Request, op wire.Operation) {
	raw := strings.TrimSpace(r.Header.Get("SOAPAction"))
	raw = strings.Trim(raw, `"`)
	if raw == "" || raw == op.SOAPAction {
		return
	}
	h.log.Debug("SOAPAction header does not match the operation in the request body",
		"operation", op.Name.Local, "header", raw, "expected", op.SOAPAction)
}

// New constructs a Handler. It validates deps.Backend (Status and Reader
// are required — backend.Backend.Validate) and cfg (see Config) so that a
// mistake in either fails fast at construction rather than behaving
// unpredictably at request time.
func New(deps Deps, cfg Config) (*Handler, error) {
	if err := deps.Backend.Validate(); err != nil {
		return nil, err
	}
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	cfg = cfg.WithDefaults()
	origins, err := newOriginPolicy(cfg)
	if err != nil {
		return nil, err
	}

	clk := deps.Clock
	if clk == nil {
		clk = clock.Real{}
	}
	log := deps.Logger
	if log == nil {
		log = telemetry.NoopLogger()
	}
	metrics := deps.Metrics
	if metrics == nil {
		metrics = telemetry.NoopMetrics()
	}

	cpKey, err := newContinuationKey()
	if err != nil {
		return nil, err
	}

	var reqSem chan struct{}
	if cfg.MaxConcurrentRequests > 0 {
		reqSem = make(chan struct{}, cfg.MaxConcurrentRequests)
	}
	var pollSem chan struct{}
	if cfg.MaxConcurrentPolledRefresh > 0 {
		pollSem = make(chan struct{}, cfg.MaxConcurrentPolledRefresh)
	}

	calls := backendslots.New(cfg.MaxConcurrentBackendCalls)
	subsCfg := cfg.subscriptionConfig()
	subsCfg.Calls = calls // one bound for both
	subs := subscription.NewManager(deps.Backend, clk, log, metrics, subsCfg)

	h := &Handler{
		cfg:        cfg,
		statusLock: make(chan struct{}, 1),
		backend:    deps.Backend,
		clk:        clk,
		created:    clk.Now(),
		log:        log,
		metrics:    metrics,
		subs:       subs,
		calls:      calls,
		cpKey:      cpKey,
		reqSem:     reqSem,
		pollSem:    pollSem,
		origins:    origins,
		memory:     &memoryBudget{limit: cfg.MaxBufferedBytes},
	}
	h.invalidState.Store("")
	h.responses = newResponseCapture()
	return h, nil
}

// Shutdown cancels every subscription (unblocking in-flight
// SubscriptionPolledRefresh calls immediately) and waits for background
// goroutines to exit, bounded by ctx. Callers embedding Handler in their
// own http.Server must call this before http.Server.Shutdown — see
// docs/architecture/architecture.md.
func (h *Handler) Shutdown(ctx context.Context) error {
	h.BeginShutdown()
	return h.wait(ctx)
}

// wait waits for the background goroutines of the subscriptions, and then
// logs what has only been counted so far.
func (h *Handler) wait(ctx context.Context) error {
	defer func() { h.problems.Flush(h.clk.Now()) }()
	return h.subs.Wait(ctx)
}

// BeginShutdown cancels every subscription without waiting for
// background goroutines to exit — see subscription.Manager.BeginShutdown.
func (h *Handler) BeginShutdown() {
	h.shuttingDown.Store(true)
	h.subs.BeginShutdown()
	h.calls.Close() // nobody waits for the backend from here on
	h.problems.Flush(h.clk.Now())
}

// errBackendPanicked is what statusFor's waiters get when the fetch they
// waited for panicked. The panic itself has been logged by then.
var errBackendPanicked = errors.New("server: the backend panicked")

// logPanic logs a recovered panic; it must be called from the deferred
// function that recovered it. A panic raised inside a backend call was
// re-raised by callBounded and carries the stack it actually happened on;
// debug.Stack() would only show the re-raise.
func (h *Handler) logPanic(operation string, rec any) {
	stack := debug.Stack()
	if bp, ok := rec.(backendPanic); ok {
		rec, stack = bp.value, bp.stack
	}
	h.log.Error("panic recovered while handling request",
		"operation", operation, "panic", rec, "stack", string(stack))
}

// ServeHTTP implements http.Handler.
//
// A panic anywhere below (most plausibly inside an application-supplied
// backend.Backend method) is recovered here rather than propagating to
// net/http's own per-connection recover, which would abort the
// connection with no SOAP Fault, no metrics, and no telemetry.Logger
// record — degrading every other in-flight request on that connection
// for a failure isolated to one call.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Captured before anything else, so ReplyBase.RcvTime is genuinely the
	// receipt time rather than "whenever this handler last looked at the
	// clock" (see opContext).
	rcvTime := h.clk.Now()

	// Every response below goes through the wrapper, faults and plain HTTP
	// errors included, so that none is written without a deadline. The
	// original is kept for MaxBytesReader, which has net/http close the
	// connection after an oversized body only if it recognizes the writer.
	connWriter := w
	w, captured := h.responses.of(w, r)
	defer captured()
	mem := &requestMemory{budget: h.memory}
	defer mem.close()
	dw := &deadlineWriter{ResponseWriter: w, timeout: h.cfg.ResponseWriteTimeout, minRate: minResponseRate, mem: mem}
	fw := &faultWriter{ResponseWriter: dw, h: h}
	w = fw

	opName := "unknown"
	// The SOAP version of the reply. As long as the Envelope is not processed,
	// faultVersion decides it, from what has been seen of the request.
	version := apparentVersion(r, nil)
	fw.unprocessed = &version
	// Measured for EVERY request, including the ones rejected before an
	// operation is even known — a latency series with the failures cut out
	// hides exactly the requests an operator is looking for.
	defer func() {
		h.metrics.ObserveRequestLatency(opName, h.clk.Now().Sub(rcvTime))
	}()
	defer func() {
		// The client is gone or does not read. What still fits the socket's
		// buffers goes unnoticed; there is no error to see in that case.
		if dw.err != nil {
			h.log.Warn("the response could not be sent completely", "operation", opName, "error", dw.err.Error())
			h.metrics.IncRequestError(opName, "response_not_sent")
		}
	}()
	defer func() {
		if rec := recover(); rec != nil {
			h.logPanic(opName, rec)
			h.metrics.IncRequestError(opName, "panic")
			writeFault(w, version, fault(xmlda.ErrFail, xmlda.StandardErrorText(xmlda.ErrFail)))
		}
	}()

	// Set before the first response that can be sent without reading the
	// body: net/http drains what is left of it, and would otherwise wait
	// for a stalled sender there.
	conn := http.NewResponseController(connWriter)
	if h.cfg.BodyReadTimeout > 0 {
		// The error is http.ErrNotSupported — a middleware without Unwrap,
		// or a test recorder. Config.BodyReadTimeout documents that.
		_ = conn.SetReadDeadline(time.Now().Add(h.cfg.BodyReadTimeout))
	}

	if !h.admitOrigin(w, r) {
		return
	}

	// Transport-level rejections below emit no SOAP envelope at all, so
	// they use the HTTP status code that actually describes them. Every
	// response that *does* carry a SOAP Fault goes through writeFault and
	// has faultStatus.
	if r.Method != http.MethodPost {
		// RFC 9110 §15.5.6 makes the Allow header mandatory on a 405.
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed: OPC XML-DA is POST-only", http.StatusMethodNotAllowed)
		return
	}

	// Admission control before the body is even read: a request this
	// server has no capacity for should not first be allowed to allocate
	// MaxRequestBodyBytes. A queued request would only convert exhaustion
	// into unbounded latency.
	release, ok := h.acquireRequestSlot()
	if !ok {
		// opName is still "unknown" here by construction: admission
		// control runs before the body is read, which is the point. The
		// SOAP version is only known from the media type for that reason.
		h.refuseBusy(w, version, opName, "", h.cfg.MaxConcurrentRequests)
		return
	}
	defer release()

	// A Content-Type check, deliberately narrow. OPC XML-DA is SOAP 1.1
	// over HTTP, whose binding names text/xml; real clients also send
	// application/soap+xml, and some send nothing at all — all three are
	// accepted, because rejecting a well-formed request over a header is
	// the kind of strictness that breaks interoperability for no protocol
	// benefit. What is refused is a type that positively claims to be
	// something else. This is not what keeps other web sites out: a page
	// can send a body without any type. admitOrigin does that.
	if ct := r.Header.Get("Content-Type"); ct != "" && !acceptableContentType(ct) {
		h.metrics.IncRequestError(opName, "unsupported_media_type")
		w.Header().Set("Accept", "text/xml, application/soap+xml")
		http.Error(w, "unsupported media type: expected text/xml or application/soap+xml",
			http.StatusUnsupportedMediaType)
		return
	}

	r.Body = http.MaxBytesReader(connWriter, r.Body, h.cfg.MaxRequestBodyBytes)
	body, err := readAccounted(r.Body, r.ContentLength, mem)
	// From here on the body can say, or what was read of it.
	version = apparentVersion(r, body)
	if errors.Is(err, errBudgetExhausted) || errors.Is(err, errBudgetTooSmall) {
		h.refuseMemory(w, version, opName, err, true)
		return
	}
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			h.refuseTooLarge(w, version)
			return
		}
		h.metrics.IncParseError()
		if errors.Is(err, os.ErrDeadlineExceeded) {
			w.Header().Set("Connection", "close")
			http.Error(w, "the request body did not arrive in time", http.StatusRequestTimeout)
			return
		}
		http.Error(w, "unable to read request body", http.StatusBadRequest)
		return
	}
	if h.cfg.BodyReadTimeout > 0 {
		// The deadline was for the body only. net/http currently clears it
		// at the end of the body as well; if it ever did not, an expired
		// one would look like a lost connection and cancel a long poll.
		_ = conn.SetReadDeadline(time.Time{})
	}

	// What decoding takes is reserved at once, before it starts. The
	// request keeps it to the end, as it does what was decoded.
	if err := mem.reserve(decodeCost(body)); err != nil {
		h.refuseMemory(w, version, opName, err, true)
		return
	}

	charsets, err := wire.CharsetsOfContentType(r.Header.Values("Content-Type"))
	if err != nil {
		h.metrics.IncParseError()
		writeFault(w, version, h.unreadableFault(opName, "malformed request: ", err))
		return
	}

	// One Document for the whole request: its namespace-prefix table is
	// built once here and reused by the typed decode in each handler,
	// instead of being rebuilt from scratch per decode.
	doc, err := wire.NewDocumentWithCharset(body, charsets, wire.DocumentLimits{
		MaxElementDepth:    h.cfg.MaxElementDepth,
		MaxSize:            h.cfg.MaxRequestBodyBytes,
		MaxNamespaceLength: h.cfg.MaxIdentifierLength,
		MaxItems:           h.cfg.MaxItemsPerRequest,
	})
	if err != nil {
		var refused *wire.DocumentError
		if errors.As(err, &refused) {
			// If the scan of the document got to the root element, it knows
			// its name better than a look at the head of the body.
			if refused.RootLocal != "" {
				version = faultVersion(r, xml.Name{Space: refused.EnvelopeNamespace, Local: refused.RootLocal})
			}
			fw.refused = refused
		}
		var tooMany *wire.TooManyItemsError
		var tooLong *wire.NamespaceTooLongError
		if errors.As(err, &tooMany) || errors.As(err, &tooLong) {
			// Not a malformed document but one over a configured limit.
			if name := refused.Operation.Name.Local; name != "" {
				opName = name
				h.metrics.IncRequest(opName)
			}
			if tooMany != nil {
				// The handlers check the decoded lists as well, but by then
				// the memory the limit is there to save has been used.
				h.metrics.IncRequestError(opName, "limit_exceeded")
				writeFault(w, version, sendersFault(limitExceededFault(fmt.Sprintf(
					"too many <%s> in one %s request (maximum %d)", tooMany.Element, opName, tooMany.Limit))))
				return
			}
			// One of the strings Config.MaxIdentifierLength is about.
			// Checking it there, once, covers every place a name can be
			// used in.
			h.refuseOverlong(w, version, opName, "namespace name", xmlda.ErrOutOfMemory)
			return
		}
		var tooLarge *wire.DocumentTooLargeError
		if errors.As(err, &tooLarge) {
			h.refuseTooLarge(w, version)
			return
		}
		// Bucket 1: not well-formed XML/SOAP at all.
		h.metrics.IncParseError()
		writeFault(w, version, h.unreadableFault(opName, "malformed request: ", err))
		return
	}
	// From here on, answer in the version the peer spoke: a SOAP 1.2
	// client handed a 1.1 envelope discards it, losing the very payload or
	// error code it was waiting for.
	version = soapVersion(doc)
	fw.doc = doc
	// A document that is no Envelope of a version the server speaks can get to
	// the decoding of an operation, which refuses it. Its faults are answered
	// by the same rule as those given here.
	root := xml.Name{Space: doc.EnvelopeNamespace()}
	if doc.IsEnvelope() {
		root.Local = "Envelope"
	}
	if _, ok := envelopeVersion(root); ok {
		fw.unprocessed = nil
	} else {
		refusal := faultVersion(r, root)
		fw.unprocessed = &refusal
	}
	// An Envelope of another version of SOAP is not to be processed (SOAP 1.1
	// §4.1.2). One without a namespace is taken for SOAP 1.1: there are
	// clients that send it.
	if ns := doc.EnvelopeNamespace(); ns != "" && ns != soap.NS11 && ns != soap.NS12 && doc.IsEnvelope() {
		h.metrics.IncParseError()
		writeFault(w, version, versionMismatchFault())
		return
	}
	h.logDoubtfulCharset(doc)
	if reason := envelopeStructureError(doc, version); reason != "" {
		h.metrics.IncParseError()
		writeFault(w, version, soapClientFault("malformed request: "+reason))
		return
	}
	op, ok, err := doc.IdentifyOperation()
	if err != nil {
		h.metrics.IncParseError()
		writeFault(w, version, h.unreadableFault(opName, "malformed request: ", err))
		return
	}
	if !ok && version == soap.Version12 {
		// The header comes first (Part 1, §2.6). A known operation finds that
		// out as it decodes its request; the server may still report another
		// fault before (deadline, limits, its state), as §2.6 permits: "any
		// single fault from the set of possible faults". SOAP 1.1 has an order
		// too (§2), but its answers are left as they were.
		var env soap.Envelope[struct{}]
		var mu *soap.MustUnderstandError
		if errors.As(doc.Decode(&env), &mu) {
			h.metrics.IncRequestError(opName, "parse")
			writeFault(w, version, h.requestDecodeFault(opName, mu))
			return
		}
	}
	if !ok && !doc.HasOperation() {
		// Bucket 1 as well: the document is an envelope, but no request.
		h.metrics.IncParseError()
		writeFault(w, version, soapClientFault("malformed request: the SOAP Body contains no operation"))
		return
	}
	if !ok {
		// Bucket 2: well-formed, but not one of the 8 known operations.
		h.metrics.IncRequestError("unknown", "unsupported_operation")
		writeFault(w, version, fault(xmlda.ErrNotSupported, xmlda.StandardErrorText(xmlda.ErrNotSupported)))
		return
	}

	opName = op.Name.Local
	h.metrics.IncRequest(opName)
	h.checkSOAPAction(r, op)

	// The per-class slot can only be taken once the operation is known,
	// which is after the body has been decoded far enough to name it. That
	// is deliberate: the general slot above is what protects the decode
	// itself, and this one protects the long, client-controlled wait that
	// only SubscriptionPolledRefresh performs.
	releaseOp, ok := h.acquireOperationSlot(opName)
	if !ok {
		h.refuseBusy(w, version, opName, opName+" ", h.cfg.MaxConcurrentPolledRefresh)
		return
	}
	defer releaseOp()

	timeout := h.cfg.RequestTimeout
	if opName == "SubscriptionPolledRefresh" {
		// The operation's own Hold+Wait budget is capped at
		// MaxPolledRefreshWait (see handlePolledRefresh). This context
		// deadline is deliberately that budget *plus* headroom: were the
		// two equal, a client legitimately requesting the full budget
		// would race the context, and losing that race turns a complete,
		// data-bearing response into an E_TIMEDOUT fault that discards it.
		// The Hold+Wait cap is the authority; this is only a backstop
		// against a handler that somehow never returns.
		timeout = h.cfg.MaxPolledRefreshWait + polledRefreshGrace
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()

	// No locale in ctx yet: this call exists only to obtain State for
	// RequiresFault, before the request body has been decoded and the
	// client's requested LocaleID is even known (REQ-SERVER-002).
	// GetStatus re-fetches with the requested locale when one was asked
	// for — see handleGetStatus.
	//
	// The request's own deadline counts from here on, and one that had
	// passed when the request arrived needs no state to be answered.
	opts := optionsBeforeDecoding(opName, doc)
	if deadlinePassed(opts, rcvTime) {
		h.metrics.IncRequestError(opName, "deadline_exceeded")
		writeFault(w, version, timedOutBeforeCall(opName))
		return
	}
	if opName == "SubscriptionPolledRefresh" {
		// Its RequestDeadline "is only applicable for the condition of RcvTime
		// being after the RequestDeadline" (§3.6.1, p.62).
		opts.RequestDeadline = nil
	}
	status, err := h.statusByDeadline(ctx, opName, opts)
	if errors.Is(err, errRequestDeadline) {
		h.log.Debug("RequestDeadline passed while the server state was fetched", "operation", opName)
		h.metrics.IncRequestError(opName, "deadline_exceeded")
		writeFault(w, version, timedOutBeforeCall(opName))
		return
	}
	if err != nil && opName == "Write" {
		h.writeFailedBeforeCall(w, version, err)
		return
	}
	if err != nil {
		h.backendFailed(w, version, opName, err)
		return
	}
	if needsFault, code := h.requiresFault(opName, status.State); needsFault {
		h.metrics.IncRequestError(opName, "server_state")
		writeFault(w, version, fault(code, xmlda.StandardErrorText(code)))
		return
	}

	oc := opContext{rcvTime: rcvTime, status: status}

	switch opName {
	case "GetStatus":
		h.handleGetStatus(ctx, w, doc, oc)
	case "Read":
		h.handleRead(ctx, w, doc, oc)
	case "Write":
		h.handleWrite(ctx, w, doc, oc)
	case "Browse":
		h.handleBrowse(ctx, w, doc, oc)
	case "GetProperties":
		h.handleGetProperties(ctx, w, doc, oc)
	case "Subscribe":
		h.handleSubscribe(ctx, w, doc, oc)
	case "SubscriptionPolledRefresh":
		h.handlePolledRefresh(ctx, w, doc, oc)
	case "SubscriptionCancel":
		h.handleSubscriptionCancel(ctx, w, doc)
	default:
		// Unreachable: op came from the registry of internal/wire, which only
		// contains these 8 names.
		writeFault(w, version, fault(xmlda.ErrNotSupported, xmlda.StandardErrorText(xmlda.ErrNotSupported)))
	}
}

const (
	// minResponseRate is the throughput, in bytes per second, a client must
	// sustain to receive a large response: Config.ResponseWriteTimeout is
	// extended by the response's size over this rate. 32 KiB/s is a quarter
	// of a megabit, below any link a full 32 MiB response makes sense on,
	// and still bounds how long a client that takes it byte by byte can
	// hold a request slot (17 minutes for those 32 MiB). It is not a Config
	// field because ResponseWriteTimeout already is the one to raise for
	// slower links; replies that are small, as they should be there, are
	// governed by it alone.
	minResponseRate = 32 << 10
	// writeChunk is how much of a response is written under one deadline.
	writeChunk = 16 << 10
)

// deadlineWriter puts write deadlines on the connection, starting when the
// first byte of the response is about to be written — not earlier, because
// a SubscriptionPolledRefresh may wait for minutes before that.
//
// Two bounds apply. A client that takes nothing at all is cut off after
// timeout, whatever the size of the response. One that keeps reading gets
// longer, up to timeout plus the time the whole response takes at minRate.
//
// net/http clears the deadline itself once the response is complete, so
// it does not leak into the next request on the connection.
type deadlineWriter struct {
	http.ResponseWriter
	timeout time.Duration
	minRate int64
	// budget is when the response has to be complete; zero until its first
	// byte.
	budget time.Time
	// err is the first error writing the response, for ServeHTTP to report.
	err error
	// expected is how much of what was announced is still to come; the
	// budget has the time for it already.
	expected int
	// mem is the account of the request being answered.
	mem *requestMemory
	// encodeBy ends the encoding of the reply when its deadline passes. It is
	// nil until there are values to encode (newReplyValues).
	encodeBy context.Context
}

// arm sets the deadline for writing the next n bytes.
//
// It uses real time, not Handler.clk: the deadline is the kernel's
// business. On the ignored error, see where ServeHTTP sets the read
// deadline.
func (w *deadlineWriter) arm(n int) {
	now := time.Now()
	if w.budget.IsZero() {
		w.budget = now.Add(w.timeout)
	}
	deadline := now.Add(w.timeout + w.timeFor(n))
	if deadline.After(w.budget) {
		deadline = w.budget
	}
	_ = http.NewResponseController(w.ResponseWriter).SetWriteDeadline(deadline)
}

// timeFor returns how long n bytes take at minRate.
func (w *deadlineWriter) timeFor(n int) time.Duration {
	return time.Duration(float64(n) / float64(w.minRate) * float64(time.Second))
}

func (w *deadlineWriter) WriteHeader(status int) {
	if w.timeout > 0 {
		w.arm(0)
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *deadlineWriter) Write(p []byte) (int, error) {
	if w.timeout <= 0 {
		n, err := w.ResponseWriter.Write(p)
		return n, w.note(err)
	}
	if w.budget.IsZero() {
		w.budget = time.Now().Add(w.timeout)
	}
	announced := min(w.expected, len(p))
	w.expected -= announced
	w.budget = w.budget.Add(w.timeFor(len(p) - announced))
	written := 0
	for {
		chunk := p[written:min(len(p), written+writeChunk)]
		w.arm(len(chunk))
		n, err := w.ResponseWriter.Write(chunk)
		written += n
		if err != nil || written >= len(p) {
			return written, w.note(err)
		}
	}
}

// expect announces a response of n bytes that is written in several pieces,
// so that a client has the time for all of it from the start.
func (w *deadlineWriter) expect(n int) {
	if w.timeout <= 0 {
		return
	}
	if w.budget.IsZero() {
		w.budget = time.Now().Add(w.timeout)
	}
	w.budget = w.budget.Add(w.timeFor(n))
	w.expected += n
}

func (w *deadlineWriter) note(err error) error {
	if w.err == nil {
		w.err = err
	}
	return err
}

// FlushError is what http.ResponseController calls. The deadline is the one
// of the last Write.
func (w *deadlineWriter) FlushError() error {
	err := http.NewResponseController(w.ResponseWriter).Flush()
	if errors.Is(err, http.ErrNotSupported) {
		return err // nothing went wrong with the response
	}
	return w.note(err)
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (w *deadlineWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// acceptableContentType reports whether ct names a media type this
// server will read a SOAP envelope out of. Parameters (charset, action)
// are ignored; a missing type is handled by the caller.
func acceptableContentType(ct string) bool {
	mediaType := ct
	if i := strings.IndexByte(mediaType, ';'); i >= 0 {
		mediaType = mediaType[:i]
	}
	switch strings.ToLower(strings.TrimSpace(mediaType)) {
	case "text/xml", "application/soap+xml", "application/xml":
		return true
	default:
		return false
	}
}

// faultVersion is the one rule for the SOAP version of a fault that answers a
// request whose Envelope is not processed. root is the name of its root
// element, the zero Name if none can be made out. The fault is in the version
// of the request's Envelope if the root element is an Envelope the server would
// process: in the namespace of SOAP 1.1 or 1.2, or in none, which is taken for
// SOAP 1.1. Else it is in that of the media type, which alone is not to be
// trusted: clients are known to get it wrong (gopcxmlda 1.1 sends a SOAP 1.1
// envelope as application/soap+xml).
//
// So the media type decides for some requests that may well hold an Envelope:
// one that finds no free slot, of which nothing is read. One that is too large,
// or for which there is no memory, if the part that was read ends before the
// start tag of the root element does. One that is not well-formed up to the end
// of that tag, for text, a CDATA section, a character reference or broken
// markup before it, a declaration without "?>" or an attribute in it; a
// declaration "<!…>" that may not stand there is passed over, as the scan of the
// document does, but "<!-x>" and "<!>" are not. One in an encoding in which no
// "<" can be seen, such as UTF-32. One whose tag does not end within the first
// 64 KiB, if the scan of the document does not get to it either. And one whose
// root has a prefix that it does not declare: its namespace is undefined, not
// none.
//
// What hides the root element does so for the refusals made up to the end of
// the scan of the document. The scan accepts an empty or blank CDATA section,
// a character reference to white space and the white space of Unicode outside
// the root element. A request with one that is refused later, for a missing
// Body, an unknown operation or a value that cannot be decoded, is answered in
// the version of its Envelope as the parser read it.
func faultVersion(r *http.Request, root xml.Name) soap.Version {
	if version, ok := envelopeVersion(root); ok {
		return version
	}
	mediaType, _, _ := strings.Cut(r.Header.Get("Content-Type"), ";")
	if strings.EqualFold(strings.TrimSpace(mediaType), "application/soap+xml") {
		return soap.Version12
	}
	return soap.Version11
}

// envelopeVersion returns the SOAP version of an Envelope the server would
// process; ok is false for any other root element.
func envelopeVersion(root xml.Name) (version soap.Version, ok bool) {
	if root.Local != "Envelope" || root.Space != "" && root.Space != soap.NS11 && root.Space != soap.NS12 {
		return soap.Version11, false
	}
	return soap.VersionOf(root.Space), true
}

// apparentVersion is faultVersion for a request that has not been parsed. body
// is what was read of it.
func apparentVersion(r *http.Request, body []byte) soap.Version {
	root, _ := wire.RootName(body)
	return faultVersion(r, root)
}

// soapVersion reports the SOAP version a decoded request was written in,
// so the response can be written in the same one.
func soapVersion(doc *wire.Document) soap.Version {
	if doc == nil {
		return soap.Version11
	}
	return soap.VersionOf(doc.EnvelopeNamespace())
}

// polledRefreshGrace is the headroom added to a SubscriptionPolledRefresh
// request's context deadline beyond Config.MaxPolledRefreshWait, so
// assembling and encoding the response cannot be cut short by the very
// deadline the Hold+Wait budget was sized against.
const polledRefreshGrace = 5 * time.Second

// writeResponse encodes resp as a successful SOAP response body. It is a
// package-level generic function, not a method, because Go does not
// allow type parameters on methods.
//
// Encoding happens into a buffer first, not directly against w: once
// http.ResponseWriter.WriteHeader has been called, the status code and
// any bytes already written cannot be taken back, so an encode error
// partway through would otherwise reach the client as a truncated,
// invalid XML body with a misleading 200 status and no error signal at
// all. Buffering first means a genuine encode failure (e.g. a Value with
// no declared type, from a non-conforming backend result) can still fall
// back to a clean fault response instead. The encoder is closed as well
// as encoded to: Encode flushes on its own, but Close is what reports an
// element left unclosed, and that too must surface as a fault rather
// than as a truncated body.
//
// A failure is answered with a fault (refuseResponse). writeResponse reports
// whether resp was written instead of one.
func writeResponse[T any](h *Handler, w http.ResponseWriter, opName string, version soap.Version, resp T) bool {
	out, err := encodeResponse(h, w, version, resp)
	if err != nil {
		refuseResponse(h, w, opName, version, err, "")
		return false
	}
	return sendResponse(w, version, out) == nil
}

// encodeResponse encodes resp as a SOAP envelope.
//
// The buffer is bounded by Config.MaxResponseBytes (<= 0 means no limit),
// which gives errResponseTooLarge, and by what Config.MaxBufferedBytes has
// left for the request w answers, which gives errBudgetExhausted or
// errBudgetTooSmall. If the reply has values, it also has to be complete before
// the time for the request is over (errReplyTimedOut).
// No limit on the request alone can do that job: list-level parameters are
// repeated per item, and properties multiply with elements.
func encodeResponse[T any](h *Handler, w http.ResponseWriter, version soap.Version, resp T) (*limitedBuffer, error) {
	// The three namespaces every response element references are declared
	// once, on the Envelope, and the payload is told so. Each element
	// declaring its own is correct XML and is what keeps a standalone
	// xmlda.Value self-contained — but inside a full response it produced
	// 6004 xmlns declarations for a 1000-item Read, 62 % of the bytes on
	// the wire, on every poll cycle.
	ns := wire.ResponseNamespaces()
	byPrefix := make(map[string]string, len(ns))
	for uri, prefix := range ns {
		byPrefix[prefix] = uri
	}
	env := soap.Envelope[T]{Version: version, Body: soap.Body[T]{Content: &resp}, ExtraNamespaces: byPrefix}
	out := &limitedBuffer{limit: h.cfg.MaxResponseBytes, buf: responseBuffer{mem: memoryOf(w)}}
	if dw := deadlineWriterOf(w); dw != nil {
		out.by = dw.encodeBy
	}
	_, err := io.WriteString(out, xml.Header)
	enc := xml.NewEncoder(out)
	defer wire.DeclareAncestorNamespaces(enc, ns)()
	if err == nil {
		err = enc.Encode(env)
	}
	if err == nil {
		err = enc.Close()
	}
	if err != nil {
		// A second attempt, or a fault that a slow client delays, must not
		// find the memory taken.
		out.buf.discard()
	}
	if out.buf.refused != nil {
		return nil, out.buf.refused
	}
	if out.exceeded {
		return nil, errResponseTooLarge
	}
	return out, err
}

// refuseResponse answers with a fault because the response could not be encoded.
// advice, if not empty, tells the client what to do about a reply that is
// too large.
//
// An encode failure is also logged: without that, a whole operation's
// result collapses into an opaque E_FAIL with nothing anywhere naming the
// response or the reason — and the cause is almost always a backend
// returning a value this library cannot represent, which the operator has
// no other way to find.
func refuseResponse(h *Handler, w http.ResponseWriter, opName string, version soap.Version, err error, advice string) {
	if isBudgetError(err) {
		h.refuseMemory(w, version, opName, err, false)
		return
	}
	if errors.Is(err, errResponseTooLarge) {
		// E_OUTOFMEMORY, the code most limits of this server use
		// and one that is in the "Faults" table of every operation: the
		// request was understood, the server declines the resources its
		// reply would take (§2.6: an operation that fails entirely is
		// answered with a fault and no other results).
		h.metrics.IncRequestError(opName, "response_too_large")
		h.log.Warn("request refused by a configured limit", "operation", opName,
			"limit", "Config.MaxResponseBytes", "value", h.cfg.MaxResponseBytes)
		writeFault(w, version, limitExceededFault(fmt.Sprintf(
			"the response would be larger than the %d bytes this server is configured to send", h.cfg.MaxResponseBytes)+advice))
		return
	}
	if errors.Is(err, errReplyTimedOut) {
		h.metrics.IncRequestError(opName, "deadline_exceeded")
		h.log.Warn("request refused by a configured limit", "operation", opName, "reason", err.Error())
		writeFault(w, version, fault(xmlda.ErrTimedOut, xmlda.StandardErrorText(xmlda.ErrTimedOut)))
		return
	}
	h.log.Error("encoding the response failed; replying with a fault instead",
		"operation", opName, "error", err.Error())
	writeFault(w, version, fault(xmlda.ErrFail, xmlda.StandardErrorText(xmlda.ErrFail)))
}

func sendResponse(w http.ResponseWriter, version soap.Version, out *limitedBuffer) error {
	setBodyHeader(w, version, out.buf.Len())
	w.WriteHeader(http.StatusOK)
	return out.buf.sendTo(w)
}

// envelopeStructureError says what is wrong with what stands in the Envelope,
// or "" if nothing is. A SOAP 1.2 Envelope holds its Header and Body and
// nothing else (Part 1, §5.1). SOAP 1.1 allows further elements behind the Body
// (§4), which are not read. A document that is no Envelope is left to the
// decoding of the request.
func envelopeStructureError(doc *wire.Document, version soap.Version) string {
	if !doc.IsEnvelope() {
		return ""
	}
	c := doc.EnvelopeChildren()
	switch {
	case !c.HasBody:
		return "the Envelope has no Body in its namespace"
	case c.OtherBeforeBody || c.OtherAfterBody && version == soap.Version12:
		return "the Envelope holds an element that is neither its Header nor its Body"
	}
	return ""
}

// setBodyHeader describes a body of n bytes. net/http adds a Content-Length
// itself only to a reply that fits its buffer and is not flushed. Others
// would be chunked, or end with the connection in HTTP/1.0, and neither is
// something to expect old SOAP stacks to handle.
func setBodyHeader(w http.ResponseWriter, version soap.Version, n int) {
	w.Header().Set("Content-Type", version.ContentType())
	w.Header().Set("Content-Length", strconv.Itoa(n))
}

// sendAllButLast is for a reply that hands over something the client cannot
// ask for again: a new subscription's handle, or changes taken out of a
// subscription's buffers. It sends out except for its end. An error
// means that the client has not got the reply, and that the caller must
// undo what the reply is about; finish does nothing then. Otherwise finish
// sends the rest, which the caller must do only when its own work is
// over: from then on, the client may use what it has got.
//
// Only a failed write counts as an error. HTTP has no acknowledgement, so a
// connection that breaks after the kernel has accepted the data goes
// unnoticed. Without the flush, net/http would send a small reply only after
// the handler has returned, when nobody looks at the error any more.
func sendAllButLast(ctx context.Context, w http.ResponseWriter, version soap.Version, out *limitedBuffer) (finish func(), err error) {
	setBodyHeader(w, version, out.buf.Len())
	w.WriteHeader(http.StatusOK)
	if dw := deadlineWriterOf(w); dw != nil {
		dw.expect(out.buf.Len())
	}
	tail := out.buf.cutTail(2)
	// flushed returns the error of a write, or of the flush after it.
	flushed := func(err error) error {
		if err != nil {
			return err
		}
		if err := http.NewResponseController(w).Flush(); !errors.Is(err, http.ErrNotSupported) {
			return err
		}
		return nil // it cannot be told
	}
	err = flushed(out.buf.writeTo(w))
	if err == nil && errors.Is(ctx.Err(), context.Canceled) {
		// The client has closed its side of the connection. It may still
		// be reading: that is no error (the request was complete, and a
		// reply is due). If it is not, its system answers the first data
		// with a reset, and writes fail from then on.
		time.Sleep(resetWait)
		_, err = w.Write(tail[:1])
		err = flushed(err)
		tail = tail[1:]
	}
	if err != nil {
		return func() {}, err
	}
	return func() { _, _ = w.Write(tail) }, nil
}

// resetWait is how long sendAllButLast waits for the reset from a client
// that may be gone: more than the round trip on most networks.
const resetWait = 250 * time.Millisecond

// answeredIn is the SOAP version of a fault written to w, which the caller
// takes to be version: that of faultVersion if the request's Envelope is not
// processed.
func answeredIn(w http.ResponseWriter, version soap.Version) soap.Version {
	if fw, ok := w.(*faultWriter); ok && fw.unprocessed != nil {
		return *fw.unprocessed
	}
	return version
}

// writeFault encodes f as a SOAP Fault response body. The w of ServeHTTP
// replaces the text with the localized one; see faultWriter.
//
// Failures that emit no SOAP envelope (wrong HTTP method or media type, a
// body that does not arrive) are not SOAP faults and keep their own status
// codes; see ServeHTTP.
//
// Encoding goes into a buffer first for the same reason writeResponse
// does it: WriteHeader cannot be taken back, so an encode failure partway
// through must not reach the client as a truncated fault body.
func writeFault(w http.ResponseWriter, version soap.Version, f *soap.Fault) {
	version = answeredIn(w, version)
	if fw, ok := w.(*faultWriter); ok {
		f = fw.localize(f)
	}
	if f != nil && len(f.Text) > maxFaultTextLen {
		short := *f
		short.Text = truncateText(f.Text, maxFaultTextLen)
		f = &short
	}
	if f != nil && isSenderFault(f.Code) {
		blamed := *f
		blamed.Sender = true
		f = &blamed
	}
	env := soap.Envelope[struct{}]{Version: version, Body: soap.Body[struct{}]{Fault: f}}
	var buf bytes.Buffer
	buf.WriteString(xml.Header)
	enc := xml.NewEncoder(&buf)
	err := enc.Encode(env)
	if err == nil {
		err = enc.Close()
	}
	if err != nil {
		// A Fault that cannot be encoded leaves nothing meaningful to
		// send; report the status alone rather than a malformed body.
		http.Error(w, "internal error encoding SOAP fault", http.StatusInternalServerError)
		return
	}
	setBodyHeader(w, version, buf.Len())
	w.WriteHeader(faultStatus)
	_, _ = w.Write(buf.Bytes())
}

// faultStatus is the HTTP status of every SOAP fault. For SOAP 1.1 that is
// what its HTTP binding requires (§6.2).
//
// For env:Sender in SOAP 1.2 it is a deliberate deviation, in the status only:
// Part 2, §7.5.2.2, Table 20 has 400 there. With a 400, .NET's
// System.ServiceModel.Http gives up with "(400) Bad Request" and never shows
// the fault to the application, which so cannot tell an E_NOSUBSCRIPTION from
// a wrong address. With a 500 it reads the whole fault.
const faultStatus = http.StatusInternalServerError

// isSenderFault reports whether a fault with this code is the sender's, which
// SOAP 1.2 says in its Code/Value.
//
// SOAP 1.2 (Part 1, §5.4.6) separates the two by what a repetition is good
// for. Sender: the message "did not contain the appropriate information in
// order to succeed" and "is not to be resent without change". Receiver: the
// reasons are "attributable to the processing of the message rather than to
// the contents of the message itself", and it could succeed if resent later. So
// an OPC code is the sender's if its definition (§3.1.9, p.37) is about what
// the request names or asks for.
//
// A code that does not tell is a Receiver's, because the other answer would
// blame a request that may be in order: E_FAIL is "Unspecified error", and
// E_OUTOFMEMORY and E_TIMEDOUT stand both for a request that is too large or
// too late and for a busy server. Vendor codes do not tell either, nor do
// success codes, which are no faults. Where the server knows that it is the
// request, it says so itself, see sendersFault.
func isSenderFault(code soap.QName) bool {
	switch code.Space {
	case soap.NS11, soap.NS12:
		return code.Local == "Client" || code.Local == "Sender"
	case xmlda.Namespace:
		switch (xmlda.ErrorCode{QName: xmlda.QName{Space: code.Space, Local: code.Local}}) {
		case xmlda.ErrAccessDenied, xmlda.ErrBadType, xmlda.ErrInvalidContinuationPoint,
			xmlda.ErrInvalidFilter, xmlda.ErrInvalidHoldTime, xmlda.ErrInvalidItemID,
			xmlda.ErrInvalidItemName, xmlda.ErrInvalidItemPath, xmlda.ErrInvalidPID,
			xmlda.ErrNoSubscription, xmlda.ErrNotSupported, xmlda.ErrRange, xmlda.ErrReadOnly,
			xmlda.ErrUnknownItemName, xmlda.ErrUnknownItemPath, xmlda.ErrWriteOnly:
			return true
		}
	}
	return false
}

// checkItemCount rejects a request whose item count exceeds
// Config.MaxItemsPerRequest.
//
// The limit is unlimited only when negative. Zero does not mean unlimited
// here: Config.WithDefaults has already replaced an unset (zero) value
// with the built-in default by the time any request is served, so a zero
// reaching this function would be a deliberate one — and treating it as
// "no limit" would hand the most permissive setting to whoever wrote the
// least. The same convention governs MaxItemsPerSubscription,
// MaxConcurrentSubscriptions, MaxBrowseElements and
// MaxTotalSubscribedItems.
func (h *Handler) checkItemCount(n int) bool {
	return h.cfg.MaxItemsPerRequest <= 0 || n <= h.cfg.MaxItemsPerRequest
}

// checkSubscriptionItemCount rejects a Subscribe request whose item
// count exceeds Config.MaxItemsPerSubscription. Negative means unlimited;
// see checkItemCount on why zero does not.
func (h *Handler) checkSubscriptionItemCount(n int) bool {
	return h.cfg.MaxItemsPerSubscription <= 0 || n <= h.cfg.MaxItemsPerSubscription
}
