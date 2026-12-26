package server

import (
	"context"
	"errors"
	"time"

	"github.com/dernate/gopcxmlda-server/xmlda"
)

// errRequestDeadline is the cause (context.Cause) of a context that ended
// because the client's RequestDeadline passed.
var errRequestDeadline = errors.New("server: the RequestDeadline of the request passed")

// deadlinePassed reports whether opts.RequestDeadline is set and not after
// received, the time the request arrived (ReplyBase's RcvTime): "If
// (RequestDeadline - RcvTime) <= 0 Then E_TIMEDOUT fault" (§3.1.6, p.34).
//
// A deadline that passes later is no fault: "If (RequestDeadline - current
// time) <= 0 Then E_TIMEDOUT errors for unprocessed items". That is what
// withRequestDeadline is for.
//
// Read, Write, Subscribe and SubscriptionPolledRefresh are the operations
// whose request has a RequestDeadline. Browse and GetProperties have no
// RequestOptions and no such attribute (pp. 69, 76); for them only the
// server's own Config.RequestTimeout applies, as it does for the others,
// and "the whole request will fail" when it elapses.
func deadlinePassed(opts xmlda.RequestOptions, received time.Time) bool {
	return opts.RequestDeadline != nil && !opts.RequestDeadline.After(received)
}

// withRequestDeadline returns a context that ends at the request's
// RequestDeadline, at once if it has passed already, and ctx itself if the
// request has none. The time is that of h.clk, the clock the deadline is
// compared with everywhere else.
//
// The caller tells the end of it from that of ctx with
// requestDeadlineExpired: the first concerns the items not processed yet,
// the second the whole request.
func (h *Handler) withRequestDeadline(ctx context.Context, opts xmlda.RequestOptions) (context.Context, context.CancelFunc) {
	if opts.RequestDeadline == nil {
		return ctx, func() {}
	}
	inner, cancel := context.WithCancelCause(ctx)
	stop := func() bool { return true }
	if left := opts.RequestDeadline.Sub(h.clk.Now()); left <= 0 {
		cancel(errRequestDeadline)
	} else {
		stop = h.clk.AfterFunc(left, func() { cancel(errRequestDeadline) }).Stop
	}
	return requestDeadlineContext{inner, *opts.RequestDeadline}, func() {
		stop()
		cancel(context.Canceled)
	}
}

// requestDeadlineExpired reports whether ctx ended because the
// RequestDeadline passed, and not for a reason of the server's own.
func requestDeadlineExpired(ctx context.Context) bool {
	return errors.Is(context.Cause(ctx), errRequestDeadline)
}

// requestDeadlineContext makes a context canceled by withRequestDeadline
// look to the backend like any context with a deadline.
type requestDeadlineContext struct {
	context.Context
	deadline time.Time
}

func (c requestDeadlineContext) Deadline() (time.Time, bool) {
	if d, ok := c.Context.Deadline(); ok && d.Before(c.deadline) {
		return d, true
	}
	return c.deadline, true
}

func (c requestDeadlineContext) Err() error {
	err := c.Context.Err()
	if err != nil && requestDeadlineExpired(c.Context) {
		return context.DeadlineExceeded
	}
	return err
}
