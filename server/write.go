package server

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/internal/backendslots"
	"github.com/dernate/gopcxmlda-server/internal/soap"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// What the client is told of items the backend has not reported on, in time
// or in a way that can be used. It is part of the text of E_TIMEDOUT or
// E_FAIL, which a client gets unless it declines error texts, while DiagnosticInfo has to be asked for: one that takes the
// code alone for "not written" would write a second time.
const (
	writeOutcomeUnknown = "The items may or may not have been written; read them to find out."
	writeNotStarted     = "The items were not written."
	// writeNotReached is for a Write that was not called for want of a slot of
	// Config.MaxConcurrentBackendCalls.
	writeNotReached = "The items were not written: the server could not reach the device in time."
)

func (h *Handler) handleWrite(ctx context.Context, w http.ResponseWriter, doc *wire.Document, oc opContext) {
	var env soap.Envelope[wire.WriteRequest]
	if err := doc.Decode(&env); err != nil {
		h.metrics.IncRequestError("Write", "parse")
		writeFault(w, soapVersion(doc), h.requestDecodeFault("Write", err))
		return
	}
	req := env.Body.Content
	ctx = oc.withLocale(ctx, req.Options)

	if deadlinePassed(req.Options, oc.rcvTime) {
		h.metrics.IncRequestError("Write", "deadline_exceeded")
		writeFault(w, soapVersion(doc), timedOutBeforeCall("Write"))
		return
	}
	// The schema permits an empty list only for the sake of code
	// generators: "at least one Item is required in the ItemList,
	// else an E_FAIL will be returned" (§3.4.1, p.51).
	if len(req.ItemList.Items) == 0 {
		h.metrics.IncRequestError("Write", "empty_item_list")
		writeFault(w, soapVersion(doc), sendersFault(fault(xmlda.ErrFail, "at least one item is required")))
		return
	}
	if !h.checkItemCount(len(req.ItemList.Items)) {
		h.metrics.IncRequestError("Write", "limit_exceeded")
		writeFault(w, soapVersion(doc), sendersFault(limitExceededFault("too many items in one Write request")))
		return
	}
	if h.rejectOverlongOptions(w, doc, "Write", req.Options,
		itemParamStrings(req.ItemList.Params)...) {
		return
	}
	refused := 0
	for i := range req.ItemList.Items {
		it := &req.ItemList.Items[i]
		if it.DecodeErr == nil {
			if it.DecodeErr = h.itemIdentifierError(it.ItemName, it.ItemPath, it.ClientItemHandle, nil); it.DecodeErr != nil {
				refused++
			}
		}
		if it.DecodeErr == nil {
			if it.DecodeErr = h.valueIdentifierError(it.Value); it.DecodeErr != nil {
				refused++
			}
		}
	}
	h.logRefusedItems("Write", refused)

	readOnly := h.cfg.ReadOnly || h.backend.Writer == nil

	refs := make([]backend.ItemRef, len(req.ItemList.Items))
	for i, it := range req.ItemList.Items {
		// ItemPath obeys the hierarchical-parameter precedence (§3.1.1,
		// REQ-READ-001) for Write exactly as it does for Read and
		// Subscribe: a path given once on <ItemList> applies to every item
		// in it, and a per-item ItemPath overrides it. Reading only
		// it.ItemPath silently dropped the list-level value that
		// WriteItemList.Params had already decoded, sending the write to
		// the wrong (usually unknown) item. Write carries no
		// request-level Params element, so the list is the outermost
		// level here.
		p := wire.MergeItemParams(req.ItemList.Params, wire.ItemParams{ItemPath: it.ItemPath})
		ref := backend.ItemRef{ItemName: it.ItemName}
		if p.ItemPath != nil {
			ref.ItemPath = *p.ItemPath
		}
		refs[i] = ref
	}

	reply := writeReply{h: h, oc: oc, req: req, refs: refs}
	var fits error
	if !readOnly {
		fits = reply.keepRoomForResults(w, soapVersion(doc))
	}
	if isBudgetError(fits) {
		h.refuseMemory(w, soapVersion(doc), "Write", fits, false)
		return
	}
	if fits != nil {
		h.metrics.IncRequestError("Write", "response_too_large")
		h.log.Warn("request refused by a configured limit", "operation", "Write",
			"limit", "Config.MaxResponseBytes", "value", h.cfg.MaxResponseBytes)
		writeFault(w, soapVersion(doc), limitExceededFault(fmt.Sprintf(
			"nothing was written: the results alone would be larger than the %d bytes this server is configured to send", h.cfg.MaxResponseBytes)))
		return
	}

	requestCtx := ctx // which the RequestDeadline does not end
	ctx, cancel := h.withRequestDeadline(ctx, req.Options)
	defer cancel()
	results := make([]backend.Result[backend.WriteOutcome], len(req.ItemList.Items))
	if readOnly {
		for i := range results {
			// A malformed item is reported as malformed even on a
			// read-only server: E_ACCESS_DENIED would tell the client its
			// item was fine and only the permission was missing, sending
			// it to fix the wrong thing.
			if err := req.ItemList.Items[i].DecodeErr; err != nil {
				results[i] = backend.Result[backend.WriteOutcome]{
					ResultID:       wire.ItemResultIDFor(err),
					DiagnosticInfo: wire.ItemDiagnosticFor(err),
				}
				continue
			}
			results[i] = backend.Result[backend.WriteOutcome]{ResultID: xmlda.ErrAccessDenied}
		}
	} else {
		// An item with no <Value> element (it.Value == nil, REQ-WRITE-003
		// requires one) can never be sent to the backend — it is excluded
		// from writeItems and gets its result here, rather than
		// dereferencing a nil pointer. origIdx maps each writeItems slot
		// back to its position in req.ItemList.Items/results.
		writeItems := make([]backend.WriteRequestItem, 0, len(req.ItemList.Items))
		origIdx := make([]int, 0, len(req.ItemList.Items))
		for i, it := range req.ItemList.Items {
			// An item this server could not interpret at all (a malformed
			// Timestamp, a <Value> whose content contradicts its declared
			// xsi:type) never reaches the backend: it resolves to its own
			// per-item ResultID, so one bad item costs the client that
			// item rather than the whole Write.
			if it.DecodeErr != nil {
				results[i] = backend.Result[backend.WriteOutcome]{
					ResultID:       wire.ItemResultIDFor(it.DecodeErr),
					DiagnosticInfo: wire.ItemDiagnosticFor(it.DecodeErr),
				}
				continue
			}
			// backend.WriteRequestItem always has a value, so writing the
			// quality or the timestamp alone is a combination this server
			// does not support: E_NOTSUPPORTED (§3.4.1, p.52). An item with
			// nothing at all to write is malformed. A Value that is
			// xsi:nil is supplied, and goes to the backend like any other;
			// E_BADTYPE is its answer if the item cannot be null.
			if it.Value == nil {
				results[i].ResultID = xmlda.ErrBadType
				if it.Quality != nil || it.Timestamp != nil {
					results[i] = backend.Result[backend.WriteOutcome]{ResultID: xmlda.ErrNotSupported,
						DiagnosticInfo: "nothing was written: writing a quality or a timestamp without a value is not supported"}
				}
				continue
			}
			wi := backend.WriteRequestItem{Ref: refs[i], Value: *it.Value, Timestamp: it.Timestamp}
			// A nil Quality means "no <Quality> element in the request";
			// a non-nil one means the element was present, even when it
			// carried no attributes and so specified the wire defaults
			// explicitly. That distinction is why ItemValue.Quality is a
			// pointer: an OPCQuality without attributes is the zero
			// one, so with a comparison against that an explicit
			// <Quality/> was silently dropped instead of being
			// written. Quality and Timestamp are tracked
			// independently so a client writing only one of the two
			// doesn't spuriously synthesize the other.
			if it.Quality != nil {
				q := *it.Quality
				wi.Quality = &q
			}
			writeItems = append(writeItems, wi)
			origIdx = append(origIdx, i)
		}
		// What RequestDeadline means for the items: those the backend
		// answered for in time have its results, also if only the reading
		// back was too late. All others are E_TIMEDOUT, "The operation took
		// too long to complete" (§3.1.9), which is the code p.34 prescribes
		// and leaves open what became of the write. Two cases differ in
		// that, and the texts tell them apart. If the deadline passed
		// before the backend was called, nothing was written, and nor was
		// anything if the call got no slot in time, whatever ended the
		// wait. If it passed during the call, the device may have been written to, now or even
		// after this reply, because a call cannot be taken back; the client
		// has to read the item to find out. The same is unknown if one of
		// the server's own timeouts ended the call, or the backend gave up
		// or panicked. Then "the whole request will fail" (p.34), and the fault says it.
		switch {
		case len(writeItems) == 0:
		case requestDeadlineExpired(ctx):
			reply.hintCode, reply.hint = xmlda.ErrTimedOut, writeNotStarted
			for _, i := range origIdx {
				results[i] = backend.Result[backend.WriteOutcome]{ResultID: xmlda.ErrTimedOut,
					DiagnosticInfo: "the RequestDeadline passed before the item could be written; it was not written"}
			}
		default:
			backendResults, err := h.writeRecovered(ctx, writeItems)
			notMade := errors.Is(err, backendslots.ErrNotEntered)
			timedOut := err != nil && (requestDeadlineExpired(ctx) || backend.ErrorCodeFor(err) == xmlda.ErrTimedOut)
			switch {
			case notMade && timedOut:
				h.log.Warn("time ran out before writing; the items were not written",
					"operation", "Write", "items", len(writeItems), "error", err.Error())
			case timedOut:
				h.log.Warn("time ran out while writing; whether the items were written is unknown",
					"operation", "Write", "items", len(writeItems), "error", err.Error())
			}
			if notMade && requestDeadlineExpired(ctx) {
				reply.hintCode, reply.hint = xmlda.ErrTimedOut, writeNotReached
				backendResults = slices.Repeat([]backend.Result[backend.WriteOutcome]{{ResultID: xmlda.ErrTimedOut,
					DiagnosticInfo: "the RequestDeadline passed before the server could reach the device; the item was not written"}}, len(writeItems))
			} else if err != nil && requestDeadlineExpired(ctx) {
				reply.hintCode, reply.hint = xmlda.ErrTimedOut, writeOutcomeUnknown
				backendResults = slices.Repeat([]backend.Result[backend.WriteOutcome]{{ResultID: xmlda.ErrTimedOut,
					DiagnosticInfo: "the RequestDeadline passed while the item was being written; it may or may not have been written"}}, len(writeItems))
			} else if err != nil {
				h.noteBackendFailure("Write", err)
				f := h.backendErrorFault("Write", err)
				switch {
				case notMade:
					f.Text = writeNotReached
				case timedOut:
					f.Text = "The write did not complete within the allowed time. " + writeOutcomeUnknown
				case errors.Is(err, errBackendPanicked):
					f.Text = "The write was interrupted by an internal error. " + writeOutcomeUnknown
				}
				writeFault(w, soapVersion(doc), f)
				return
			}
			if len(backendResults) != len(writeItems) {
				reply.hintCode, reply.hint = xmlda.ErrFail, writeOutcomeUnknown
				backendResults = checkedResults(h, "Write", backendResults, len(writeItems))
				for j := range backendResults {
					backendResults[j].DiagnosticInfo = "the result of the write is not known; the item may or may not have been written"
				}
			}
			for j, i := range origIdx {
				results[i] = h.withSendableCode(writeItems[j].Ref, backendResults[j])
			}
		}
	}

	reply.results = results
	if req.ReturnValuesOnReply {
		reply.values, reply.valuesErr = h.valuesAfterWrite(ctx, h.newReplyValues(requestCtx, w), refs, req.ItemList.Items, results)
	}
	reply.send(w, soapVersion(doc))
}

