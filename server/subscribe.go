package server

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/internal/soap"
	"github.com/dernate/gopcxmlda-server/internal/subscription"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// msInt32 renders a Duration as the millisecond count the wire's xsd:int
// fields carry, saturating instead of wrapping.
//
// The client's own RequestedSamplingRate arrives as an xsd:int and so
// cannot overflow on the way back out, but a server-side default
// (Config.DefaultSamplingRate) or a backend-revised rate is an arbitrary
// time.Duration — and a plain int32 conversion of one over ~24 days
// wraps to a negative RevisedSamplingRate, telling the client the server
// will sample in the past.
func msInt32(d time.Duration) int32 {
	ms := d / time.Millisecond
	if ms > math.MaxInt32 {
		return math.MaxInt32
	}
	if ms < 0 {
		return 0
	}
	return int32(ms)
}

// convertible reports whether values of v's data type can be converted to
// reqType at all. A present value that merely does not fit the requested
// type's range, or a string that is no literal of it, does not make them
// inconvertible: the item stays subscribed, reports the condition for that
// value, and delivers the next one that fits.
//
// The value itself is not read. It can be megabytes, for each of a thousand
// items, and that would be outside of what replyValues bounds.
func convertible(v xmlda.Value, reqType *xmlda.QName) bool {
	if undefinedType(reqType) {
		return false
	}
	if !v.IsValid() || v.IsNil() && v.TypeName().Local == "anyType" {
		// The backend declared no data type to judge by. §3.5.2 (p. 60) has
		// an item rejected for "error conditions" that were detected; not
		// knowing the type is none. applyReqType judges each value as it
		// comes.
		return true
	}
	if _, ok := coerceToReqType(xmlda.NewNil(v.TypeName()), reqType); ok {
		return true // no conversion is asked for
	}
	for _, v := range representatives(v) {
		if _, ok := coerceToReqType(v, reqType); ok || coercionError(v, *reqType) == xmlda.ErrRange {
			return true
		}
	}
	return false
}

// representatives returns values such that at least one of them converts to
// each other type that values of the type of v can be converted to at all.
// It has none for a type without any conversion.
func representatives(v xmlda.Value) []xmlda.Value {
	if v.Kind() != xmlda.KindScalar {
		return nil
	}
	switch v.Type() {
	case xmlda.TypeString:
		// Which types a string converts to depends on what it says.
		texts := []string{"0", "2000-01-01T00:00:00Z", "00:00:00Z", "2000-01-01Z", "PT0S"}
		values := make([]xmlda.Value, len(texts))
		for i, text := range texts {
			values[i] = xmlda.NewString(text)
		}
		return values
	case xmlda.TypeByte, xmlda.TypeUnsignedByte, xmlda.TypeShort, xmlda.TypeUnsignedShort, xmlda.TypeInt, xmlda.TypeUnsignedInt,
		xmlda.TypeLong, xmlda.TypeUnsignedLong, xmlda.TypeFloat, xmlda.TypeDouble, xmlda.TypeDecimal:
		return []xmlda.Value{xmlda.NewInt32(0)}
	case xmlda.TypeBoolean:
		return []xmlda.Value{xmlda.NewBool(false)}
	case xmlda.TypeDateTime:
		return []xmlda.Value{xmlda.NewDateTime(time.Unix(0, 0))}
	case xmlda.TypeTime:
		return []xmlda.Value{xmlda.NewTime(time.Unix(0, 0))}
	case xmlda.TypeDate:
		return []xmlda.Value{xmlda.NewDate(time.Unix(0, 0))}
	case xmlda.TypeDuration:
		d, err := xmlda.NewDuration("PT0S")
		if err != nil {
			return nil // it is one
		}
		return []xmlda.Value{d}
	}
	return nil
}

// timedOutItems is the outcome of items that were not processed by the
// RequestDeadline: "E_TIMEDOUT errors for unprocessed items" (§3.1.6, p.34).
// They are rejected, so there is no subscription (§3.5.2, p.60).
func timedOutItems(items []subscription.CreateItemRequest) []subscription.CreateItemResult {
	out := make([]subscription.CreateItemResult, len(items))
	for i, it := range items {
		out[i] = subscription.CreateItemResult{ClientItemHandle: it.ClientItemHandle, ResultID: xmlda.ErrTimedOut,
			DiagnosticInfo: "the item could not be checked by the RequestDeadline"}
	}
	return out
}

