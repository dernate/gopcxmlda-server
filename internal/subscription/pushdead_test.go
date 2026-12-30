package subscription

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// deadReader has items of which one, "dead", cannot be read after Subscribe,
// until revive. All others say 1 to Subscribe and 2 from then on. It counts
// the reads that include the dead item.
type deadReader struct {
	// How the dead item fails: by itself (quick), by not answering until the
	// context is done (hangs), or not even then (stuck).
	how     string
	mu      sync.Mutex
	calls   int
	dead    int
	alive   bool
	release chan struct{} // ends the stuck calls
}

func (r *deadReader) Read(ctx context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	r.mu.Lock()
	r.calls++
	first, alive := r.calls == 1, r.alive
	out := make([]backend.Result[backend.ItemSample], len(items))
	has := false
	for i, it := range items {
		switch {
		case first:
			out[i].Value = at(1, 100)
		case it.Ref.ItemName != "dead":
			out[i].Value = at(2, 105)
		default:
			has = true
			out[i].Value = at(3, 110)
		}
	}
	if has {
		r.dead++
	}
	r.mu.Unlock()
	if !has || alive {
		return out, nil
	}
	switch r.how {
	case "quick":
		for i, it := range items {
			if it.Ref.ItemName == "dead" {
				out[i] = backend.Result[backend.ItemSample]{ResultID: xmlda.ErrFail}
			}
		}
		return out, nil
	case "hangs":
		<-ctx.Done()
		return nil, ctx.Err()
	default:
		<-r.release
		return nil, context.DeadlineExceeded
	}
}

func (r *deadReader) deadReads() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.dead
}

func (r *deadReader) revive() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.alive = true
}

type watchedDeadReader struct {
	*deadReader
	ch chan backend.ChangeEvent
}

func (r watchedDeadReader) WatchItems(context.Context, []backend.WatchRequest) (<-chan backend.ChangeEvent, error) {
	return r.ch, nil
}

// refreshValues adds to got the values one refresh reports, by item name.
func refreshValues(t *testing.T, m *Manager, h Handle, got map[string]string) {
	t.Helper()
	res, err := m.PolledRefresh(context.Background(), RefreshRequest{Handles: []Handle{h}})
	if err != nil {
		t.Fatalf("PolledRefresh: %v", err)
	}
	for _, sub := range res.Subscriptions {
		for _, it := range sub.Items {
			if it.HaveSample {
				got[it.Ref.ItemName] = fmt.Sprint(it.Sample.Value)
			} else {
				got[it.Ref.ItemName] = it.ResultID.Local
			}
		}
	}
}

// TestPush_ItemThatCannotBeRead: the reads of watched items are repeated while
// they are needed, but of an item that cannot be read no more often than if it
// were polled, and it does not keep the others from their values.
func TestPush_ItemThatCannotBeRead(t *testing.T) {
	const (
		rate    = 10 * time.Second // of the dead item; the others have 1 s
		timeout = 5 * time.Second
		hour    = time.Hour
	)
	// run subscribes the three items, waits an hour, and returns how many reads
	// after Subscribe's have included the dead item.
	run := func(t *testing.T, how string, watched bool) (reads int) {
		synctest.Test(t, func(t *testing.T) {
			dead := &deadReader{how: how, release: make(chan struct{})}
			var reader backend.Reader = dead
			ch := make(chan backend.ChangeEvent)
			if watched {
				reader = watchedDeadReader{dead, ch}
			}
			m := NewManager(backend.Backend{Reader: reader}, bubbleClock{}, nil, nil,
				Config{ReapInterval: 100 * hour, PollTimeout: timeout})
			defer shutdownManager(t, m)
			defer close(dead.release)

			var reqs []CreateItemRequest
			for _, name := range []string{"one", "dead", "two"} {
				req := CreateItemRequest{Ref: backend.ItemRef{ItemName: name}, ClientItemHandle: name,
					RequestedSamplingRate: time.Second}
				if name == "dead" {
					req.RequestedSamplingRate = rate
				}
				reqs = append(reqs, req)
			}
			res, err := m.Create(context.Background(), CreateRequest{Items: reqs, ReturnValuesOnReply: true})
			if err != nil {
				t.Fatalf("Create: %v", err)
			}
			h := res.Handle

			// The healthy ones have their value after the first read. If that
			// one hangs, they have it after their tests, as polled ones do:
			// three timeouts, when the dead item is in two of them.
			wait := time.Second + time.Millisecond
			if how != "quick" {
				wait += 3*timeout + time.Second
			} else if watched {
				wait = time.Millisecond
			}
			time.Sleep(wait)
			got := map[string]string{}
			refreshValues(t, m, h, got)
			want := fmt.Sprint(xmlda.NewFloat64(2))
			// A polled one reports the failure meanwhile, so that only the
			// watched items are looked at.
			if watched && (got["one"] != want || got["two"] != want) {
				t.Errorf("watched %v: after %v: %v, want %s of the healthy items", watched, wait, got, want)
			}

			// An hour, in which an event of a healthy item comes late every
			// two seconds: that asks for another read of the watched items.
			for end := time.Now().Add(hour - wait); time.Now().Before(end); time.Sleep(2 * time.Second) {
				if watched {
					ch <- backend.ChangeEvent{Ref: backend.ItemRef{ItemName: "one"}, Sample: at(9, 1)}
				}
			}
			synctest.Wait()
			reads = dead.deadReads()

			if how == "stuck" {
				return // the calls made so far never answer
			}
			dead.revive()
			time.Sleep(rate + timeout + time.Second)
			refreshValues(t, m, h, got)
			if want := fmt.Sprint(xmlda.NewFloat64(3)); got["dead"] != want {
				t.Errorf("revived: %v, want %s", got, want)
			}
			after := dead.deadReads()
			time.Sleep(10 * rate)
			switch more := dead.deadReads() - after; {
			case !watched && more == 0:
				t.Error("the polled item is not read any more")
			case watched && more != 0:
				t.Errorf("%d more reads of the revived item, which nothing asks for", more)
			}
			m.Cancel(h)
		})
		return reads
	}

	for _, how := range []string{"quick", "hangs", "stuck"} {
		t.Run(how, func(t *testing.T) {
			polled := run(t, how, false)
			watched := run(t, how, true)
			t.Logf("reads that include the dead item in an hour: polled %d, watched %d", polled, watched)
			if watched > polled+1 { // +1: the first is made at once
				t.Errorf("the watched item was read %d times, the polled one %d times", watched, polled)
			}
			if watched < polled/2 {
				t.Errorf("the watched item was read %d times, the polled one %d times: it is given up", watched, polled)
			}
		})
	}
}
