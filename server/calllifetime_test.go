package server

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/internal/wire"
)

// stuckAfterSubscribe answers Subscribe's Read; those of polling wait for
// their context.
type stuckAfterSubscribe struct {
	calledBackend
	reads, inBackend *atomic.Int64
}

func (s stuckAfterSubscribe) Read(ctx context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	if s.reads.Add(1) > 1 {
		s.inBackend.Add(1)
		defer s.inBackend.Add(-1)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return s.calledBackend.Read(ctx, items)
}

func TestPoll_TheContextOfAReadEndsAfterPollTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		be := stuckAfterSubscribe{calledBackend{&atomic.Int64{}}, &atomic.Int64{}, &atomic.Int64{}}
		h := newTestHandler(t, backend.Backend{Status: be, Reader: be},
			Config{PollTimeout: 5 * time.Second, DefaultSamplingRate: time.Minute, ReapInterval: 24 * time.Hour}, bubbleClock{})
		_ = doPostSOAP(h, subscribeRequestBody("A", "h", true)).Body.Close()
		time.Sleep(time.Minute + 4*time.Second)
		synctest.Wait()
		if n := be.inBackend.Load(); n != 1 {
			t.Errorf("%d polls in the backend before PollTimeout, want 1", n)
		}
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if n := be.inBackend.Load(); n != 0 {
			t.Errorf("%d polls left behind after PollTimeout, want none", n)
		}
		_ = h.Shutdown(context.Background())
	})
}

// watchKeeper pushes nothing and keeps the context of its watch.
type watchKeeper struct {
	calledBackend
	got  *atomic.Pointer[context.Context]
	done chan struct{} // closing it ends the watch from the backend's side
}

func (w watchKeeper) WatchItems(ctx context.Context, _ []backend.WatchRequest) (<-chan backend.ChangeEvent, error) {
	w.got.Store(&ctx)
	ch := make(chan backend.ChangeEvent)
	go func() {
		select {
		case <-ctx.Done():
		case <-w.done:
		}
		close(ch)
	}()
	return ch, nil
}

func TestWatch_ItsContextLivesAsLongAsTheWatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		be := watchKeeper{calledBackend{&atomic.Int64{}}, &atomic.Pointer[context.Context]{}, nil}
		h := newTestHandler(t, backend.Backend{Status: be, Reader: be},
			Config{PollTimeout: 5 * time.Second, ReapInterval: 24 * time.Hour}, bubbleClock{})
		resp := doPostSOAP(h, subscribeRequestBody("A", "h", true))
		handle := decodeResponse[wire.SubscribeResponse](t, resp).ServerSubHandle
		time.Sleep(time.Hour) // long after the request and every timeout
		synctest.Wait()
		ctx := be.got.Load()
		if ctx == nil {
			t.Fatal("WatchItems was not called")
		}
		if err := (*ctx).Err(); err != nil {
			t.Fatalf("the context of a watch that goes on is done: %v", err)
		}
		_ = doPostSOAP(h, subscriptionCancelRequestBody(handle)).Body.Close()
		synctest.Wait()
		if (*ctx).Err() == nil {
			t.Error("the subscription is cancelled; the context of its watch lives on")
		}
		_ = h.Shutdown(context.Background())
	})
}

// TestWatch_ItsContextEndsWithAClosedChannel: the subscription goes on, polled;
// the watch is over.
func TestWatch_ItsContextEndsWithAClosedChannel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		be := watchKeeper{calledBackend{&atomic.Int64{}}, &atomic.Pointer[context.Context]{}, make(chan struct{})}
		h := newTestHandler(t, backend.Backend{Status: be, Reader: be},
			Config{ReapInterval: 24 * time.Hour}, bubbleClock{})
		_ = doPostSOAP(h, subscribeRequestBody("A", "h", true)).Body.Close()
		synctest.Wait()
		ctx := be.got.Load()
		if ctx == nil || (*ctx).Err() != nil {
			t.Fatal("there is no watch that goes on")
		}
		close(be.done)
		synctest.Wait()
		if (*ctx).Err() == nil {
			t.Error("the backend closed the channel; the context of its watch lives on")
		}
		if n := h.subs.Count(); n != 1 {
			t.Errorf("%d subscriptions, want 1", n)
		}
		_ = h.Shutdown(context.Background())
	})
}
