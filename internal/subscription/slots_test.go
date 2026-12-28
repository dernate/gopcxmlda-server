package subscription

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// slowDevice takes work for every read. If serial, it does one at a time
// and the others wait inside it. Reads that include a dead item ignore
// their context and never return until release is closed, or, if honours,
// return when their context ends.
type slowDevice struct {
	serial  bool
	honours bool
	line    chan struct{} // holds the read being served; no Mutex, which synctest does not know
	release chan struct{}

	mu            sync.Mutex
	work          time.Duration
	dead          map[string]bool
	running       map[context.Context]bool
	most          int // of those running at once and not past their deadline
	reads, hanged int
}

func newSlowDevice(serial bool) *slowDevice {
	return &slowDevice{serial: serial, dead: map[string]bool{}, running: map[context.Context]bool{},
		release: make(chan struct{}), line: make(chan struct{}, 1)}
}

func (r *slowDevice) set(work time.Duration, dead ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.work, r.most = work, 0
	for _, d := range dead {
		r.dead[d] = true
	}
}

func (r *slowDevice) stats() (most, reads, hanged int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.most, r.reads, r.hanged
}

func (r *slowDevice) Read(ctx context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	r.mu.Lock()
	// Not counted by the reads themselves as they time out: the caller can
	// be the first to notice, and start another one.
	r.running[ctx] = true
	inTime := 0
	for c := range r.running {
		if c.Err() == nil {
			inTime++
		}
	}
	r.most = max(r.most, inTime)
	work, hang := r.work, false
	for _, it := range items {
		hang = hang || r.dead[it.Ref.ItemName]
	}
	r.mu.Unlock()
	leave := func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		delete(r.running, ctx)
		r.reads++
		if hang {
			r.hanged++
		}
	}
	if hang {
		<-ctx.Done()
		leave()
		if r.honours {
			return nil, ctx.Err()
		}
		<-r.release
		return nil, errors.New("too late")
	}
	if r.serial {
		r.line <- struct{}{}
	}
	time.Sleep(work)
	if r.serial {
		<-r.line
	}
	leave()
	out := make([]backend.Result[backend.ItemSample], len(items))
	for i := range out {
		out[i].Value = backend.ItemSample{Value: xmlda.NewInt32(1), Quality: xmlda.NewGoodQuality(), Timestamp: time.Now()}
	}
	return out, nil
}

func newSlowManager(t *testing.T, r *slowDevice, timeout time.Duration, polls int) *Manager {
	t.Helper()
	m := NewManager(backend.Backend{Reader: r}, bubbleClock{}, nil, nil, Config{
		ReapInterval: time.Hour, BackendTimeout: timeout, MaxConcurrentPolls: polls,
	})
	t.Cleanup(func() {
		m.BeginShutdown()
		close(r.release)
		shutdownManager(t, m)
	})
	return m
}

// failing counts the items of the subscriptions that report an error.
func failing(t *testing.T, m *Manager, handles ...Handle) int {
	t.Helper()
	n := 0
	for _, h := range handles {
		for _, code := range conditions(t, m, h) {
			if !code.IsZero() {
				n++
			}
		}
	}
	return n
}

// TestSlots_BoundTheReadsInTime: MaxConcurrentPolls is what the operator
// promises the device. One item that hangs somewhere used to lift it
// altogether. Slots are lent while calls are stuck, but only as many again
// as there are, and tests of suspects have the same number once more.
func TestSlots_BoundTheReadsInTime(t *testing.T) {
	const polls, timeout = 4, 400 * time.Millisecond
	for _, tc := range []struct{ dead, most int }{{0, polls}, {1, 3 * polls}, {30, 3 * polls}} {
		t.Run(fmt.Sprintf("dead=%d", tc.dead), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newSlowDevice(false)
				m := newSlowManager(t, r, timeout, polls)
				for i := range 60 {
					subscribe(t, m, item(fmt.Sprint("ok", i), time.Second))
				}
				var dead []string
				for i := range tc.dead {
					dead = append(dead, fmt.Sprint("dead", i))
					subscribe(t, m, item(dead[i], 200*time.Millisecond))
				}
				r.set(timeout/2, dead...)
				_, before, _ := r.stats()
				time.Sleep(12 * timeout)
				most, reads, hanged := r.stats()
				t.Logf("%d reads, %d of them hung, at most %d at once", reads-before, hanged, most)
				if most > tc.most {
					t.Errorf("%d reads were running at once, want at most %d", most, tc.most)
				}
				if most < polls || (hanged > 0) != (tc.dead > 0) {
					t.Errorf("the test did not load the device: most %d, hung %d", most, hanged)
				}
			})
		})
	}
}

// TestSlots_SerialDevice: a device that answers one read at a time keeps
// up with 60 subscriptions as long as they queue here. If they queue
// inside it instead, every one of them runs into its own timeout, for good.
//
// The time is that of synctest, which passes only while everything waits. With
// the real clock, a machine that did not run the test for a second made the
// read then in the device run into its timeout, and the engine was right to
// report its items as failing until it had read them again.
func TestSlots_SerialDevice(t *testing.T) {
	const timeout = time.Second
	for _, dead := range []bool{false, true} {
		t.Run(fmt.Sprintf("dead=%v", dead), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newSlowDevice(true)
				m := newSlowManager(t, r, timeout, 4)
				if dead {
					subscribe(t, m, item("dead", 100*time.Millisecond))
					r.set(0, "dead")
					eventually(t, 5*time.Second, "the dead item to hang", func() bool { _, _, n := r.stats(); return n > 0 })
				}
				var healthy []Handle
				for i := range 60 {
					healthy = append(healthy, subscribe(t, m, item(fmt.Sprint("ok", i), 5*time.Second)))
				}
				r.set(40 * time.Millisecond)
				_, before, _ := r.stats()
				for look := range 24 {
					time.Sleep(500 * time.Millisecond)
					if n := failing(t, m, healthy...); n > 0 {
						t.Errorf("look %d: %d healthy items are reported as failing", look, n)
					}
				}
				if _, reads, _ := r.stats(); reads-before < len(healthy) {
					t.Errorf("the test did not load the device: %d reads in 12 s", reads-before)
				}
			})
		})
	}
}