// withSendableCode returns the result of a write with a code that a reply can
// carry.
func (h *Handler) withSendableCode(ref backend.ItemRef, res backend.Result[backend.WriteOutcome]) backend.Result[backend.WriteOutcome] {
	code, replaced := h.sendableCode("item ResultID", ref.ItemName, res.ResultID)
	if !replaced {
		return res
	}
	res.DiagnosticInfo = joinDiagnostics(impossibleCode, res.DiagnosticInfo)
	if code.IsZero() {
		res.DiagnosticInfo = joinDiagnostics("the item was written", res.DiagnosticInfo)
	}
	res.ResultID = code
	return res
}

// writeRecovered calls Writer.Write and turns a panic into an error.
// ServeHTTP would answer it with a fault that says nothing about the items.
func (h *Handler) writeRecovered(ctx context.Context, items []backend.WriteRequestItem) (results []backend.Result[backend.WriteOutcome], err error) {
	defer func() {
		if rec := recover(); rec != nil {
			h.logPanic("Write", rec)
			err = errBackendPanicked
		}
	}()
	return observeBackend(ctx, h, "Write", h.cfg.BackendTimeout, func(ctx context.Context) ([]backend.Result[backend.WriteOutcome], error) {
		return h.backend.Writer.Write(ctx, items)
	})
}

