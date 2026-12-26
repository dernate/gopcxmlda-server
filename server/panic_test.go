package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// panicBackend implements every interface of package backend and panics
// in the one method named by panicIn.
type panicBackend struct {
	panicIn atomic.Value // string
	reads   atomic.Int32
}

func newPanicBackend(method string) *panicBackend {
	b := &panicBackend{}
	b.panicIn.Store(method)
	return b
}

func (b *panicBackend) enter(method string) {
	if b.panicIn.Load() == method {
		panic("simulated panic in " + method)
	}
}

func (b *panicBackend) GetStatus(context.Context, string) (backend.ServerStatus, error) {
	b.enter("GetStatus")
	return backend.ServerStatus{State: xmlda.ServerStateRunning, StartTime: testEpoch,
		ProductVersion: "1", SupportedLocaleIDs: []string{"en-US"}}, nil
}

func (b *panicBackend) Read(ctx context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	b.reads.Add(1)
	b.enter("Read")
	return successCodeReader{}.Read(ctx, items)
}

func (b *panicBackend) Write(ctx context.Context, items []backend.WriteRequestItem) ([]backend.Result[backend.WriteOutcome], error) {
	b.enter("Write")
	return echoWriter{}.Write(ctx, items)
}

func (b *panicBackend) Browse(context.Context, backend.BrowseRequest) (backend.BrowseResult, error) {
	b.enter("Browse")
	return backend.BrowseResult{}, nil
}

func (b *panicBackend) GetProperties(ctx context.Context, reqs []backend.PropertyRequest) ([]backend.Result[[]backend.Property], error) {
	b.enter("GetProperties")
	return emptyProperties{}.GetProperties(ctx, reqs)
}

func (b *panicBackend) ReviseSamplingRates(_ context.Context, reqs []backend.RateRequest) ([]time.Duration, error) {
	b.enter("ReviseSamplingRates")
	return make([]time.Duration, len(reqs)), nil
}

// watchingPanicBackend adds the optional push capability.
type watchingPanicBackend struct{ *panicBackend }

func (b watchingPanicBackend) WatchItems(ctx context.Context, _ []backend.WatchRequest) (<-chan backend.ChangeEvent, error) {
	b.enter("WatchItems")
	ch := make(chan backend.ChangeEvent)
	go func() { <-ctx.Done(); close(ch) }()
	return ch, nil
}

func (b *panicBackend) backend(r backend.Reader) backend.Backend {
	return backend.Backend{Status: b, Reader: r, Writer: b, Browser: b, Properties: b}
}

// TestBackendPanic_EveryMethodIsContained panics in each method of each
// backend interface, on every path that reaches it, under every
// combination of the two settings that decide which goroutine the call
// runs on. An uncontained panic does not fail this test, it kills the
// test binary — which is what it did to a server.
func TestBackendPanic_EveryMethodIsContained(t *testing.T) {
	sub := subscribeRequestBody("A", "h", true)
	cases := []struct{ method, op, body string }{
		{"GetStatus", "GetStatus", getStatusRequestBody("c")},
		{"GetStatus", "GetStatus with locale", opElement("GetStatus", `LocaleID="en-US"`, "")},
		{"GetStatus", "Read", readRequestBody([]string{"A"})},
		{"GetStatus", "Write", writeRequestBody("A", "int", "1", false)},
		{"GetStatus", "Browse", browseRequestBody()},
		{"GetStatus", "GetProperties", getPropertiesRequestBody("A")},
		{"GetStatus", "Subscribe", sub},
		{"GetStatus", "PolledRefresh", polledRefreshRequestBody("x", "", 0, true)},
		{"GetStatus", "Cancel", subscriptionCancelRequestBody("x")},
		{"Read", "Read", readRequestBody([]string{"A"})},
		{"Read", "Subscribe", sub},
		{"Write", "Write", writeRequestBody("A", "int", "1", false)},
		{"Browse", "Browse", browseRequestBody()},
		{"GetProperties", "GetProperties", getPropertiesRequestBody("A")},
		{"ReviseSamplingRates", "Subscribe", sub},
	}
	configs := map[string]Config{
		"default":            {},
		"no status cache":    {StatusCacheTTL: -1},
		"no backend timeout": {BackendTimeout: -1},
		"neither":            {StatusCacheTTL: -1, BackendTimeout: -1},
	}
	for cfgName, cfg := range configs {
		for _, tc := range cases {
			t.Run(cfgName+"/"+tc.method+" during "+tc.op, func(t *testing.T) {
				b := newPanicBackend(tc.method)
				log := &recordingLogger{}
				h, err := New(Deps{Backend: b.backend(b), Logger: log}, cfg)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = h.Shutdown(context.Background()) }()

				f := decodeFault(t, postSOAP(t, h, tc.body))
				if f == nil || f.Code.Local != "E_FAIL" {
					t.Fatalf("got %+v, want an E_FAIL fault", f)
				}
				if strings.Contains(f.Text, "simulated") {
					t.Error("the panic value reached the client")
				}
				if lines := strings.Join(log.Lines(), "\n"); !strings.Contains(lines, "ERROR") ||
					!strings.Contains(lines, "simulated panic in "+tc.method) {
					t.Errorf("the panic was not logged: %v", log.Lines())
				}
				// No lock and no slot may stay behind: once the backend is
				// healthy, so is the server.
				b.panicIn.Store("")
				if resp := postSOAP(t, h, readRequestBody([]string{"A"})); resp.StatusCode != http.StatusOK {
					t.Errorf("after the panic: status %d, want 200", resp.StatusCode)
				}
				if s := h.Stats(); s.InFlightRequests != 0 || s.InFlightPolledRefresh != 0 {
					t.Errorf("slots still held: %+v", s)
				}
			})
		}
	}
}

