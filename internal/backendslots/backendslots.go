// Package backendslots bounds how many calls are inside the backend at the
// same time (server.Config.MaxConcurrentBackendCalls).
//
// Every call of a backend method takes a Ticket, Enters on the goroutine that
// makes the call, and Releases when the method has returned. Whoever stops
// waiting for the call Abandons the ticket, after which the method is not
// called if it has not been by then.
//
// A nil Limiter sets no bound, and its tickets are nil: all their methods do
// nothing, and nothing is allocated.
package backendslots

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"
)

// ErrNotEntered is what errors.Is finds in the error of a call that was not
// made for want of a slot. errors.Is also finds in it why the wait ended: the
// error of the context, or context.DeadlineExceeded.
var ErrNotEntered = errors.New("the call was not made")

type notEntered struct {
	cause  error
	waited time.Duration
}

// Error is what the log says: that the backend was not called, so that nobody
// looks for a fault of the device where there was a queue.
func (e notEntered) Error() string {
	text := ErrNotEntered.Error()
	if waited := e.waited.Round(time.Millisecond); waited > 0 {
		text += ": no free backend slot within " + waited.String()
		// Time running out is what "within" says; errClosed says more.
		if errors.Is(e.cause, context.DeadlineExceeded) && !errors.Is(e.cause, errClosed) {
			return text
		}
	}
	return text + ": " + e.cause.Error()
}

func (e notEntered) Unwrap() []error { return []error{ErrNotEntered, e.cause} }

// errClosed is why a wait ends when the Limiter is closed.
var errClosed = fmt.Errorf("the server is shutting down: %w", context.DeadlineExceeded)

// Limiter hands out a number of slots, to those waiting in the order of their
// coming.
type Limiter struct {
	mu     sync.Mutex
	free   int
	queue  []*Ticket // those waiting; only while free is 0
	closed bool
}

// New returns a Limiter of n slots, or nil, for no bound, if n is not
// positive.
func New(n int) *Limiter {
	if n <= 0 {
		return nil
	}
	return &Limiter{free: n}
}

// Ticket is the claim of one call to a slot.
type Ticket struct {
	l     *Limiter
	asked time.Time
	// wake is closed when the ticket has been given a slot, or will get none.
	wake chan struct{}
	// Guarded by l.mu.
	granted, entered, abandoned bool
}

// Ticket returns the ticket for one call.
func (l *Limiter) Ticket() *Ticket {
	if l == nil {
		return nil
	}
	return &Ticket{l: l, asked: time.Now()}
}

// NotEntered returns the error of this ticket's call, which was not made,
// because of cause. Only for a ticket that is not nil.
func (t *Ticket) NotEntered(cause error) error {
	return notEntered{cause: cause, waited: time.Since(t.asked)}
}

// Waiting reports whether the call has not entered the backend. It is false
// for a nil ticket, whose call never waits.
func (t *Ticket) Waiting() bool {
	if t == nil {
		return false
	}
	t.l.mu.Lock()
	defer t.l.mu.Unlock()
	return !t.entered
}

// Enter waits for a slot, until ctx is done, the ticket is abandoned or the
// Limiter is closed. If it returns nil, the call is to be made, and Release
// called when it has returned. Else it returns an ErrNotEntered and the call
// must not be made.
func (t *Ticket) Enter(ctx context.Context) error {
	if t == nil {
		return nil
	}
	l := t.l
	l.mu.Lock()
	switch err := ctx.Err(); {
	case err != nil:
		l.mu.Unlock()
		return t.NotEntered(err)
	case t.abandoned:
		l.mu.Unlock()
		return t.NotEntered(context.DeadlineExceeded)
	case l.free > 0:
		l.free--
		t.entered = true
		l.mu.Unlock()
		return nil
	case l.closed:
		l.mu.Unlock()
		return t.NotEntered(errClosed)
	}
	t.wake = make(chan struct{})
	l.queue = append(l.queue, t)
	l.mu.Unlock()

	select {
	case <-t.wake:
	case <-ctx.Done():
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	cause := ctx.Err()
	switch {
	case cause != nil:
	case t.abandoned:
		cause = context.DeadlineExceeded
	case !t.granted:
		cause = errClosed
	}
	switch {
	case cause == nil:
		t.entered = true
		return nil
	case t.granted:
		l.pass()
	default:
		l.remove(t)
	}
	return t.NotEntered(cause)
}

// Release returns the slot of a call that has returned.
func (t *Ticket) Release() {
	if t == nil {
		return
	}
	t.l.mu.Lock()
	defer t.l.mu.Unlock()
	t.l.pass()
}

// Abandon is for who stops waiting for the call. It reports true if the call
// has not entered the backend, and then it never will.
func (t *Ticket) Abandon() bool {
	if t == nil {
		return false
	}
	l := t.l
	l.mu.Lock()
	defer l.mu.Unlock()
	if t.entered {
		return false
	}
	if !t.abandoned {
		t.abandoned = true
		// One that has a slot passes it on in Enter; wake is closed already.
		if t.wake != nil && !t.granted && l.remove(t) {
			close(t.wake)
		}
	}
	return true
}

// Close ends all waiting, and there is none from then on. A slot that is free
// can still be taken.
func (l *Limiter) Close() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.closed = true
	for _, t := range l.queue {
		close(t.wake)
	}
	l.queue = nil
}

// pass gives a slot that has come free to the first in the queue. l.mu is
// held.
func (l *Limiter) pass() {
	if len(l.queue) == 0 {
		l.free++
		return
	}
	t := l.queue[0]
	l.queue = slices.Delete(l.queue, 0, 1)
	t.granted = true
	close(t.wake)
}

// remove takes t out of the queue. l.mu is held.
func (l *Limiter) remove(t *Ticket) bool {
	i := slices.Index(l.queue, t)
	if i < 0 {
		return false
	}
	l.queue = slices.Delete(l.queue, i, i+1)
	return true
}