// writeReply assembles the response to a Write, several times if need be.
type writeReply struct {
	h    *Handler
	oc   opContext
	req  *wire.WriteRequest
	refs []backend.ItemRef
	// results and values belong to the request's items by position; values
	// is nil if none were asked for.
	results []backend.Result[backend.WriteOutcome]
	values  []writtenValue
	// valuesErr is why there can be no reply with the values.
	valuesErr error
	// hint is what to add to the text of hintCode, if anything.
	hintCode xmlda.ErrorCode
	hint     string
	// withoutErrors is set where the Errors are not needed, which
	// Config.ErrorText would be asked for.
	withoutErrors bool
}

// response builds the response from what r holds.
func (r writeReply) response() wire.WriteResponse {
	items := make([]wire.ItemValue, len(r.results))
	codes := make([]xmlda.ErrorCode, len(r.results))
	for i, res := range r.results {
		var v writtenValue
		if r.values != nil {
			v = r.values[i]
		}
		resultID := res.ResultID
		if resultID.IsZero() && res.Value.Clamped {
			resultID = xmlda.SuccessClamp
		}
		r.h.noteCode(resultID)
		diagnostic := joinDiagnostics(res.DiagnosticInfo, v.problem)
		if v.code == xmlda.ErrWriteOnly && !resultID.IsZero() {
			// An item has one ResultID, and this one is prescribed.
			diagnostic = joinDiagnostics("the write itself resulted in "+resultID.Local, diagnostic)
		}
		if resultID.IsZero() || v.code == xmlda.ErrWriteOnly {
			resultID = v.code
		}
		iv := r.h.sendableItemValue(r.refs[i], r.req.ItemList.Items[i].ClientItemHandle, v.sample, v.have, resultID,
			diagnostic, r.req.Options)
		if r.values == nil {
			// "The Value element is only present if ReturnValuesOnReply
			// was True" (§3.4.2, p.54), not even a nil one.
			iv.Value = nil
		}
		if r.values == nil && hasUsableValue(resultID) {
			// A Write the client did not ask values back from carries no
			// value, so it has no quality to state either. The explicit
			// Bad quality buildItemValue supplies for a sample-less item
			// is about data that is missing (Read's case, and that of a
			// value that could not be read back); here the data was never
			// requested, and this is the ordinary Write. Reporting bad
			// quality on a write that succeeded contradicts the empty
			// ResultID on the same element, and it is not harmless: an
			// independent client (NothinRandom/pyopcxmlda) reads the first
			// typed child of <Items> as the item's data type and reported
			// every successful write as type opc:OPCQuality.
			iv.Quality = nil
		}
		items[i], codes[i] = iv, resultID
	}
	textOf := r.h.errorTextFunc(r.req.Options, r.oc)
	if r.withoutErrors {
		textOf = nil
	}
	if textOf != nil && r.hint != "" {
		plain := textOf
		textOf = func(c xmlda.ErrorCode) string {
			if c == r.hintCode {
				return plain(c) + " " + r.hint
			}
			return plain(c)
		}
	}
	resp := wire.WriteResponse{
		Result:    r.h.replyBase(r.oc, r.req.Options.ClientRequestHandle, r.req.Options),
		RItemList: wire.ItemValueList{Items: items},
		Errors:    buildErrors(codes, textOf),
	}
	return resp
}

