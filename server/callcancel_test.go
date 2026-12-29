package server

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

// heldPropagation is a context that ends in two steps, which a context of the
// standard library does too: first it is done, then the contexts derived from
// it are cancelled. Between the two, whoever waits for it runs already.
type heldPropagation struct {
	context.Context
	done      chan struct{}
	err       error
	propagate []func()
}

func (c *heldPropagation) Done() <-chan struct{} { return c.done }

func (c *heldPropagation) Err() error {
	select {
	case <-c.done:
		return c.err
	default:
		return nil
	}
}

func (c *heldPropagation) AfterFunc(f func()) func() bool {
	c.propagate = append(c.propagate, f)
	return func() bool { return false }
}

// TestObserveBackend_ACallTheRequestEndedIsNotCancelledOnTop: the context of
// such a call ends with the error of the request's, so that a backend can tell
// a deadline that passed from a client that went away.
func TestObserveBackend_ACallTheRequestEndedIsNotCancelledOnTop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		be, _, _ := newMinimalBackend()
		h := newTestHandler(t, be, Config{}, nil)
		ctx := &heldPropagation{Context: context.Background(), done: make(chan struct{}), err: context.DeadlineExceeded}
		ended := make(chan error, 1)
		go func() {
			time.Sleep(time.Second)
			close(ctx.done)
		}()
		_, err := observeBackend(ctx, h, "Read", time.Minute, func(callCtx context.Context) (int, error) {
			<-callCtx.Done()
			ended <- callCtx.Err()
			return 0, callCtx.Err()
		})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("observeBackend returned %v", err)
		}
		synctest.Wait()
		select {
		case got := <-ended:
			t.Errorf("the call's context ended before the request's had cancelled it: %v", got)
		default:
		}
		for _, f := range ctx.propagate {
			f()
		}
		synctest.Wait()
		select {
		case got := <-ended:
			if !errors.Is(got, context.DeadlineExceeded) {
				t.Errorf("the backend saw %v, want %v", got, context.DeadlineExceeded)
			}
		default:
			t.Error("the call's context did not end with the request's")
		}
	})
}
