package server

import (
	"context"
	"net/http"
	"slices"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/internal/soap"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

func (h *Handler) handleRead(ctx context.Context, w http.ResponseWriter, doc *wire.Document, oc opContext) {
	var env soap.Envelope[wire.ReadRequest]
	if err := doc.Decode(&env); err != nil {
		h.metrics.IncRequestError("Read", "parse")
		writeFault(w, soapVersion(doc), h.requestDecodeFault("Read", err))
		return
	}
	req := env.Body.Content
	ctx = oc.withLocale(ctx, req.Options)

	if deadlinePassed(req.Options, oc.rcvTime) {
		h.metrics.IncRequestError("Read", "deadline_exceeded")
		writeFault(w, soapVersion(doc), fault(xmlda.ErrTimedOut, xmlda.StandardErrorText(xmlda.ErrTimedOut)))
		return
	}
	// The schema permits an empty list only for the sake of code
	// generators: "at least one Item is required in the ReadRequestItemList,
	// else an E_FAIL will be returned" (§3.3.1, p.47).
	if len(req.ItemList.Items) == 0 {
		h.metrics.IncRequestError("Read", "empty_item_list")
		writeFault(w, soapVersion(doc), sendersFault(fault(xmlda.ErrFail, "at least one item is required")))
		return
	}
	if !h.checkItemCount(len(req.ItemList.Items)) {
		h.metrics.IncRequestError("Read", "limit_exceeded")
		writeFault(w, soapVersion(doc), sendersFault(limitExceededFault("too many items in one Read request")))
		return
	}
	if h.rejectOverlongOptions(w, doc, "Read", req.Options,
		itemParamStrings(req.Params, req.ItemList.Params)...) {
		return
	}
	refused := 0
	for i := range req.ItemList.Items {
		it := &req.ItemList.Items[i]
		if it.DecodeErr == nil {
			if it.DecodeErr = h.itemIdentifierError(it.ItemName, it.Params.ItemPath, it.ClientItemHandle, it.Params.ReqType); it.DecodeErr != nil {
				refused++
			}
		}
	}
	h.logRefusedItems("Read", refused)

	// An item whose own attributes could not be interpreted is never sent
	// to the backend: it resolves to a per-item ResultID directly
	// (wire.ItemDecodeError), so one malformed MaxAge or unresolvable
	// ReqType costs the client that item instead of the entire response.
	// readIdx maps each backend request slot back to its position in
	// req.ItemList.Items.
	readItems := make([]backend.ReadRequestItem, 0, len(req.ItemList.Items))
	readIdx := make([]int, 0, len(req.ItemList.Items))
	merged := make([]wire.ItemParams, len(req.ItemList.Items))
	refs := make([]backend.ItemRef, len(req.ItemList.Items))
	for i, it := range req.ItemList.Items {
		p := wire.MergeItemParams(req.Params, req.ItemList.Params, it.Params)
		merged[i] = p
		ref := backend.ItemRef{ItemName: it.ItemName}
		if p.ItemPath != nil {
			ref.ItemPath = *p.ItemPath
		}
		refs[i] = ref
		if it.DecodeErr != nil {
			continue
		}
		// A negative MaxAge is legal xsd:int with no meaning for
		// "maximum acceptable age"; 0 ("most accurate / force a device
		// read", REQ-READ-004) is the conservative reading.
		var maxAge time.Duration
		if p.MaxAge != nil && *p.MaxAge > 0 {
			maxAge = time.Duration(*p.MaxAge) * time.Millisecond
		}
		readItems = append(readItems, backend.ReadRequestItem{Ref: ref, MaxAge: maxAge})
		readIdx = append(readIdx, i)
	}

	// The slot of an item rejected at decode time stays empty: that item's
	// own condition is reported below without looking at it.
	results := make([]backend.Result[backend.ItemSample], len(req.ItemList.Items))
	values := h.newReplyValues(ctx, w)
	ctx, cancel := h.withRequestDeadline(ctx, req.Options)
	defer cancel()
	timedOut := backend.Result[backend.ItemSample]{ResultID: xmlda.ErrTimedOut,
		DiagnosticInfo: "the value was not available by the RequestDeadline"}
	switch {
	case len(readItems) == 0:
	case requestDeadlineExpired(ctx):
		for _, i := range readIdx {
			results[i] = timedOut
		}
	default:
		backendResults, err := observeBackend(ctx, h, "Read", h.cfg.BackendTimeout, func() ([]backend.Result[backend.ItemSample], error) {
			return h.backend.Reader.Read(ctx, readItems)
		})
		if err != nil && requestDeadlineExpired(ctx) {
			// The items were read in one call, so none is processed.
			h.log.Debug("RequestDeadline passed while reading", "operation", "Read", "items", len(readItems))
			backendResults = slices.Repeat([]backend.Result[backend.ItemSample]{timedOut}, len(readItems))
		} else if err != nil {
			h.backendFailed(w, soapVersion(doc), "Read", err)
			return
		}
		backendResults = checkedResults(h, "Read", backendResults, len(readItems))
		for j, i := range readIdx {
			results[i] = backendResults[j]
		}
	}

	items := make([]wire.ItemValue, len(req.ItemList.Items))
	var codes []xmlda.ErrorCode
	for i, it := range req.ItemList.Items {
		if err := values.next(); err != nil {
			refuseResponse(h, w, "Read", soapVersion(doc), wire.ReadResponse{}, err, "")
			return
		}
		if it.DecodeErr != nil {
			iv, code := buildItemDecodeFailure(refs[i], it.ClientItemHandle, it.DecodeErr, req.Options)
			items[i] = iv
			codes = append(codes, code)
			continue
		}
		res := results[i]
		if requestDeadlineExpired(ctx) && res.ResultID != timedOut.ResultID {
			// This one is still unprocessed (§3.1.6, p.34).
			res = timedOut
			res.DiagnosticInfo = "the RequestDeadline passed before the value was ready to be sent"
		}
		resultID := res.ResultID
		sample := res.Value
		// A success-with-caveat code still carries a usable value: §2.6
		// is explicit that "in case of a critical error the returned
		// value may not be useful. For non-critical exceptions the
		// returned value IS useful, although the client may need to
		// react to an abnormal condition." Treating every non-zero
		// ResultID as "no sample" silently dropped the value for
		// S_CLAMP/S_DATAQUEUEOVERFLOW/S_UNSUPPORTEDRATE — the one case
		// where the client is entitled to both the code and the data.
		haveSample := hasUsableValue(resultID)

		sample, haveSample, resultID = values.convert(sample, haveSample, resultID, merged[i].ReqType)

		items[i] = values.buildItemValue(refs[i], it.ClientItemHandle, sample, haveSample, resultID, res.DiagnosticInfo, req.Options)
		codes = append(codes, items[i].ResultID)
	}

	resp := wire.ReadResponse{
		Result:    h.replyBase(oc, req.Options.ClientRequestHandle, req.Options),
		RItemList: wire.ItemValueList{Items: items},
		Errors:    buildErrors(codes, h.errorTextFunc(req.Options, oc)),
	}
	writeResponse(h, w, "Read", soapVersion(doc), resp)
}
