package subscription

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/internal/backendslots"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// firstHangs does not answer the reads that include hang until release is
// closed, whatever their context says.
type firstHangs struct {
	*fakeReader
	mu      sync.Mutex
	hang    bool
	release chan struct{}
}

func (r *firstHangs) Read(ctx context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	r.mu.Lock()
	hang := r.hang
	r.hang = false // only the first
	r.mu.Unlock()
	if hang {
		<-r.release
	}
	return r.fakeReader.Read(ctx, items)
}

// occupySlot takes the next slot of calls until release is called.
func occupySlot(calls *backendslots.Limiter) (release func()) {
	ticket := calls.Ticket()
	done := make(chan struct{})
	go func() {
		if ticket.Enter(context.Background()) == nil {
			<-done
			ticket.Release()
		}
	}()
	synctest.Wait()
	return sync.OnceFunc(func() { close(done) })
}

// itemStates returns, of the items of the only subscription of m, how many are
// suspects and how many are taken for dead, and their result codes.
func itemStates(m *Manager, handle Handle) (suspects, dead int, codes []xmlda.ErrorCode) {
	m.mu.RLock()
	s := m.subs[handle]
	m.mu.RUnlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, it := range s.items {
		if it.suspect {
			suspects++
		}
		if it.dead {
			dead++
		}
		it.mu.Lock()
		codes = append(codes, it.lastResultID)
		it.mu.Unlock()
	}
	return suspects, dead, codes
}

func twoItems(t *testing.T, m *Manager, r *fakeReader) Handle {
	t.Helper()
	var items []CreateItemRequest
	for _, name := range []string{"a", "b"} {
		ref := backend.ItemRef{ItemName: name}
		r.Set(ref, xmlda.NewInt32(1))
		items = append(items, CreateItemRequest{Ref: ref, ClientItemHandle: name, RequestedSamplingRate: time.Second})
	}
	res, err := m.Create(context.Background(), CreateRequest{Items: items})
	if err != nil || res.Handle == "" {
		t.Fatal(res, err)
	}
	return res.Handle
}

// TestBackendSlots_PollNotMade: a poll that gets no slot in time reports
// E_TIMEDOUT like one that hung, but nothing was learned about its items.
func TestBackendSlots_PollNotMade(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newFakeReader()
		calls := backendslots.New(1)
		m := NewManager(backend.Backend{Reader: r}, bubbleClock{}, nil, nil, Config{ReapInterval: time.Hour, BackendTimeout: time.Second, Calls: calls})
		defer shutdownManager(t, m)
		handle := twoItems(t, m, r)
		release := occupySlot(calls)
		before := r.ReadCount()
		time.Sleep(10 * time.Second)
		suspects, dead, codes := itemStates(m, handle)
		if suspects != 0 || dead != 0 {
			t.Errorf("%d suspects, %d dead", suspects, dead)
		}
		if codes[0] != xmlda.ErrTimedOut || codes[1] != xmlda.ErrTimedOut {
			t.Errorf("codes %v", codes)
		}
		m.mu.RLock()
		running, stuck := m.subs[handle].callGate.counts()
		m.mu.RUnlock()
		if running > 1 || stuck != 0 {
			t.Errorf("%d calls counted, %d as stuck", running, stuck)
		}
		if n := r.ReadCount() - before; n != 0 {
			t.Errorf("%d reads entered the backend without a slot", n)
		}
		release()
		synctest.Wait()
		// The one that may still be waiting, not the many given up before.
		if n := r.ReadCount() - before; n > 1 {
			t.Errorf("%d reads were made after having been given up", n-1)
		}
		time.Sleep(2 * time.Second)
		if _, _, codes := itemStates(m, handle); !codes[0].IsZero() || !codes[1].IsZero() || r.ReadCount() == before {
			t.Errorf("not good again: %v after %d reads", codes, r.ReadCount()-before)
		}
	})
}

// TestBackendSlots_TestOfSuspectsNotMade: suspects whose test gets no slot
// stay suspects, and none is taken for dead for it.
func TestBackendSlots_TestOfSuspectsNotMade(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := &firstHangs{fakeReader: newFakeReader(), release: make(chan struct{})}
		calls := backendslots.New(1)
		m := NewManager(backend.Backend{Reader: r}, bubbleClock{}, nil, nil, Config{ReapInterval: time.Hour, BackendTimeout: time.Second, Calls: calls})
		defer shutdownManager(t, m)
		handle := twoItems(t, m, r.fakeReader)
		r.mu.Lock()
		r.hang = true // the next poll hangs, and keeps the only slot
		r.mu.Unlock()
		before := r.ReadCount()
		time.Sleep(20 * time.Second) // it is given up; the tests get no slot
		suspects, dead, _ := itemStates(m, handle)
		if suspects != 2 || dead != 0 {
			t.Errorf("%d suspects, %d dead, want 2 and 0", suspects, dead)
		}
		if n := r.ReadCount() - before; n != 0 {
			t.Errorf("%d reads entered the backend while the first was inside", n)
		}
		close(r.release)
		time.Sleep(10 * time.Second)
		if suspects, dead, codes := itemStates(m, handle); suspects != 0 || dead != 0 || !codes[0].IsZero() || !codes[1].IsZero() {
			t.Errorf("%d suspects, %d dead, codes %v after the call returned", suspects, dead, codes)
		}
	})
}