// send writes the response. If it cannot be encoded, above all because it
// exceeds Config.MaxResponseBytes or what Config.MaxBufferedBytes has left,
// the reply is reduced to what the client has to know, the result of each
// write. The fault other operations answer with means that the operation
// "fails entirely" (§2.6, p.21); here the items have been written, and the
// client would write them again.
func (r writeReply) send(w http.ResponseWriter, version soap.Version) {
	h := r.h
	var resp wire.WriteResponse
	var out *limitedBuffer
	err := r.valuesErr
	if err == nil {
		resp = r.response()
		out, err = encodeResponse(h, w, version, resp)
	}
	if err != nil {
		if dw := deadlineWriterOf(w); dw != nil {
			dw.encodeBy = nil // what follows has to be sent in any case, and is short
		}
		tooLarge := errors.Is(err, errResponseTooLarge) || isBudgetError(err)
		switch {
		case isBudgetError(err):
			h.log.Warn("Write response reduced by a configured limit; the items were written",
				"operation", "Write", "limit", "Config.MaxBufferedBytes", "value", h.cfg.MaxBufferedBytes, "reason", err.Error())
		case tooLarge:
			h.log.Warn("Write response reduced by a configured limit; the items were written",
				"operation", "Write", "limit", "Config.MaxResponseBytes", "value", h.cfg.MaxResponseBytes)
		case errors.Is(err, errReplyTimedOut):
			h.log.Warn("Write response without the values, because the time for the request is over; the items were written",
				"operation", "Write", "limit", "Config.RequestTimeout")
		default:
			h.log.Error("encoding the Write response failed; replying with the results only", "error", err.Error())
		}
		if r.values != nil {
			for i := range r.values {
				if v := &r.values[i]; v.have {
					*v = writtenValue{problem: "the item was written, but its value is not returned: the response would be too large"}
					switch {
					case errors.Is(err, errReplyTimedOut):
						v.problem = "the item was written, but its value is not returned: the time for the request was over"
					case !tooLarge:
						v.problem = "the item was written, but its value is not returned: the response could not be encoded"
					}
				}
			}
			resp = r.response()
			out, err = encodeResponse(h, w, version, resp)
		}
	}
	for _, reduce := range []func(*wire.WriteResponse){dropTexts, dropQualities, h.dropLongCodes} {
		if err == nil {
			break
		}
		reduce(&resp)
		out, err = encodeResponse(h, w, version, resp)
	}
	if err != nil {
		h.metrics.IncRequestError("Write", "response_not_encoded")
		h.log.Error("the results of a Write could not be sent", "error", err.Error())
		writeFault(w, version, fault(xmlda.ErrFail,
			"the write was carried out, but its results could not be returned; read the items to find out what was written"))
		return
	}
	_ = sendResponse(w, version, out) // reported by ServeHTTP
}

