package server

import (
	"context"
	"encoding/xml"
	"errors"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/internal/element"
	"github.com/dernate/gopcxmlda-server/internal/wire"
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
func deadlinePassed(opts wire.RequestOptions, received time.Time) bool {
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
func (h *Handler) withRequestDeadline(ctx context.Context, opts wire.RequestOptions) (context.Context, context.CancelFunc) {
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

// callContext returns a context for one backend call, a child of ctx, and what
// cancels it. A child of a requestDeadlineContext is one too: the context
// package would take it for a child of what that wraps, and its Err would be
// context.Canceled once the RequestDeadline passes.
func callContext(ctx context.Context) (context.Context, context.CancelFunc) {
	child, cancel := context.WithCancel(ctx)
	if c, ok := ctx.(requestDeadlineContext); ok {
		return requestDeadlineContext{child, c.deadline}, cancel
	}
	return child, cancel
}

// optionsBeforeDecoding returns the RequestOptions of a request that has not
// been decoded yet, because the RequestDeadline already applies while the
// server state is fetched. It is the zero RequestOptions for an operation
// that has none.
//
// To keep that cheap, whatever the number of items, it reads no further than
// to the first child of the operation, which is where the schema has
// <Options>. If it is elsewhere, or cannot be decoded, that is left to the
// operation, which checks the deadline once more.
func optionsBeforeDecoding(opName string, doc *wire.Document) wire.RequestOptions {
	switch opName {
	case "Read", "Write", "Subscribe", "SubscriptionPolledRefresh":
	default:
		return wire.RequestOptions{}
	}
	var first firstOptions
	_ = doc.Decode(&first)
	return first.options
}

// firstOptions decodes from an envelope what optionsBeforeDecoding needs. It
// ends the decoding by an error.
type firstOptions struct{ options wire.RequestOptions }

var errOptionsSeen = errors.New("server: the rest of the request is not needed yet")

func (f *firstOptions) UnmarshalXML(d *xml.Decoder, _ xml.StartElement) error {
	// Below the envelope: past any header, into the Body and the operation.
	for depth := 1; ; {
		tok, err := d.Token()
		if err != nil {
			return err
		}
		switch t := tok.(type) {
		case xml.EndElement:
			return errOptionsSeen // of an operation without content
		case xml.StartElement:
			switch {
			case depth == 1 && t.Name.Local != "Body":
				if err := d.Skip(); err != nil {
					return err
				}
				continue
			case depth == 3:
				if element.Is(t.Name, xmlda.Namespace, "Options") {
					var options wire.RequestOptions
					if d.DecodeElement(&options, &t) == nil {
						f.options = options
					}
				}
				return errOptionsSeen
			}
			depth++
		}
	}
}

// statusByDeadline is statusFor for a request with the given options. If the
// RequestDeadline passes first, the status last known has to do: nothing is
// processed under it any more, but the response, which reports each item as
// E_TIMEDOUT (p.34), must state a ServerState (§3.1.8). Without one the error
// is errRequestDeadline.
func (h *Handler) statusByDeadline(ctx context.Context, opName string, opts wire.RequestOptions) (backend.ServerStatus, error) {
	ctx, cancel := h.withRequestDeadline(ctx, opts)
	defer cancel()
	status, err := h.statusFor(ctx, opName)
	if err != nil && requestDeadlineExpired(ctx) {
		if last := h.lastStatus.Load(); last != nil {
			return *last, nil
		}
		return backend.ServerStatus{}, errRequestDeadline
	}
	return status, err
}
