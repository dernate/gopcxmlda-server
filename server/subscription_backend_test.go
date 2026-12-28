package server

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// hangGate makes a backend method hang without ever consulting its
// context — a blocking device library, the case Config.BackendTimeout
// exists for.
type hangGate struct {
	mu      sync.Mutex
	hang    bool
	release chan struct{}
	stuck   int
}

func newHangGate(t *testing.T) *hangGate {
	g := &hangGate{release: make(chan struct{})}
	t.Cleanup(func() { close(g.release) })
	return g
}

func (g *hangGate) Set(hang bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.hang = hang
}

func (g *hangGate) Stuck() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.stuck
}

func (g *hangGate) pass() {
	g.mu.Lock()
	hang := g.hang
	if hang {
		g.stuck++
	}
	g.mu.Unlock()
	if hang {
		<-g.release
	}
}

type hangingReader struct {
	*testReader
	read *hangGate
}

func (r *hangingReader) Read(ctx context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	r.read.pass()
	return r.testReader.Read(ctx, items)
}

type hangingReviser struct {
	*hangingReader
	revise *hangGate
}

func (r *hangingReviser) ReviseSamplingRates(_ context.Context, reqs []backend.RateRequest) ([]time.Duration, error) {
	r.revise.pass()
	return make([]time.Duration, len(reqs)), nil
}

type hangingWatcher struct {
	*hangingReader
	watch *hangGate
}

func (r *hangingWatcher) WatchItems(ctx context.Context, _ []backend.WatchRequest) (<-chan backend.ChangeEvent, error) {
	r.watch.pass()
	ch := make(chan backend.ChangeEvent)
	go func() { <-ctx.Done(); close(ch) }()
	return ch, nil
}

const shortBackendTimeout = 200 * time.Millisecond

// prompt fails the test if f takes much longer than shortBackendTimeout.
func prompt(t *testing.T, what string, f func() *http.Response) *http.Response {
	t.Helper()
	done := make(chan *http.Response, 1)
	go func() { done <- f() }()
	select {
	case resp := <-done:
		return resp
	case <-time.After(shortBackendTimeout + 3*time.Second):
		t.Fatalf("%s is still waiting for a stuck backend %v after BackendTimeout", what, 3*time.Second)
		return nil
	}
}

// TestHandleSubscribe_HangingBackendIsBounded: Config.BackendTimeout
// promises to bound "one backend.Backend call … enforced rather than
// merely requested". Subscribe's three backend calls were made directly on
// the handler goroutine and ignored it, so a stuck device pinned one
// MaxConcurrentRequests slot per Subscribe, for good.
func TestHandleSubscribe_HangingBackendIsBounded(t *testing.T) {
	cfg := Config{BackendTimeout: shortBackendTimeout, ReapInterval: time.Hour, MaxConcurrentRequests: 2}

	t.Run("Read", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			g := newHangGate(t)
			r := &hangingReader{testReader: newTestReader(), read: g}
			r.Set(backend.ItemRef{ItemName: "Item1"}, xmlda.NewInt32(1))
			h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r}, cfg, bubbleClock{})
			g.Set(true)
			for range 3 { // more than MaxConcurrentRequests: the slots must come back
				f := decodeFault(t, prompt(t, "Subscribe", func() *http.Response {
					return doPostSOAP(h, subscribeRequestBody("Item1", "c", true))
				}))
				if f == nil || f.Code.Local != xmlda.ErrTimedOut.Local {
					t.Fatalf("got fault %+v, want E_TIMEDOUT (§3.5.2)", f)
				}
			}
			if n := h.subs.Count(); n != 0 {
				t.Errorf("%d subscriptions exist after failed Subscribes, want 0", n)
			}
			g.Set(false)
			sub := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, subscribeRequestBody("Item1", "c", true)))
			if sub.ServerSubHandle == "" {
				t.Error("Subscribe still fails after the backend recovered")
			}
		})
	})

	t.Run("ReviseSamplingRates", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			g := newHangGate(t)
			r := &hangingReviser{&hangingReader{testReader: newTestReader(), read: newHangGate(t)}, g}
			r.Set(backend.ItemRef{ItemName: "Item1"}, xmlda.NewInt32(1))
			h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r}, cfg, bubbleClock{})
			g.Set(true)
			sub := decodeResponse[wire.SubscribeResponse](t, prompt(t, "Subscribe", func() *http.Response {
				return doPostSOAP(h, subscribeRequestBody("Item1", "c", true))
			}))
			if sub.ServerSubHandle == "" {
				t.Error("no subscription; a backend that cannot answer the rate question should get the requested rate")
			}
		})
	})

	t.Run("WatchItems", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			g := newHangGate(t)
			r := &hangingWatcher{&hangingReader{testReader: newTestReader(), read: newHangGate(t)}, g}
			ref := backend.ItemRef{ItemName: "Item1"}
			r.Set(ref, xmlda.NewInt32(1))
			cfg := cfg
			cfg.DefaultSamplingRate = 20 * time.Millisecond
			h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r}, cfg, bubbleClock{})
			g.Set(true)
			sub := decodeResponse[wire.SubscribeResponse](t, prompt(t, "Subscribe", func() *http.Response {
				return doPostSOAP(h, subscribeRequestBody("Item1", "c", true))
			}))
			r.Set(ref, xmlda.NewInt32(2))
			waitForRefresh(t, h, sub.ServerSubHandle, "the polling fallback to deliver the change", func(iv wire.ItemValue) bool {
				return iv.Value != nil
			})
		})
	})
}