// The steps in which writeReply.send makes a response smaller. After the last
// one, what is left of an item is what keepRoomForResults reckoned with.

// dropTexts removes the texts, which have no bound. A DiagnosticInfo that was
// asked for stays, as the "blank string" of §3.1.6 (p.34).
func dropTexts(resp *wire.WriteResponse) {
	resp.Errors = nil
	for i := range resp.RItemList.Items {
		if d := &resp.RItemList.Items[i].DiagnosticInfo; *d != nil {
			*d = new(string)
		}
	}
}

// dropQualities leaves each item with its ResultID, like the reply to a Write
// that asks for no values. The "bad" of a failed item repeats what its code
// says, and takes three times the space.
func dropQualities(resp *wire.WriteResponse) {
	for i := range resp.RItemList.Items {
		iv := &resp.RItemList.Items[i]
		iv.Value, iv.Quality, iv.Timestamp = nil, nil, nil
	}
}

// longestCode is the longest code the reply to a Write is sure to have room
// for. None of those §3.4.2 (pp. 54-55) lists is longer.
var longestCode = xmlda.ErrUnknownItemName

// dropLongCodes replaces codes there may be no room for, the vendor's above
// all, by what they say about the write: E_FAIL or nothing.
func (h *Handler) dropLongCodes(resp *wire.WriteResponse) {
	replaced := 0
	for i := range resp.RItemList.Items {
		id := &resp.RItemList.Items[i].ResultID
		switch {
		case id.IsZero(), xmlda.StandardErrorText(*id) != "" && len(id.Local) <= len(longestCode.Local):
			continue
		case id.IsSuccess():
			*id = xmlda.ErrorCode{}
		default:
			*id = xmlda.ErrFail
		}
		replaced++
	}
	if replaced == 0 {
		return
	}
	h.log.Warn("result codes of a Write replaced by E_FAIL or none to stay below the response limit", "items", replaced)
}

