package server

import (
	"context"
	"fmt"
	"runtime/debug"
	"sync/atomic"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// hasUsableValue reports whether an item carrying result code c may
// still carry a value on the wire. True for the zero code (no abnormal
// condition) and for every success-with-caveat "S_"-prefixed code, false
// only for critical "E_"-prefixed errors — §2.6's own distinction.
//
// Used everywhere an item's outcome is turned into a wire ItemValue, so
// Read, Write, Subscribe and SubscriptionPolledRefresh agree on it.
func hasUsableValue(c xmlda.ErrorCode) bool {
	return c.IsZero() || c.IsSuccess()
}

// checkEncodable is xmlda.Value.CheckEncodable. It is a variable only so
// that a test can see what happens to a value the check misses.
var checkEncodable = xmlda.Value.CheckEncodable

// valueIsSent reports whether a client gets sample's value: whether there is
// one, and its quality allows it (xmlda.ResolveValuePresence). It has to be
// asked before anything else is done with the value, because one that is not
// sent must not be the reason for a result code either.
func valueIsSent(sample backend.ItemSample) bool {
	return sample.Value.IsValid() && xmlda.ResolveValuePresence(sample.Quality, !sample.Value.IsNil())
}

// buildItemValue is the function of the same name for an outcome that came
// from the backend: a value or quality no response can carry becomes the item's own
// E_FAIL, logged for the operator, instead of failing the encoding of the
// response with every other item in it.
//
// The caller must take the item's result code from the returned ItemValue,
// not from resultID, when it assembles the response's Errors list.
func (h *Handler) buildItemValue(ref backend.ItemRef, clientItemHandle string, sample backend.ItemSample, haveSample bool, resultID xmlda.ErrorCode, diagnosticInfo string, opts xmlda.RequestOptions) xmlda.ItemValue {
	h.noteCode(resultID)
	// A Value that was never constructed is not an error here:
	// buildItemValue reports such an item without a value.
	if haveSample {
		if what, err := unencodable(sample); err != nil {
			h.logItemProblem(h.log.Error, "item "+what, subjectOf(ref), "the backend's "+what+" for an item cannot be encoded; reporting E_FAIL for the item",
				"itemPath", ref.ItemPath, "itemName", ref.ItemName, "error", err.Error())
			sample, haveSample, resultID = backend.ItemSample{}, false, xmlda.ErrFail
			reason := "the server's " + what + " cannot be represented: " + xmlda.ClientErrorText(err)
			if diagnosticInfo != "" {
				reason = diagnosticInfo + "; " + reason
			}
			diagnosticInfo = reason
		}
	}
	return h.sendableItemValue(ref, clientItemHandle, sample, haveSample, resultID, diagnosticInfo, opts)
}

// unencodable reports which part of sample no response can carry, and why;
// err is nil if there is none.
func unencodable(sample backend.ItemSample) (what string, err error) {
	if err := sample.Quality.CheckEncodable(); err != nil {
		return "quality", err
	}
	if valueIsSent(sample) {
		return "value", checkEncodable(sample.Value)
	}
	return "", nil
}

// sendableItemValue is buildItemValue for a sample without anything
// unencodable. It tells the operator what a client does not get as the
// backend supplied it.
func (h *Handler) sendableItemValue(ref backend.ItemRef, clientItemHandle string, sample backend.ItemSample, haveSample bool, resultID xmlda.ErrorCode, diagnosticInfo string, opts xmlda.RequestOptions) xmlda.ItemValue {
	if haveSample && sample.Value.IsValid() && !sample.Value.IsNil() && !valueIsSent(sample) {
		h.droppedValueWarnOnce.Do(func() {
			h.log.Warn("an item has a value, but a bad quality with which no value is sent; if it is the last known one, "+
				"its quality has to be badLastKnownValue (see backend.ItemSample; reported once)",
				"itemPath", ref.ItemPath, "itemName", ref.ItemName, "quality", string(sample.Quality.QualityField()))
		})
	}
	if opts.ReturnDiagnosticInfoOrDefault() {
		h.logAlteredText("DiagnosticInfo", ref.ItemName, diagnosticInfo)
	}
	h.logAlteredCode("item ResultID", ref.ItemName, resultID)
	iv := buildItemValue(ref, clientItemHandle, sample, haveSample, resultID, diagnosticInfo, opts)
	if iv.Value != nil && iv.Timestamp == nil && opts.ReturnItemTimeOrDefault() {
		h.timestampWarnOnce.Do(func() {
			h.log.Error("the backend's sample for an item has no usable timestamp; clients that ask for one get none "+
				"(set backend.ItemSample.Timestamp; reported once)",
				"itemPath", ref.ItemPath, "itemName", ref.ItemName)
		})
	}
	return iv
}

// writeOnlyAsNil has the reply for a write-only item carry an empty Value of
// type xsi:nil, beside E_WRITEONLY, as §3.3.2 (p.49) and §3.4.1 (p.52) ask
// for. It is off, and there is no Value element: two of the three foreign
// clients this library is tested with cannot read the whole reply because of
// it, if it has no xsi:type. It is a variable only so that tests can hold both
// forms.
var writeOnlyAsNil = false

// nilValue is <Value xsi:nil="true"/>, an absent value of no stated type.
var nilValue = xmlda.NewNil(xmlda.QName{Space: xmlda.XSDNamespace, Local: "anyType"})

// buildItemValue constructs the wire ItemValue for one item's outcome,
// applying the quality-driven Value/Timestamp presence rule
// (xmlda.ResolveValuePresence) and the RequestOptions gating for
// ItemName/ItemPath/Timestamp/DiagnosticInfo — the single place this
// logic lives so every operation's response construction applies it
// identically (docs/architecture/data-flow.md). haveSample is false when
// the backend produced no sample at all for this item (e.g. the item is
// write-only, or the whole item was invalid).
func buildItemValue(ref backend.ItemRef, clientItemHandle string, sample backend.ItemSample, haveSample bool, resultID xmlda.ErrorCode, diagnosticInfo string, opts xmlda.RequestOptions) xmlda.ItemValue {
	iv := xmlda.ItemValue{
		ClientItemHandle: clientItemHandle,
		ResultID:         resultID,
	}
	if opts.ReturnItemNameOrDefault() {
		iv.ItemName = ref.ItemName
	}
	if opts.ReturnItemPathOrDefault() {
		path := ref.ItemPath
		iv.ItemPath = &path
	}
	if opts.ReturnDiagnosticInfoOrDefault() {
		// Always set, even when the backend supplied nothing: §3.1.6 makes
		// this a requirement — "specific diagnostic information OR A BLANK
		// STRING if diagnostic information is not available" — so a client
		// that asked can tell "nothing to report" from "the server ignored
		// my option".
		text := diagnosticInfo
		iv.DiagnosticInfo = &text
	}
	if !haveSample {
		// An explicit Bad quality, not a nil one and not the zero
		// OPCQuality. <Quality> is minOccurs="0" in the schema and an
		// attribute-less <Quality/> reads as QualityField="good" under the
		// schema's own defaults, so emitting either of those for an item
		// that has no sample would report e.g. an unknown item name as
		// good-quality-with-no-value — a direct contradiction of the
		// ResultID on the same element. Omitting the element entirely (the
		// previous behavior) has the same failure mode one step removed: a
		// client mapping this onto OPC DA's wQuality applies the schema
		// default to the missing element and lands on "good" again. The
		// specification's own normative example resolves it by stating the
		// quality outright — §2.6 p.22 shows
		// <Items ResultID="E_UNKNOWNITEMNAME"><Quality QualityField="bad"/></Items>.
		bad := xmlda.NewQuality(xmlda.QualityBad, xmlda.LimitNone, 0)
		iv.Quality = &bad
		if writeOnlyAsNil && resultID == xmlda.ErrWriteOnly {
			// "If an item is write-only the server will return E_WRITEONLY
			// ... The response will provide an empty value element and its
			// type will be xsi:nil" (§3.3.2, p.49; the same for Write,
			// p.52). A backend that declares the item's type in a nil
			// Value has it passed on; a value it has no business
			// returning is not.
			v := nilValue
			if declared := sample.Value; declared.IsValid() && declared.IsNil() && checkEncodable(declared) == nil {
				v = declared
			}
			iv.Value = &v
		}
		return iv
	}
	q := sample.Quality
	iv.Quality = &q
	// IsValid, not just IsNil: a Value that was never constructed (a
	// backend leaving ItemSample.Value at its Go zero rather than using
	// xmlda.NewNil) carries no declared type at all, and handing one to the
	// encoder fails the WHOLE response — which writeResponse can only
	// report as a blanket E_FAIL fault, discarding every other item's data
	// over one malformed one. server/browse.go's toItemProperty already
	// gates property values this way; item values were the gap.
	//
	// A value next to any bad quality but badLastKnownValue is not sent, and
	// neither is its timestamp ("If ReturnItemTime, and 'Last Known Value' is
	// available, the time corresponding to the returned value", p.33).
	if valueIsSent(sample) {
		v := sample.Value
		iv.Value = &v
		// The attribute is optional. A Timestamp that was never set would
		// say that the value dates from the year 1, and any other time put
		// in its place would be made up: §3.1.5 (p.31) has it be "the most
		// accurate time the server is able to associate with a value".
		if ts := sample.Timestamp; opts.ReturnItemTimeOrDefault() && ts.UTC().Year() > 1 {
			iv.Timestamp = &ts
		}
	}
	return iv
}

// buildItemDecodeFailure builds the wire ItemValue for a request item this
// server could not interpret: no value, no quality, the per-item ResultID
// the condition maps to, and — when the client asked for diagnostics —
// which of the item's own fields was unreadable.
//
// It exists so Read, Write and Subscribe all report a malformed item the
// same way, and so that one malformed item costs the client that item
// rather than the whole request (xmlda.ItemDecodeError).
func buildItemDecodeFailure(ref backend.ItemRef, clientItemHandle string, decodeErr error, opts xmlda.RequestOptions) (xmlda.ItemValue, xmlda.ErrorCode) {
	code := xmlda.ItemResultIDFor(decodeErr)
	iv := buildItemValue(ref, clientItemHandle, backend.ItemSample{}, false, code,
		xmlda.ItemDiagnosticFor(decodeErr), opts)
	return iv, code
}

// errorTextFunc returns the textOf function buildErrors should use, or
// nil when RequestOptions.ReturnErrorText is false and no Errors list
// should be produced at all.
//
// When text is wanted it goes through Handler.errorText, so an
// application-supplied Config.ErrorText sees both the code and the locale
// the server actually resolved for this request — the same locale it
// reports in ReplyBase.RevisedLocaleID. Answering "de-DE" there and then
// sending English text is the contradiction §2.6 asks servers to avoid.
func (h *Handler) errorTextFunc(opts xmlda.RequestOptions, oc opContext) func(xmlda.ErrorCode) string {
	if !opts.ReturnErrorTextOrDefault() {
		// nil, not a function returning "": §3.1.9 states "For each
		// OPCError there will be a Text element", so an OPCError without
		// one is not a lesser OPCError — it is one the server should not
		// have sent. A client that switched the text off keeps every code
		// it needs in the per-item ResultIDs, which is the actual
		// per-item result mechanism; the Errors list exists to carry the
		// text. buildErrors turns a nil textOf into an empty list.
		return nil
	}
	locale := textLocale(opts, oc.status.SupportedLocaleIDs)
	return func(c xmlda.ErrorCode) string { return h.errorText(c, locale) }
}

// boolPtr returns a pointer to b, for the request-option fields whose
// pointer-ness distinguishes "the client said so" from "apply the
// default" — and where the applicable default differs by element.
func boolPtr(b bool) *bool { return &b }

// buildErrors assembles the response's deduplicated Errors list, or an
// empty one when the client switched the error text off — see
// errorTextFunc for why "no text" means "no entry" rather than "an entry
// without text".
func buildErrors(codes []xmlda.ErrorCode, textOf func(xmlda.ErrorCode) string) xmlda.Errors {
	if textOf == nil {
		return nil
	}
	return xmlda.DedupeErrors(codes, textOf)
}

// msToDuration converts a millisecond count from the wire to a Duration,
// mapping any non-positive value to zero.
//
// The fields it is used for (WaitTime, SubscriptionPingRate) are xsd:int
// on the wire, so a client may legitimately send a negative number — the
// schema permits it and this library now decodes it rather than faulting.
// None of them has a meaning below zero, and every one already treats 0
// as "unset / use the server's own policy", so folding negatives into
// zero is the reading that keeps a nonsensical value from becoming a
// negative timeout.
func msToDuration(ms int32) time.Duration {
	if ms <= 0 {
		return 0
	}
	return time.Duration(ms) * time.Millisecond
}

// observeBackend times one backend call and reports it via
// telemetry.Metrics.ObserveBackendLatency, then returns whatever the call
// returned.
//
// The metric hook existed from the start and was never called, so every
// Metrics implementation had to stub a method that produced nothing. It
// is the one measurement that separates "this server is slow" from "the
// data source behind it is slow", which is usually the first question
// asked when a client complains, so wiring it is worth more than deleting
// it.
func observeBackend[T any](ctx context.Context, h *Handler, operation string, timeout time.Duration, call func() (T, error)) (T, error) {
	start := h.clk.Now()
	v, err := callBounded(ctx, timeout, call, func(p backendPanic) { h.logPanic(operation, p) })
	h.metrics.ObserveBackendLatency(operation, h.clk.Now().Sub(start))
	return v, err
}

// backendPanic carries a panic recovered on a backend call's own
// goroutine back to the handler goroutine, together with the stack it was
// raised on — the caller re-panics with it so ServeHTTP's recover handles
// it as it always did, and the log names the backend's frames rather than
// the re-raise point.
type backendPanic struct {
	value any
	stack []byte
}

// callBounded runs call and stops waiting for it once ctx is done or
// timeout elapses, whichever comes first. A timeout of zero or less waits
// indefinitely (the previous, purely cooperative behavior).
//
// This exists because a context deadline is a request to stop, not a
// mechanism that stops anything. A backend that reaches a device through
// a blocking library call and never consults ctx held its handler
// goroutine — and with it one of Config.MaxConcurrentRequests slots —
// for as long as the device stayed unresponsive; the client got no answer
// at all, and after enough such calls every other client was refused
// permanently. Running the call on its own goroutine and giving up on it
// does not cancel it (Go cannot), but it does hand the request back, so
// the server stays answerable while the device is not.
//
// The abandoned goroutine writes into a buffered channel and then exits,
// so nothing is retained beyond the call itself. If it panics by then, there
// is no caller left to raise the panic at; latePanic is called instead, on
// that goroutine.
func callBounded[T any](ctx context.Context, timeout time.Duration, call func() (T, error), latePanic func(backendPanic)) (T, error) {
	if timeout <= 0 {
		return call()
	}
	type result struct {
		v        T
		err      error
		panicked *backendPanic
	}
	done := make(chan result, 1)
	var settled atomic.Bool // by whoever is first, the call or its caller
	go func() {
		// The call no longer runs on the handler's own goroutine, so
		// net/http's recover — and ServeHTTP's — cannot see a panicking
		// backend any more. Catch it here and re-raise it on the caller's
		// goroutine, so the behavior a panicking backend produces is
		// exactly what it was: a recovered panic, logged with its stack,
		// counted, and answered with a fault.
		var r result
		defer func() {
			if rec := recover(); rec != nil {
				r = result{panicked: &backendPanic{value: rec, stack: debug.Stack()}}
			}
			done <- r
			if !settled.CompareAndSwap(false, true) && r.panicked != nil {
				latePanic(*r.panicked)
			}
		}()
		r.v, r.err = call()
	}()

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	var gaveUp error
	select {
	case r := <-done:
		if r.panicked != nil {
			panic(*r.panicked)
		}
		return r.v, r.err
	case <-ctx.Done():
		gaveUp = ctx.Err()
	case <-timer.C:
		gaveUp = fmt.Errorf("%w: the backend did not return within %s", context.DeadlineExceeded, timeout)
	}
	if !settled.CompareAndSwap(false, true) {
		// The call returned at the last moment. A panic would go unnoticed
		// if its result were left.
		if r := <-done; r.panicked != nil {
			panic(*r.panicked)
		}
	}
	var zero T
	return zero, gaveUp
}