// waitForRefresh polls handle until a reported item satisfies ok.
func waitForRefresh(t *testing.T, h *Handler, handle, what string, ok func(wire.ItemValue) bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, got := refresh(t, h, handle, false); len(got.RItemList) == 1 {
			for _, iv := range got.RItemList[0].Items {
				if ok(iv) {
					return
				}
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// TestHandlePolledRefresh_StuckPollsDoNotStarveOthers: reads that never
// return used to keep their MaxConcurrentPolls slot, so as many stuck
// reads as there are slots ended polling for every subscription — even
// after the backend answered new calls again.
func TestHandlePolledRefresh_StuckPollsDoNotStarveOthers(t *testing.T) {
	synctest.Test(t, testHandlePolledRefresh_StuckPollsDoNotStarveOthers)
}

func testHandlePolledRefresh_StuckPollsDoNotStarveOthers(t *testing.T) {
	g := newHangGate(t)
	r := &hangingReader{testReader: newTestReader(), read: g}
	ref := backend.ItemRef{ItemName: "Item1"}
	r.Set(ref, xmlda.NewInt32(1))
	h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r}, Config{
		BackendTimeout: shortBackendTimeout, ReapInterval: time.Hour,
		DefaultSamplingRate: 20 * time.Millisecond, MaxConcurrentPolls: 2,
	}, bubbleClock{})
	handles := make([]string, 5)
	for i := range handles {
		handles[i] = decodeResponse[wire.SubscribeResponse](t,
			postSOAP(t, h, subscribeRequestBody("Item1", "c", true))).ServerSubHandle
	}

	g.Set(true)
	for _, handle := range handles {
		waitForRefresh(t, h, handle, "the stuck read to be reported", func(iv wire.ItemValue) bool {
			return iv.ResultID == xmlda.ErrTimedOut && iv.Value == nil
		})
	}
	// 50 periods of a permanently stuck device must not add a stuck
	// goroutine per period.
	time.Sleep(time.Second)
	if n := g.Stuck(); n > 4*len(handles) {
		t.Errorf("%d reads are stuck for %d subscriptions; abandoned calls are not limited", n, len(handles))
	}

	// The device answers again — but the stuck reads never return.
	g.Set(false)
	r.Set(ref, xmlda.NewInt32(2))
	for _, handle := range handles {
		waitForRefresh(t, h, handle, "polling to resume", func(iv wire.ItemValue) bool {
			return iv.ResultID.IsZero() && iv.Value != nil
		})
	}
}
