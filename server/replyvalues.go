package server

import (
	"context"
	"errors"
	"math"
	"net/http"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/internal/valuecheck"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

var (
	// errReplyTimedOut reports that the time for the request
	// (Config.RequestTimeout) was over before its reply was complete.
	errReplyTimedOut = errors.New("server: time ran out while the reply was put together")
	// errNotLookedAt reports a value that replyValues did not check because
	// it had already done too much for values that are not in the reply.
	errNotLookedAt = errors.New("server: the values of this reply take more work than Config.MaxResponseBytes allows for")
)

// replyValues checks and converts the values of one reply. It bounds what that
// costs: a request of a few kilobytes can name the same item a thousand times,
// and the item can have a value of megabytes.
//
// The work is measured by the bytes of content that are read. For the values
// that go into the reply it is at most the size a reply can have, plus one
// value: once they are more than that, the reply cannot be sent whatever comes
// after them, and next returns the error that encoding it would. What is read
// without being sent does not make the reply larger, and has the same limit for
// itself: values that cannot be encoded, those that are converted to another
// type, and those that are not text but XML, of which it is not known how much
// will be sent. Beyond that no value is looked at any more (errNotLookedAt),
// because it could be another one of those.
//
// Those items get E_OUTOFMEMORY, and the others are answered as usual:
// "individual items may encounter critical or non-critical exceptions even when
// an operation as a whole succeeds", and E_OUTOFMEMORY is the example of the
// code for a critical one (§2.6, p.21). In a SubscriptionPolledRefresh their
// changes wait for the next one, see Handler.refreshResponse. A Subscribe says
// nothing of such an item, whose value comes with the first refresh.
//
// Every operation that returns values has one: Read, Write, Subscribe,
// SubscriptionPolledRefresh, Browse and GetProperties. It belongs to the
// goroutine of the request.
type replyValues struct {
	h *Handler
	// ctx ends with Config.RequestTimeout. An end by the RequestDeadline is
	// not for the whole reply and is up to the operation.
	ctx context.Context
	// limit is what a reply can have at most, and tooLarge why.
	limit    int64
	tooLarge error
	sent     int64 // at least that much of the reply are values
	unsent   int64 // bytes read of what is not in the reply
	// exhausted says that no more must be read of what is not in the reply. It
	// does not change during an item.
	exhausted bool
	// skipped is set when a value is not looked at for that reason. Who wants to
	// know it of an item has to reset it before.
	skipped bool
}

// newReplyValues also has encodeResponse stop when ctx ends by its deadline.
func (h *Handler) newReplyValues(ctx context.Context, w http.ResponseWriter) *replyValues {
	r := &replyValues{h: h, ctx: ctx, limit: math.MaxInt64}
	if limit := h.cfg.MaxResponseBytes; limit > 0 {
		r.limit, r.tooLarge = limit, errResponseTooLarge
	}
	if mem := memoryOf(w); mem != nil && mem.budget.limit > 0 {
		if limit := mem.budget.limit + requestAllowance - mem.held; limit < r.limit {
			r.limit, r.tooLarge = max(limit, 0), errBudgetTooSmall
		}
	}
	if dw := deadlineWriterOf(w); dw != nil {
		dw.encodeBy = ctx
	}
	return r
}

// timedOut reports whether ctx ended by its deadline. If it is the client that
// closed its side of the connection, it may still read the reply; see
// sendAllButLast.
func timedOut(ctx context.Context) bool {
	return errors.Is(ctx.Err(), context.DeadlineExceeded) && !requestDeadlineExpired(ctx)
}

// next is asked before each item. An error means that there will be no reply
// with these values, so that the rest of them need not be looked at.
func (r *replyValues) next() error {
	if !r.exhausted && r.unsent > r.limit {
		r.exhausted = true
		r.h.log.Warn("values that cannot be sent take too much work; the rest of the items get E_OUTOFMEMORY instead of a value, "+
			"or wait for the next refresh",
			"limit", "Config.MaxResponseBytes", "value", r.limit)
	}
	switch {
	case timedOut(r.ctx):
		return errReplyTimedOut
	case r.sent > r.limit:
		return r.tooLarge
	}
	return nil
}

// check reports whether v can be encoded, and has it remember that. An error
// is xmlda.Value.CheckEncodable's or errNotLookedAt.
func (r *replyValues) check(v *xmlda.Value) error {
	if r.exhausted {
		r.skipped = true
		return errNotLookedAt
	}
	sent, content := valuecheck.Size(v)
	if err := checkEncodable(v); err != nil {
		r.unsent += content
		return err
	}
	r.sent += sent
	// What is not sure to be sent is in values with markup, of which the
	// encoder leaves out comments, for example.
	r.unsent += content - sent
	return nil
}

// convert is applyReqType. An item whose value it does not look at any more
// gets E_OUTOFMEMORY.
func (r *replyValues) convert(sample backend.ItemSample, haveSample bool, resultID xmlda.ErrorCode, reqType *xmlda.QName) (backend.ItemSample, bool, xmlda.ErrorCode) {
	if haveSample && reqType != nil && valueIsSent(sample) && !r.mayConvert(&sample.Value, *reqType) {
		return backend.ItemSample{}, false, xmlda.ErrOutOfMemory
	}
	return applyReqType(sample, haveSample, resultID, reqType)
}

// mayConvert is asked before v is converted to typ. The content of what it is
// converted from is read, but does not go into the reply. Only a scalar value
// is converted, and only to another type than it has.
func (r *replyValues) mayConvert(v *xmlda.Value, typ xmlda.QName) bool {
	if v.Kind() != xmlda.KindScalar || v.TypeName() == typ {
		return true
	}
	if r.exhausted {
		r.skipped = true
		return false
	}
	_, content := valuecheck.Size(v)
	r.unsent += content
	return true
}