func (h *Handler) handleSubscribe(ctx context.Context, w http.ResponseWriter, doc *wire.Document, oc opContext) {
	var env soap.Envelope[wire.SubscribeRequest]
	if err := doc.Decode(&env); err != nil {
		h.metrics.IncRequestError("Subscribe", "parse")
		writeFault(w, soapVersion(doc), h.requestDecodeFault("Subscribe", err))
		return
	}
	req := env.Body.Content
	ctx = oc.withLocale(ctx, req.Options)

	if deadlinePassed(req.Options, oc.rcvTime) {
		h.metrics.IncRequestError("Subscribe", "deadline_exceeded")
		writeFault(w, soapVersion(doc), fault(xmlda.ErrTimedOut, xmlda.StandardErrorText(xmlda.ErrTimedOut)))
		return
	}
	if len(req.ItemList.Items) == 0 {
		h.metrics.IncRequestError("Subscribe", "empty_item_list")
		writeFault(w, soapVersion(doc), sendersFault(fault(xmlda.ErrFail, "at least one item is required")))
		return
	}
	// Both limits, not just the per-subscription one: MaxItemsPerRequest is
	// documented as bounding "a single Read/Write/Subscribe/GetProperties
	// request", and a deployment that lowers it expects that to hold for
	// Subscribe too.
	if !h.checkItemCount(len(req.ItemList.Items)) || !h.checkSubscriptionItemCount(len(req.ItemList.Items)) {
		h.metrics.IncRequestError("Subscribe", "limit_exceeded")
		writeFault(w, soapVersion(doc), sendersFault(limitExceededFault("too many items in one Subscribe request")))
		return
	}
	if h.rejectOverlongOptions(w, doc, "Subscribe", req.Options,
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
	h.logRefusedItems("Subscribe", refused)

	// An item whose own attributes could not be interpreted is never
	// offered to the subscription engine: it resolves to a per-item
	// ResultID directly (wire.ItemDecodeError), so one malformed
	// Deadband or unresolvable ReqType costs the client that item instead
	// of the whole subscription. engineIdx maps each engine request slot
	// back to its position in req.ItemList.Items.
	items := make([]subscription.CreateItemRequest, 0, len(req.ItemList.Items))
	var types typeNames
	engineIdx := make([]int, 0, len(req.ItemList.Items))
	refs := make([]backend.ItemRef, len(req.ItemList.Items))
	clientHandles := make([]string, len(req.ItemList.Items))
	decodeErrs := make([]error, len(req.ItemList.Items))
	for i, it := range req.ItemList.Items {
		p := wire.MergeItemParams(req.Params, req.ItemList.Params, it.Params)
		ref := backend.ItemRef{ItemName: it.ItemName}
		if p.ItemPath != nil {
			ref.ItemPath = *p.ItemPath
		}
		refs[i] = ref
		clientHandles[i] = it.ClientItemHandle
		if it.DecodeErr != nil {
			decodeErrs[i] = it.DecodeErr
			continue
		}

		// 0 asks for "the fastest practical rate", no attribute at all for
		// "some server default rate" (§2.5.3, pp.15-16). A negative rate is
		// a legal xsd:int that means nothing; it is taken for none.
		var rate time.Duration
		fastest := false
		if r := p.RequestedSamplingRate; r != nil {
			rate, fastest = max(0, msToDuration(*r)), *r == 0
		}
		var deadband float64
		if p.Deadband != nil {
			deadband = *p.Deadband
			// §3.5.1: "The deadband value shall be in the range 0-100
			// percent." Taking an out-of-range value at face value has a
			// failure mode a deadband must not have: anything above 100
			// silences the item almost completely, and the client is never
			// told. Reported as this one item's condition, like every
			// other unusable item attribute.
			if deadband < 0 || deadband > 100 || math.IsNaN(deadband) {
				decodeErrs[i] = &wire.ItemDecodeError{
					Field: "Deadband",
					Code:  xmlda.ErrRange,
					Err:   fmt.Errorf("%v is outside the permitted range of 0-100 percent", deadband),
				}
				continue
			}
		}
		var enableBuffering bool
		if p.EnableBuffering != nil {
			enableBuffering = *p.EnableBuffering
		}
		items = append(items, subscription.CreateItemRequest{
			Ref:                   ref,
			ClientItemHandle:      it.ClientItemHandle,
			RequestedSamplingRate: rate,
			FastestSamplingRate:   fastest,
			Deadband:              deadband,
			EnableBuffering:       enableBuffering,
			// ReqType is hierarchical for Subscribe exactly as it is for
			// Read (the schema carries it on SubscribeRequestItemList and
			// SubscribeRequestItem alike). It used to be merged here and
			// then dropped, so a client subscribing an unsignedShort item
			// as xsd:double silently got unsignedShort back — neither the
			// conversion it asked for nor the E_BADTYPE that would have
			// told it so.
			ReqType: types.keep(p.ReqType),
		})
		engineIdx = append(engineIdx, i)
	}

	// Every item was rejected at decode time: there is nothing to
	// subscribe, so no subscription is created and ServerSubHandle stays
	// empty — the same outcome REQ-SUBSCRIPTION-002 defines for a request
	// whose every item the backend rejected.
	var res subscription.CreateResult
	var badValues []xmlda.ErrorCode // of items, if no values are to be returned
	values := h.newReplyValues(ctx, w)
	createCtx, cancel := h.withRequestDeadline(ctx, req.Options)
	defer cancel()
	switch {
	case len(items) == 0:
	case requestDeadlineExpired(createCtx):
		res.Items = timedOutItems(items)
	default:
		// Whether an initial value has the requested type is part of the
		// answer, also if the value itself is not.
		if !req.ReturnValuesOnReply {
			badValues = make([]xmlda.ErrorCode, len(items))
		}
		var err error
		res, err = h.subs.Create(createCtx, subscription.CreateRequest{
			Items:                items,
			ReturnValuesOnReply:  req.ReturnValuesOnReply,
			SubscriptionPingRate: msToDuration(req.SubscriptionPingRate),
			CheckItem: func(i int, sample backend.ItemSample) xmlda.ErrorCode {
				if !convertible(sample.Value, items[i].ReqType) {
					return xmlda.ErrBadType
				}
				if badValues != nil && values.next() == nil {
					values.skipped = false
					if _, _, code := values.convert(sample, true, xmlda.ErrorCode{}, items[i].ReqType); !values.skipped {
						badValues[i] = code
					}
				}
				return xmlda.ErrorCode{}
			},
		})
		if err != nil {
			if errors.Is(err, subscription.ErrTooManySubscriptions) || errors.Is(err, subscription.ErrTooManyItems) {
				h.metrics.IncRequestError("Subscribe", "limit_exceeded")
				writeFault(w, soapVersion(doc), limitExceededFault(strings.TrimPrefix(err.Error(), "subscription: ")))
				return
			}
			if errors.Is(err, subscription.ErrShuttingDown) {
				// A shutting-down server is a server-state condition, not the
				// generic E_FAIL a bare context.Canceled used to produce.
				h.metrics.IncRequestError("Subscribe", "server_state")
				writeFault(w, soapVersion(doc), fault(xmlda.ErrServerState, xmlda.StandardErrorText(xmlda.ErrServerState)))
				return
			}
			if !requestDeadlineExpired(createCtx) {
				h.backendFailed(w, soapVersion(doc), "Subscribe", err)
				return
			}
			h.log.Debug("RequestDeadline passed while reading", "operation", "Subscribe", "items", len(items))
			res = subscription.CreateResult{Items: timedOutItems(items)}
		}
	}
	// Until the client has the handle, the subscription is of no use to
	// anybody: the client can neither poll nor cancel it, and only the
	// abandonment reaper would eventually collect it (after
	// SubscriptionPingRate × ReapGraceMultiplier, a value the client itself
	// chooses, up to Config.MaxSubscriptionPingRate). A client retrying a failed Subscribe
	// would accumulate one such unreachable, backend-polling subscription
	// per attempt.
	undelivered := errReplyPanicked
	defer func() {
		if undelivered != nil && h.subs.Cancel(res.Handle) {
			h.metrics.IncSubscriptionError("subscribe_not_delivered")
			h.log.Info("a new subscription was cancelled because the client did not get its handle",
				"handle", res.Handle.Short(), "error", undelivered.Error())
		}
	}()

	// Fan the engine's results back out to their original request
	// positions, so the reply's item order matches the request's — which
	// is how a client without ClientItemHandles matches them up at all.
	engineResults := make([]subscription.CreateItemResult, len(req.ItemList.Items))
	fastest := time.Duration(0) // rate of a subscribed item
	for j, i := range engineIdx {
		if j < len(res.Items) {
			engineResults[i] = res.Items[j]
			if rate := res.Items[j].RevisedSamplingRate; hasUsableValue(res.Items[j].ResultID) && (fastest == 0 || rate < fastest) {
				fastest = rate
			}
			if badValues != nil && badValues[j].IsError() && !res.Items[j].ResultID.IsError() {
				engineResults[i].ResultID = badValues[j]
			}
			continue
		}
		engineResults[i] = subscription.CreateItemResult{
			ClientItemHandle: clientHandles[i],
			ResultID:         xmlda.ErrFail,
		}
	}

	// §3.5.2: "If ReturnValuesOnReply is false and no errors are found,
	// RItemList will be empty." Sending one entry per requested item
	// regardless meant a client got a list of value-less, quality-less
	// <ItemValue> elements it had explicitly not asked for — and a client
	// that reads an RItemList entry as "this item is reporting something"
	// (the usual shape of a DA bridge) then sees an item with no quality.
	// Items carrying a condition are still reported: those ARE the errors
	// the sentence excludes, and S_UNSUPPORTEDRATE in particular is how a
	// revised sampling rate reaches the client at all.
	keepValueless := req.ReturnValuesOnReply
	listItems := make([]wire.SubscribeItemValue, 0, len(req.ItemList.Items))
	codes := make([]xmlda.ErrorCode, 0, len(req.ItemList.Items))
	// The items that are listed without a value because that was not looked at.
	// The client gets it with the next refresh. An error would say that the item
	// was rejected, and only "readily available" values are due now (§3.5.2, p.59).
	var owed []subscription.CreateItemResult
	// The list-level RevisedSamplingRate is the rate requested for the list,
	// or the "Minimum (Fastest Supported Item Sampling Rates)" if that is
	// more or nothing was requested (§2.5.3, p.17). How fast an item could
	// be is not known, only what it got. That comes to the same: if all got
	// more than the list's rate, those that inherited it got their fastest.
	//
	// Except if none inherited it: a list of 50 ms with items of 5 s and 7 s
	// gives 5 s, while the pseudo code would give what the fastest of them is
	// capable of. But the rate is "an indication of the fastest that a client
	// should be submitting SubscriptionPolledRefresh requests" (p.15), and
	// nothing can have changed any sooner than after these 5 s.
	listRate := fastest
	if r := wire.MergeItemParams(req.Params, req.ItemList.Params, wire.ItemParams{}).RequestedSamplingRate; r != nil && fastest > 0 {
		listRate = max(listRate, msToDuration(*r))
	}
	for i := range req.ItemList.Items {
		if err := values.next(); err != nil {
			undelivered = err
			refuseResponse(h, w, "Subscribe", soapVersion(doc), err, "")
			return
		}
		if decodeErrs[i] != nil {
			iv, code := buildItemDecodeFailure(refs[i], clientHandles[i], decodeErrs[i], req.Options)
			listItems = append(listItems, wire.SubscribeItemValue{ItemValue: iv})
			codes = append(codes, code)
			continue
		}
		itemRes := engineResults[i]
		values.skipped = false
		sample, haveSample, resultID := values.convert(itemRes.Sample, itemRes.HaveSample, itemRes.ResultID, itemRes.ReqType)
		if !keepValueless && resultID.IsZero() {
			// Nothing to report for this item and no values were asked
			// for: it stays out of RItemList entirely.
			continue
		}
		iv := values.buildItemValue(refs[i], itemRes.ClientItemHandle, sample, haveSample, resultID,
			itemRes.DiagnosticInfo, req.Options)
		if values.skipped {
			owed = append(owed, itemRes)
			haveSample = false
			iv = values.buildItemValue(refs[i], itemRes.ClientItemHandle, backend.ItemSample{}, false, itemRes.ResultID,
				itemRes.DiagnosticInfo, req.Options)
		}
		if !keepValueless && iv.ResultID.IsZero() {
			continue // it was a success code that cannot be sent
		}
		if !haveSample && hasUsableValue(iv.ResultID) {
			// The entry has no value because none was asked for, not because
			// the item has none: an S_ code leaves it healthy (§2.6), and
			// buildItemValue's "bad" for a missing sample would say the
			// opposite. Without a value there is no quality to report either.
			iv.Quality = nil
			if keepValueless && values.skipped {
				// One was asked for and comes with a refresh. No quality would
				// mean a good one (§3.1.5, p.32), for which a value is due now.
				// The specification only lists the name of this one (p.30). In
				// OPC DA, to whose quality word it refers (p.32), it is for items
				// added to a group whose values the server does not have yet.
				waiting := xmlda.NewQuality(xmlda.QualityBadWaitingForInitialData, xmlda.LimitNone, 0)
				iv.Quality = &waiting
			}
		}
		codes = append(codes, iv.ResultID)
		listItems = append(listItems, wire.SubscribeItemValue{
			RevisedSamplingRate: msInt32(itemRes.RevisedSamplingRate),
			ItemValue:           iv,
		})
	}

	resp := wire.SubscribeResponse{
		ServerSubHandle: string(res.Handle),
		Result:          h.replyBase(oc, req.Options.ClientRequestHandle, req.Options),
		RItemList: wire.SubscribeReplyItemList{
			RevisedSamplingRate: msInt32(listRate),
			Items:               listItems,
		},
		Errors: buildErrors(codes, h.errorTextFunc(req.Options, oc)),
	}
	version := soapVersion(doc)
	out, err := encodeResponse(h, w, version, resp)
	if err != nil {
		undelivered = err
		refuseResponse(h, w, "Subscribe", version, err, "")
		return
	}
	h.subs.Owe(owed)
	finish, err := sendAllButLast(ctx, w, version, out)
	undelivered = err
	finish()
}

// errReplyPanicked is reported if building a Subscribe's reply panicked; the
// panic itself is logged where it is recovered.
var errReplyPanicked = errors.New("server: building the reply panicked")
