package backendslots

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// wait starts an Enter and returns its ticket and, later, its error.
func wait(ctx context.Context, l *Limiter) (*Ticket, chan error) {
	t, done := l.Ticket(), make(chan error, 1)
	go func() { done <- t.Enter(ctx) }()
	synctest.Wait()
	return t, done
}

func result(done chan error) (error, bool) {
	synctest.Wait()
	select {
	case err := <-done:
		return err, true
	default:
		return nil, false
	}
}

func TestOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := New(1)
		first, done := wait(t.Context(), l)
		if err, ok := result(done); !ok || err != nil {
			t.Fatal(err, ok)
		}
		var mu sync.Mutex
		var order []int
		for i := range 5 {
			ticket, done := wait(t.Context(), l)
			go func() {
				if <-done == nil {
					mu.Lock()
					order = append(order, i)
					mu.Unlock()
					ticket.Release()
				}
			}()
		}
		first.Release()
		synctest.Wait()
		if !slices.Equal(order, []int{0, 1, 2, 3, 4}) {
			t.Error(order)
		}
	})
}

// TestGivingUp: a waiter that is abandoned, or whose context ends, gets an
// ErrNotEntered and leaves the slot to the next.
func TestGivingUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := New(1)
		first, _ := wait(t.Context(), l)
		ctx, cancel := context.WithCancel(t.Context())
		_, cancelled := wait(ctx, l)
		abandoned, gone := wait(t.Context(), l)
		_, last := wait(t.Context(), l)
		cancel()
		if err, ok := result(cancelled); !ok || !errors.Is(err, ErrNotEntered) || !errors.Is(err, context.Canceled) {
			t.Error(err, ok)
		}
		if !abandoned.Abandon() {
			t.Error("Abandon of a waiter: false")
		}
		if err, ok := result(gone); !ok || !errors.Is(err, ErrNotEntered) || !errors.Is(err, context.DeadlineExceeded) {
			t.Error(err, ok)
		}
		if first.Abandon() {
			t.Error("Abandon of a call that has entered: true")
		}
		if _, ok := result(last); ok {
			t.Error("the last got a slot although the first keeps it")
		}
		first.Release()
		if err, ok := result(last); !ok || err != nil {
			t.Error(err, ok)
		}
	})
}

// TestAbandonedBeforeEnter: an abandoned ticket does not get a free slot, and
// an ended context none either.
func TestAbandonedBeforeEnter(t *testing.T) {
	l := New(1)
	ticket := l.Ticket()
	ticket.Abandon()
	if err := ticket.Enter(context.Background()); !errors.Is(err, ErrNotEntered) {
		t.Error(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := l.Ticket().Enter(ctx); !errors.Is(err, ErrNotEntered) {
		t.Error(err)
	}
	if err := l.Ticket().Enter(context.Background()); err != nil {
		t.Error("the slot is gone:", err)
	}
}

func TestClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := New(1)
		first, _ := wait(t.Context(), l)
		waiting, done := wait(t.Context(), l)
		l.Close()
		if err, ok := result(done); !ok || !errors.Is(err, ErrNotEntered) {
			t.Error(err, ok)
		}
		waiting.Abandon() // no second wake
		if err := l.Ticket().Enter(t.Context()); !errors.Is(err, ErrNotEntered) {
			t.Error("waited, or entered, after Close:", err)
		}
		first.Release()
		if err := l.Ticket().Enter(t.Context()); err != nil {
			t.Error("a free slot after Close:", err)
		}
	})
}

// TestRaces: however giving up, granting and closing meet, there are never
// more inside than slots, none that was abandoned first, and no slot is lost.
func TestRaces(t *testing.T) {
	const slots = 3
	l := New(slots)
	var inside, over atomic.Int32
	var wg sync.WaitGroup
	for i := range 3000 {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(context.Background(), time.Duration(i%7)*10*time.Microsecond+time.Microsecond)
			defer cancel()
			ticket := l.Ticket()
			var abandoned atomic.Bool
			if i%3 == 0 {
				wg.Go(func() { abandoned.Store(ticket.Abandon()) })
			}
			err := ticket.Enter(ctx)
			if err != nil {
				return
			}
			if inside.Add(1) > slots {
				over.Add(1)
			}
			if abandoned.Load() {
				t.Error("entered although abandoned")
			}
			time.Sleep(time.Microsecond)
			inside.Add(-1)
			ticket.Release()
		})
	}
	wg.Wait()
	if n := over.Load(); n != 0 {
		t.Errorf("%d times more than %d inside", n, slots)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.free != slots || len(l.queue) != 0 {
		t.Errorf("%d slots free, %d waiting", l.free, len(l.queue))
	}
}

func TestNoBound(t *testing.T) {
	for _, n := range []int{0, -1} {
		l := New(n)
		if l != nil {
			t.Fatal(n)
		}
		if allocs := testing.AllocsPerRun(100, func() {
			ticket := l.Ticket()
			if ticket.Enter(context.Background()) != nil || ticket.Abandon() {
				t.Fatal("refused")
			}
			ticket.Release()
		}); allocs != 0 {
			t.Error(allocs, "allocations")
		}
		l.Close()
	}
}