// TestBackendPanic_InBackgroundCallsIsContained covers the two calls that
// run outside any request: the push registration and the periodic poll.
func TestBackendPanic_InBackgroundCallsIsContained(t *testing.T) {
	t.Run("WatchItems", func(t *testing.T) {
		b := newPanicBackend("WatchItems")
		h := newTestHandler(t, b.backend(watchingPanicBackend{b}), Config{PollTimeout: 50 * time.Millisecond}, nil)
		if resp := postSOAP(t, h, subscribeRequestBody("A", "h", true)); resp.StatusCode != http.StatusOK {
			t.Fatalf("status %d, want 200: the subscription falls back to polling", resp.StatusCode)
		}
	})
	t.Run("poll Read", func(t *testing.T) {
		b := newPanicBackend("")
		h := newTestHandler(t, b.backend(b), Config{DefaultSamplingRate: 5 * time.Millisecond}, nil)
		if resp := postSOAP(t, h, subscribeRequestBody("A", "h", true)); resp.StatusCode != http.StatusOK {
			t.Fatalf("Subscribe: status %d", resp.StatusCode)
		}
		b.panicIn.Store("Read")
		n := b.reads.Load()
		deadline := time.Now().Add(5 * time.Second)
		for b.reads.Load() <= n {
			if time.Now().After(deadline) {
				t.Fatal("no poll ran")
			}
			time.Sleep(time.Millisecond)
		}
		b.panicIn.Store("")
		if resp := postSOAP(t, h, readRequestBody([]string{"A"})); resp.StatusCode != http.StatusOK {
			t.Errorf("after the panic: status %d, want 200", resp.StatusCode)
		}
	})
}

// TestStatusPanic_EveryWaiterIsAnswered: requests arriving while a status
// fetch is in flight wait for the cache lock; a panic in that fetch must
// release it, or they would all hang until their own timeout.
func TestStatusPanic_EveryWaiterIsAnswered(t *testing.T) {
	b := newPanicBackend("GetStatus")
	h := newTestHandler(t, b.backend(b), Config{}, nil)
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if resp := doPostSOAP(h, readRequestBody([]string{"A"})); resp.StatusCode != http.StatusInternalServerError {
				t.Errorf("status %d, want a fault", resp.StatusCode)
			}
		})
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("requests still hang behind the panicked status fetch")
	}
}

// slowPanicStatus panics only after the request that triggered the fetch
// has given up on it.
type slowPanicStatus struct{ entered, release chan struct{} }

func (s slowPanicStatus) GetStatus(context.Context, string) (backend.ServerStatus, error) {
	close(s.entered)
	<-s.release
	panic("simulated late panic")
}

// TestStatusPanic_WithNobodyWaitingIsStillLogged: by then no request is
// left whose recover could report it.
func TestStatusPanic_WithNobodyWaitingIsStillLogged(t *testing.T) {
	st := slowPanicStatus{entered: make(chan struct{}), release: make(chan struct{})}
	log := &recordingLogger{}
	h, err := New(Deps{Backend: backend.Backend{Status: st, Reader: successCodeReader{}}, Logger: log}, Config{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Shutdown(context.Background()) }()

	ctx, cancel := context.WithCancel(context.Background())
	go func() { <-st.entered; cancel() }()
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/", strings.NewReader(readRequestBody([]string{"A"})))
	h.ServeHTTP(httptest.NewRecorder(), req)
	close(st.release)

	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(strings.Join(log.Lines(), "\n"), "simulated late panic") {
		if time.Now().After(deadline) {
			t.Fatalf("the panic was never logged: %v", log.Lines())
		}
		time.Sleep(time.Millisecond)
	}
}