// keepRoomForResults makes sure that a response with nothing but the results
// of the writes can be sent, whichever they are. It is asked before anything is
// written, when the request can still be refused, and send relies on the
// answer. The error is errResponseTooLarge if the response would exceed
// Config.MaxResponseBytes, or one of those of requestMemory.reserve. Otherwise
// the memory for it is kept until the request is over.
func (r writeReply) keepRoomForResults(w http.ResponseWriter, version soap.Version) error {
	mem := memoryOf(w)
	limit := r.h.cfg.MaxResponseBytes
	if limit <= 0 {
		limit = math.MaxInt64
	}
	if mem != nil && mem.budget.limit > 0 {
		// What needs no memory of the budget. A buffer can be twice as large
		// as its content.
		limit = min(limit, (requestAllowance-mem.held)/2-minBufferChunk)
	}
	// Encoding costs time, so not for a request that is far from the limit.
	// Escaping makes at most six bytes of one.
	const perItem, envelope, escaped = 512, 4096, 6
	size := int64(envelope + escaped*(len(r.req.Options.ClientRequestHandle)+len(localeFor(r.req.Options, r.oc.status.SupportedLocaleIDs))))
	for i, it := range r.req.ItemList.Items {
		size += int64(perItem + escaped*(len(it.ClientItemHandle)+len(r.refs[i].ItemName)+len(r.refs[i].ItemPath)))
	}
	if size <= limit {
		return nil
	}
	r.results = slices.Repeat([]backend.Result[backend.WriteOutcome]{{ResultID: longestCode}}, len(r.refs))
	r.withoutErrors = true
	resp := r.response()
	dropTexts(&resp)
	dropQualities(&resp)
	out, err := encodeResponse(r.h, w, version, resp)
	if err != nil {
		if errors.Is(err, errResponseTooLarge) || isBudgetError(err) {
			return err
		}
		return nil // send deals with it
	}
	needed := out.buf.capacity()
	out.buf.discard()
	return mem.keep(needed)
}

// timedOutBeforeCall is the fault of a request whose time ran out before the
// backend was called for its operation. Of a Write it says that nothing was
// written, which a client cannot otherwise know from E_TIMEDOUT.
func timedOutBeforeCall(opName string) *soap.Fault {
	f := fault(xmlda.ErrTimedOut, xmlda.StandardErrorText(xmlda.ErrTimedOut))
	if opName == "Write" {
		f.Text += " " + writeNotStarted
	}
	return f
}

// writeFailedBeforeCall is backendFailed for a Write that failed before
// Writer.Write was called, as when the state of the server could not be had.
// Whatever the failure, the items were not written, and the reply says so.
func (h *Handler) writeFailedBeforeCall(w http.ResponseWriter, version soap.Version, err error) {
	h.noteBackendFailure("Write", err)
	h.noteCode(backend.ErrorCodeFor(err))
	f := h.backendErrorFault("Write", err)
	if errors.Is(err, backendslots.ErrNotEntered) {
		f.Text = writeNotReached
	} else {
		f.Text += " " + writeNotStarted
	}
	writeFault(w, version, f)
}
