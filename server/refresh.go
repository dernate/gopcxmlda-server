package server

import (
	"context"
	"encoding/xml"
	"errors"
	"math"
	"net/http"
	"slices"
	"time"

	"github.com/dernate/gopcxmlda-server/internal/soap"
	"github.com/dernate/gopcxmlda-server/internal/subscription"
	"github.com/dernate/gopcxmlda-server/internal/valuecheck"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

func (h *Handler) handlePolledRefresh(ctx context.Context, w http.ResponseWriter, doc *wire.Document, oc opContext) {
	var env soap.Envelope[wire.SubscriptionPolledRefreshRequest]
	if err := doc.Decode(&env); err != nil {
		h.metrics.IncRequestError("SubscriptionPolledRefresh", "parse")
		writeFault(w, soapVersion(doc), h.requestDecodeFault("SubscriptionPolledRefresh", err))
		return
	}
	req := env.Body.Content

	// Once the request has arrived in time, "HoldTime and WaitTime control the
	// server behavior" alone (§3.6.1, p.62).
	if deadlinePassed(req.Options, oc.rcvTime) {
		h.metrics.IncRequestError("SubscriptionPolledRefresh", "deadline_exceeded")
		writeFault(w, soapVersion(doc), fault(xmlda.ErrTimedOut, xmlda.StandardErrorText(xmlda.ErrTimedOut)))
		return
	}
	if h.rejectOverlongOptions(w, doc, "SubscriptionPolledRefresh", req.Options) {
		return
	}
	now := h.clk.Now()
	holdTime, code, bad := h.resolveHoldTime(req.HoldTime, now)
	if bad {
		h.metrics.IncRequestError("SubscriptionPolledRefresh", "invalid_hold_time")
		writeFault(w, soapVersion(doc), fault(code, xmlda.StandardErrorText(code)))
		return
	}

	// The handle list is bounded like every other per-request collection
	// (REQ-LIMITS-001): each valid handle costs fan-in goroutines for the
	// call's duration, so an unbounded list is an amplification vector.
	if !h.checkItemCount(len(req.ServerSubHandles)) {
		h.metrics.IncRequestError("SubscriptionPolledRefresh", "limit_exceeded")
		writeFault(w, soapVersion(doc), sendersFault(limitExceededFault("too many subscription handles in one SubscriptionPolledRefresh request")))
		return
	}

	handles := make([]subscription.Handle, len(req.ServerSubHandles))
	for i, s := range req.ServerSubHandles {
		handles[i] = subscription.Handle(s)
	}

	// Hold and Wait share one budget: capping each separately still let
	// their sum reach twice the cap, which then raced the request's own
	// context deadline.
	waitTime := min(msToDuration(req.WaitTime), h.cfg.MaxPolledRefreshWait)
	if holdTime != nil {
		remaining := h.cfg.MaxPolledRefreshWait - max(holdTime.Sub(now), 0)
		waitTime = min(waitTime, max(remaining, 0))
	}

	// What completes the answer has to wait until the subscriptions are free
	// for the next refresh: a client may send that as soon as it has this
	// answer, and on another connection.
	finish := func() {}
	err := h.subs.PolledRefreshFunc(ctx, subscription.RefreshRequest{
		Handles:        handles,
		HoldTime:       holdTime,
		WaitTime:       waitTime,
		ReturnAllItems: req.ReturnAllItems,
	}, func(res *subscription.RefreshResult) (err error) {
		if holdTime != nil {
			oc.status.State = h.stateNow(ctx, oc.status.State)
		}
		finish, err = h.deliverRefresh(ctx, w, soapVersion(doc), res, req.Options, oc)
		return err
	})
	if err != nil {
		code := xmlda.ErrFail
		switch {
		case errors.Is(err, subscription.ErrBusy):
			code = xmlda.ErrBusy
		case errors.Is(err, subscription.ErrNoSubscription):
			code = xmlda.ErrNoSubscription
		case errors.Is(err, context.DeadlineExceeded):
			code = xmlda.ErrTimedOut
		case errors.Is(err, context.Canceled):
			// The client hung up, or the server is shutting down; either
			// way there is nobody left to read a fault, but E_SERVERSTATE
			// is the honest code rather than a generic E_FAIL.
			code = xmlda.ErrServerState
		}
		h.metrics.IncSubscriptionError(code.Local)
		writeFault(w, soapVersion(doc), fault(code, xmlda.StandardErrorText(code)))
		return
	}
	finish()
}

// deliverRefresh sends res except for its end, which finish does, or
// has finish answer with a fault. The error is for PolledRefreshFunc.
//
// A reply that would exceed Config.MaxResponseBytes, or that would not fit
// into Config.MaxBufferedBytes even if the server were idle, is made to fit by
// leaving out the oldest changes. A fault instead would hit the same client
// again at its next poll, and at every one after that, while the changes it
// waits for pile up; DataBufferOverflow is the specification's way to say
// that there were more than the server's resources allow (§3.6.2 p. 65),
// and it obliges the server to "provide at least the most recent change for
// each item". What there is no room for even so waits for the next refresh, and
// goes before all else then. A value that no reply has room for is replaced by
// E_OUTOFMEMORY for that item, once; the others get theirs
// (subscription.RefreshResult.Reduce).
//
// A fault says that the operation "fails entirely" (§2.6, p.21), and is left for
// the case that the reply has no room for a single item even without its value,
// or with ReturnAllItems not for all of them. No change is lost then. The same
// goes if it is other requests that leave no memory: that is over soon, and no
// reason to give up any.
func (h *Handler) deliverRefresh(ctx context.Context, w http.ResponseWriter, version soap.Version,
	res *subscription.RefreshResult, opts wire.RequestOptions, oc opContext) (finish func(), err error) {
	const opName = "SubscriptionPolledRefresh"
	// Each attempt has a limit of its own for the work on the values.
	var resp wire.SubscriptionPolledRefreshResponse
	encode := func() (out *limitedBuffer, err error) {
		if resp, err = h.refreshResponse(h.newReplyValues(ctx, w), res, opts, oc); err != nil {
			return nil, err
		}
		return encodeResponse(h, w, version, resp)
	}
	out, err := encode()
	tooLarge := func() bool { return errors.Is(err, errResponseTooLarge) || errors.Is(err, errBudgetTooSmall) }
	limit, value := "Config.MaxResponseBytes", h.cfg.MaxResponseBytes
	if tooLarge() {
		if errors.Is(err, errBudgetTooSmall) {
			limit, value = "Config.MaxBufferedBytes", h.cfg.MaxBufferedBytes
		}
		room, alone := h.roomForItems(w, version, resp, h.errorTextFunc(opts, oc))
		res.Alone = alone
		if !hasError(resp.Errors, xmlda.ErrOutOfMemory) {
			var text byteCounter
			for _, e := range buildErrors([]xmlda.ErrorCode{xmlda.ErrOutOfMemory}, h.errorTextFunc(opts, oc)) {
				enc := xml.NewEncoder(&text)
				undeclare := wire.DeclareAncestorNamespaces(enc, wire.ResponseNamespaces())
				_ = enc.EncodeElement(e, xml.StartElement{Name: xml.Name{Local: "Errors"}})
				undeclare()
			}
			res.TextRoom = int64(text)
		}
		// The others are for the case that the estimate of the first was too low.
		for _, room := range []int64{room, 0, -1} {
			if !tooLarge() || !res.Reduce(room, h.refreshItemSize(h.newReplyValues(ctx, w), res.Whole(room), opts)) {
				continue
			}
			if out, err = encode(); err == nil {
				h.log.Warn("reply reduced by a configured limit; the oldest changes are left out, "+
					"and what there is no room for even so waits for the next refresh", "operation", opName,
					"limit", limit, "value", value)
				break
			}
		}
	}
	if cause := err; cause != nil {
		return func() {
			refuseResponse(h, w, opName, version, cause, ", even with a single item or, for ReturnAllItems, without the values; "+
				"ask for fewer ServerSubHandles at once, or subscribe fewer items per subscription")
		}, subscription.ErrFaulted
	}
	for _, s := range res.Subscriptions {
		for _, it := range s.Items {
			if it.TooLarge {
				h.logItemProblem(h.log.Warn, "value too large", subjectOf(it.Ref), "a value is too large for any reply; the client gets E_OUTOFMEMORY for the item instead",
					"operation", opName, "itemPath", it.Ref.ItemPath, "itemName", it.Ref.ItemName, "limit", limit, "value", value)
			}
		}
	}
	return sendAllButLast(ctx, w, version, out)
}

func hasError(errs wire.Errors, code xmlda.ErrorCode) bool {
	return slices.ContainsFunc(errs, func(e wire.OPCError) bool { return e.ID == code })
}

// roomForItems returns how many bytes Config.MaxResponseBytes and
// Config.MaxBufferedBytes leave for the items of a reduced resp, and how many
// there are if only one of its subscriptions has any. That leaves out the text of
// S_DATAQUEUEOVERFLOW, or a large value that needs the mark would not fit after all.
func (h *Handler) roomForItems(w http.ResponseWriter, version soap.Version, resp wire.SubscriptionPolledRefreshResponse, textOf func(xmlda.ErrorCode) string) (room, alone int64) {
	// The handles are all of the same length.
	var list byteCounter
	if len(resp.RItemList) > 1 {
		enc := xml.NewEncoder(&list)
		_ = enc.EncodeElement(wire.SubscriptionPolledRefreshReplyItemList{SubscriptionHandle: resp.RItemList[0].SubscriptionHandle},
			xml.StartElement{Name: xml.Name{Local: "RItemList"}})
	}
	lists := make([]wire.SubscriptionPolledRefreshReplyItemList, len(resp.RItemList))
	for i, l := range resp.RItemList {
		lists[i].SubscriptionHandle = l.SubscriptionHandle
	}
	resp.RItemList = lists
	if !hasError(resp.Errors, xmlda.SuccessDataQueueOverflow) {
		resp.Errors = slices.Concat(resp.Errors, buildErrors([]xmlda.ErrorCode{xmlda.SuccessDataQueueOverflow}, textOf))
	}
	out, err := encodeResponse(h, w, version, resp)
	if err != nil {
		return 0, 0
	}
	size := int64(out.buf.Len())
	out.buf.discard()
	room = memoryOf(w).roomForResponse()
	if limit := h.cfg.MaxResponseBytes; limit > 0 {
		room = min(room, limit)
	}
	// ReplyTime is set anew and varies in length.
	room -= size + 16
	return room, room + int64(list)*int64(max(len(resp.RItemList)-1, 0))
}

// refreshItemSize returns a function that measures an item in a reply, for a
// Reduce to room.
//
// Reduce asks for more than fits: at least once for each item. To keep that
// from costing more the more items there are, it is told that an item does
// not fit into what is left, by a size of all of the room, once those it asked
// about are several times that. It is never told that an item does not fit into
// the room at all, for which Reduce would leave it out for good, unless that is
// so. room is that of a reply with a single item (roomForItems).
//
// What is encoded for that is at most eight times room and two items: four
// times for those that can fit, and as much for those that turn out to be too
// large for all of the room. Beyond that, the latter count like the others.
func (h *Handler) refreshItemSize(values *replyValues, room int64, opts wire.RequestOptions) func(subscription.RefreshItemResult) int64 {
	noRoomLeft := max(room, 1)
	values.limit = 4 * min(noRoomLeft, math.MaxInt64/4)
	tooLarge := int64(0)
	return func(it subscription.RefreshItemResult) int64 {
		if room <= 0 || it.HaveSample && values.next() != nil {
			return noRoomLeft
		}
		if tooLarge > values.limit {
			// Not even a look at whether it can be encoded, for which it would
			// be an item without a value.
			if sent, _ := valuecheck.Size(&it.Sample.Value); it.ReqType == nil && it.HaveSample && valueIsSent(it.Sample) && sent > room {
				return sent
			}
		}
		before := values.sent
		iv := h.refreshItem(values, &it, opts)
		if sent := values.sent - before; sent > room {
			tooLarge += sent
			values.sent = before // it takes nothing away from the others
			return sent          // that is less than it is, but too much already
		}
		var n byteCounter
		enc := xml.NewEncoder(&n)
		defer wire.DeclareAncestorNamespaces(enc, wire.ResponseNamespaces())()
		// An item that cannot be encoded makes the whole reply fail.
		_ = enc.EncodeElement(iv, xml.StartElement{Name: xml.Name{Local: "Items"}})
		if f := valuecheck.Measured.Load(); f != nil {
			(*f)(int64(n))
		}
		// What refreshItem counted is less than that, for an array of small
		// elements several times less.
		if n := int64(n); n <= room {
			values.sent = max(values.sent, before+n)
		} else if tooLarge <= values.limit {
			tooLarge += n
			values.sent = before
		} else {
			values.sent = before + n
		}
		return int64(n)
	}
}

// byteCounter is an io.Writer that only counts.
type byteCounter int64

func (n *byteCounter) Write(p []byte) (int, error) {
	*n += byteCounter(len(p))
	return len(p), nil
}

// refreshItem converts one changed item to its wire form. If there is a value
// for the reply, it is left in it as converted and checked, so that a further
// attempt need not do that again.
func (h *Handler) refreshItem(values *replyValues, it *subscription.RefreshItemResult, opts wire.RequestOptions) wire.ItemValue {
	// HaveSample, not a hardcoded true: an entry reporting an abnormal
	// condition (ResultID set) carries no sample, and building a wire Value
	// from its blank one produced a Good-quality, typeless value that then
	// failed to encode — turning one failing item into a whole-operation
	// E_FAIL for the entire subscription.
	sample, haveSample, resultID := values.convert(it.Sample, it.HaveSample, it.ResultID, it.ReqType)
	iv := values.buildItemValue(it.Ref, it.ClientItemHandle, sample, haveSample, resultID, it.DiagnosticInfo, opts)
	if iv.Value != nil {
		it.Sample.Value, it.ReqType = *iv.Value, nil
	}
	return iv
}

// refreshResponse converts res to its wire form. With the error of values.next
// it is without the items from then on, except for their codes.
//
// A value that values does not look at, because the others take too much work
// already, stays owed: it is taken out of res and comes with a later refresh.
// To say E_OUTOFMEMORY and forget about it would leave the client with an old
// value until the item changes again. With ReturnAllItems the item cannot be
// missing in the reply and says so, but it is owed as well. The first item in
// line is always looked at, so what was owed the longest goes first.
func (h *Handler) refreshResponse(values *replyValues, res *subscription.RefreshResult, opts wire.RequestOptions, oc opContext) (wire.SubscriptionPolledRefreshResponse, error) {
	invalidHandles := make([]string, len(res.InvalidHandles))
	for i, hd := range res.InvalidHandles {
		invalidHandles[i] = string(hd)
	}

	built := map[int]wire.ItemValue{}
	owed := map[int]bool{}
	var stopped error
	for _, it := range res.InLine() {
		if stopped = values.next(); stopped != nil {
			break
		}
		values.skipped = false
		built[it.Seq] = h.refreshItem(values, it, opts)
		if values.skipped {
			owed[it.Seq] = true
		}
	}
	if stopped == nil {
		res.Postpone(owed)
	}

	var rItemLists []wire.SubscriptionPolledRefreshReplyItemList
	var codes []xmlda.ErrorCode
	if len(invalidHandles) > 0 {
		// §3.6.2: Errors are present "if Item Elements contain result codes
		// or if 1 or more ServerSubHandles were invalid".
		codes = append(codes, xmlda.ErrNoSubscription)
	}
	for _, subRes := range res.Subscriptions {
		items := make([]wire.ItemValue, len(subRes.Items))
		for i, it := range subRes.Items {
			iv, ok := built[it.Seq]
			if !ok {
				// roomForItems reserves room for its text: that of the code
				// that will be sent, not of one that no reply can carry.
				code, _ := h.sendableCode("item ResultID", it.Ref.ItemName, it.ResultID)
				codes = append(codes, code)
				continue
			}
			items[i] = iv
			codes = append(codes, iv.ResultID)
		}
		rItemLists = append(rItemLists, wire.SubscriptionPolledRefreshReplyItemList{
			SubscriptionHandle: string(subRes.Handle),
			Items:              items,
		})
	}

	return wire.SubscriptionPolledRefreshResponse{
		DataBufferOverflow:      res.DataBufferOverflow,
		Result:                  h.replyBase(oc, opts.ClientRequestHandle, opts),
		InvalidServerSubHandles: invalidHandles,
		RItemList:               rItemLists,
		Errors:                  buildErrors(codes, h.errorTextFunc(opts, oc)),
	}, stopped
}

// currentStateWait bounds how long a finished refresh waits to learn the
// server's state. The client is waiting for the changes, which are ready.
const currentStateWait = time.Second

// stateNow returns the server state at the end of a long poll. ReplyBase
// reports "the current state" (§3.1.8), and the one opContext carries dates
// from before a hold that may have lasted minutes. If it cannot be had in
// time, atReceipt is the best answer there is.
func (h *Handler) stateNow(ctx context.Context, atReceipt xmlda.ServerState) xmlda.ServerState {
	ctx, cancel := context.WithTimeout(ctx, currentStateWait)
	defer cancel()
	st, err := h.statusFor(ctx, "SubscriptionPolledRefresh")
	if err != nil {
		h.log.Debug("server state unavailable at the end of a long poll, reporting the one at receipt",
			"error", err.Error())
		return atReceipt
	}
	return st.State
}

// resolveHoldTime validates a requested HoldTime and returns the hold
// this server will actually honor, or the fault code to emit if the
// request is unusable (§3.1.9's E_INVALIDHOLDTIME).
//
// A HoldTime that is already past, however far, is reached: the server holds
// off only "until the absolute time of the server is equal or greater than
// this value" (§3.6.1, p.62). That includes 0001-01-01, which some client
// libraries send for a date that was never set.
//
// A HoldTime beyond Config.MaxPolledRefreshWait is CLAMPED to that
// ceiling by default, not rejected. Rejecting it reads as the stricter,
// more honest answer, and it is what this used to do — but the
// specification's own guidance is a range ("generally no more than a
// minute or two", §3.1.6) while the ceiling is an exact number, so a
// client that picks two minutes against a shorter ceiling faults on every
// single poll and never receives its subscription's data at all. Clamping
// gives it a shorter hold and a valid reply; the request's own context
// deadline (MaxPolledRefreshWait + polledRefreshGrace) then cannot be
// raced, because the clamped hold is by construction inside it.
// Config.StrictHoldTime restores the rejecting behavior.
func (h *Handler) resolveHoldTime(holdTime *time.Time, now time.Time) (*time.Time, xmlda.ErrorCode, bool) {
	if holdTime == nil {
		return nil, xmlda.ErrorCode{}, false
	}
	ceiling := now.Add(h.cfg.MaxPolledRefreshWait)
	if holdTime.After(ceiling) {
		if h.cfg.StrictHoldTime {
			return nil, xmlda.ErrInvalidHoldTime, true
		}
		h.log.Debug("SubscriptionPolledRefresh HoldTime clamped to MaxPolledRefreshWait",
			"requested", holdTime.String(), "granted", ceiling.String())
		return &ceiling, xmlda.ErrorCode{}, false
	}
	return holdTime, xmlda.ErrorCode{}, false
}
