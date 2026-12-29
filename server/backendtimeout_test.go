package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// deafBackend answers nothing before release is closed, whatever its context
// says. Its status it answers at once unless deafStatus.
type deafBackend struct {
	release    chan struct{}
	deafStatus bool
}

func (d deafBackend) GetStatus(context.Context) (backend.ServerStatus, error) {
	if d.deafStatus {
		<-d.release
	}
	return backend.ServerStatus{State: xmlda.ServerStateRunning, StartTime: testEpoch}, nil
}
func (d deafBackend) Read(context.Context, []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	<-d.release
	return nil, nil
}
func (d deafBackend) Write(context.Context, []backend.WriteRequestItem) ([]backend.Result[backend.WriteOutcome], error) {
	<-d.release
	return nil, nil
}
func (d deafBackend) Browse(context.Context, backend.BrowseRequest) (backend.BrowseResult, error) {
	<-d.release
	return backend.BrowseResult{}, nil
}
func (d deafBackend) GetProperties(context.Context, []backend.PropertyRequest) ([]backend.Result[[]backend.Property], error) {
	<-d.release
	return nil, nil
}

// TestBackendTimeout_WhatEndsTheWaiting pins what Config.BackendTimeout
// bounds for the calls a request makes: the server stops waiting at
// BackendTimeout or at the end of the request, whichever comes first. A
// negative value waits for the call, except where the server does not wait
// beyond the request anyway.
func TestBackendTimeout_WhatEndsTheWaiting(t *testing.T) {
	const second = time.Second
	ops := map[string]struct {
		body       string
		deafStatus bool
		// atRequestEnd: given up at the end of the request with a negative
		// BackendTimeout, too.
		atRequestEnd bool
		noCache      bool // Config.StatusCacheTTL < 0
	}{
		"Read":          {body: opElement("Read", "", `<ItemList><Items ItemName="A"/></ItemList>`)},
		"Write":         {body: opElement("Write", "", `<ItemList>`+writeItem("A", intValue)+`</ItemList>`)},
		"Browse":        {body: opElement("Browse", "", "")},
		"GetProperties": {body: opElement("GetProperties", "", `<ItemIDs ItemName="A"/>`)},
		"GetStatus":     {body: getStatusRequestBody("c"), deafStatus: true},
		"Subscribe":     {body: subscribeRequestBody("A", "c", true), atRequestEnd: true},
		// The state that every operation but GetStatus asks for first is
		// fetched apart from the request, which stops waiting for it.
		"the server state": {body: opElement("Read", "", `<ItemList><Items ItemName="A"/></ItemList>`), deafStatus: true, atRequestEnd: true},
		// Not cached, it is a call of the request like the others: nothing
		// ends the waiting if BackendTimeout is negative.
		"the server state, not cached": {body: opElement("Read", "", `<ItemList><Items ItemName="A"/></ItemList>`), deafStatus: true, noCache: true},
	}
	for name, op := range ops {
		for limits, tc := range map[string]struct {
			request, call time.Duration
			want          time.Duration // 0: waits for the call
		}{
			"BackendTimeout first":   {request: 30 * second, call: 10 * second, want: 10 * second},
			"the request ends first": {request: 30 * second, call: 35 * second, want: 30 * second},
			"negative":               {request: 30 * second, call: -1},
		} {
			t.Run(name+"/"+limits, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					d := deafBackend{release: make(chan struct{}), deafStatus: op.deafStatus}
					cfg := Config{RequestTimeout: tc.request, BackendTimeout: tc.call, ReapInterval: time.Hour}
					if op.noCache {
						cfg.StatusCacheTTL = -1
					}
					h := newTestHandler(t, backend.Backend{Status: d, Reader: d, Writer: d, Browser: d, Properties: d},
						cfg, bubbleClock{})
					want := tc.want
					if want == 0 && op.atRequestEnd {
						want = tc.request
					}
					answered := make(chan time.Duration, 1)
					start := time.Now()
					go func() {
						resp := doPostSOAP(h, op.body)
						_ = resp.Body.Close()
						answered <- time.Since(start)
					}()
					time.Sleep(time.Hour)
					synctest.Wait()
					select {
					case got := <-answered:
						if want == 0 || got != want {
							t.Errorf("answered after %v, want %v (0: not before the call returns)", got, want)
						}
						close(d.release)
					default:
						if want != 0 {
							t.Errorf("no answer after an hour, want one after %v", want)
						}
						close(d.release)
						<-answered
					}
					synctest.Wait()
					_ = h.Shutdown(context.Background())
				})
			})
		}
	}
}

// stuckStatus never looks at its context and counts the calls of GetStatus.
type stuckStatus struct {
	deafBackend
	calls *atomic.Int64
}

func (s stuckStatus) GetStatus(ctx context.Context) (backend.ServerStatus, error) {
	s.calls.Add(1)
	return s.deafBackend.GetStatus(ctx)
}

// TestBackendTimeout_AbandonedStatusFetchesPileUp pins a known behaviour: the
// fetch of the state gives a GetStatus that ignores its context up after
// BackendTimeout, and the next request starts another, without limit. With a
// negative BackendTimeout the one fetch is never given up.
func TestBackendTimeout_AbandonedStatusFetchesPileUp(t *testing.T) {
	const requests = 5
	for name, tc := range map[string]struct {
		call  time.Duration
		stuck int64
	}{
		"BackendTimeout":          {10 * time.Second, requests},
		"negative BackendTimeout": {-1, 1},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				d := stuckStatus{deafBackend{release: make(chan struct{}), deafStatus: true}, &atomic.Int64{}}
				h := newTestHandler(t, backend.Backend{Status: d, Reader: d},
					Config{RequestTimeout: 30 * time.Second, BackendTimeout: tc.call, ReapInterval: time.Hour}, bubbleClock{})
				for range requests {
					// Not GetStatus, which calls GetStatus itself, not by way of
					// the fetch.
					resp := doPostSOAP(h, opElement("Read", "", `<ItemList><Items ItemName="A"/></ItemList>`))
					_ = resp.Body.Close()
				}
				synctest.Wait()
				if n := d.calls.Load(); n != tc.stuck {
					t.Errorf("%d calls of GetStatus stuck after %d requests, want %d", n, requests, tc.stuck)
				}
				close(d.release)
				synctest.Wait()
				_ = h.Shutdown(context.Background())
			})
		})
	}
}

// ctxBackend blocks the calls of the named method, and counts those, until
// their context is done. Reads of a Write without return values do not exist.
type ctxBackend struct {
	calledBackend
	method    string
	inBackend *atomic.Int64
}

func (c ctxBackend) wait(ctx context.Context, method string) {
	if c.method != method {
		return
	}
	c.inBackend.Add(1)
	<-ctx.Done()
	c.inBackend.Add(-1)
}

func (c ctxBackend) GetStatus(ctx context.Context) (backend.ServerStatus, error) {
	c.wait(ctx, "GetStatus")
	return c.calledBackend.GetStatus(ctx)
}

func (c ctxBackend) Read(ctx context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	c.wait(ctx, "Read")
	return c.calledBackend.Read(ctx, items)
}

func (c ctxBackend) Write(ctx context.Context, items []backend.WriteRequestItem) ([]backend.Result[backend.WriteOutcome], error) {
	c.wait(ctx, "Write")
	return c.calledBackend.Write(ctx, items)
}

func (c ctxBackend) Browse(ctx context.Context, _ backend.BrowseRequest) (backend.BrowseResult, error) {
	c.wait(ctx, "Browse")
	return backend.BrowseResult{}, nil
}

func (c ctxBackend) GetProperties(ctx context.Context, items []backend.PropertyRequest) ([]backend.Result[[]backend.Property], error) {
	c.wait(ctx, "GetProperties")
	return make([]backend.Result[[]backend.Property], len(items)), nil
}

// localizedStatus answers the first GetStatus, the fetch of the server state
// that has no locale, and hands those after it to the ctxBackend.
type localizedStatus struct {
	stuck ctxBackend
	calls *atomic.Int64
}

func (l localizedStatus) GetStatus(ctx context.Context) (backend.ServerStatus, error) {
	if l.calls.Add(1) > 1 {
		return l.stuck.GetStatus(ctx)
	}
	st, err := l.stuck.calledBackend.GetStatus(ctx)
	st.SupportedLocaleIDs = []string{"de"}
	return st, err
}

// keptContext keeps the context GetStatus was called with.
type keptContext struct {
	calledBackend
	got *context.Context
}

func (k keptContext) GetStatus(ctx context.Context) (backend.ServerStatus, error) {
	*k.got = ctx
	return k.calledBackend.GetStatus(ctx)
}

// TestStatusFetch_ItsContextEndsWithIt: the fetch of the server state is
// detached from the request, so nothing else would end the context of an
// answered one.
func TestStatusFetch_ItsContextEndsWithIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var got context.Context
		be := keptContext{calledBackend{&atomic.Int64{}}, &got}
		h := newTestHandler(t, backend.Backend{Status: be, Reader: be},
			Config{ReapInterval: time.Hour}, bubbleClock{})
		resp := doPostSOAP(h, opElement("Read", "", `<ItemList><Items ItemName="A"/></ItemList>`))
		_ = resp.Body.Close()
		synctest.Wait()
		switch {
		case got == nil:
			t.Error("the server state was not fetched")
		case got.Err() == nil:
			t.Error("the context of the answered fetch lives on")
		}
		_ = h.Shutdown(context.Background())
	})
}

// heldWriter takes the reply only once release is closed: a request that is
// still under way after its backend call was given up.
type heldWriter struct {
	*httptest.ResponseRecorder
	release chan struct{}
}

func (w heldWriter) Write(b []byte) (int, error) {
	<-w.release
	return w.ResponseRecorder.Write(b)
}

// WriteString is what io.WriteString would use of the recorder.
func (w heldWriter) WriteString(s string) (int, error) { return w.Write([]byte(s)) }

// TestBackendTimeout_CancelsTheContextOfTheCall: a backend learns from its
// context that the server has given the call up, so that one that honours it
// leaves nothing behind. It does not have to wait for the end of the request.
func TestBackendTimeout_CancelsTheContextOfTheCall(t *testing.T) {
	const items = `<ItemList><Items ItemName="A"/></ItemList>`
	read := opElement("Read", "", items)
	write := opElement("Write", `ReturnValuesOnReply="true"`, `<ItemList>`+writeItem("A", intValue)+`</ItemList>`)
	for name, tc := range map[string]struct {
		method, body string
		noCache      bool
		backend      func(ctxBackend) backend.StatusProvider
	}{
		"GetStatus in the locale asked for": {method: "GetStatus",
			body: opElement("GetStatus", `LocaleID="de"`, ""),
			backend: func(c ctxBackend) backend.StatusProvider {
				return localizedStatus{c, &atomic.Int64{}}
			}},
		"Subscribe's read":             {method: "Read", body: subscribeRequestBody("A", "h", true)},
		"Read":                         {method: "Read", body: read},
		"Write":                        {method: "Write", body: write},
		"the read of what was written": {method: "Read", body: write},
		"Browse":                       {method: "Browse", body: opElement("Browse", "", "")},
		"GetProperties":                {method: "GetProperties", body: opElement("GetProperties", "", `<ItemIDs ItemName="A"/>`)},
		"GetStatus":                    {method: "GetStatus", body: getStatusRequestBody("c")},
		"the server state":             {method: "GetStatus", body: read},
		"the server state, not cached": {method: "GetStatus", body: read, noCache: true},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				be := ctxBackend{calledBackend{&atomic.Int64{}}, tc.method, &atomic.Int64{}}
				// The first poll of a Subscribe would else be a new call, at the
				// very instant at which the test counts those left behind.
				cfg := Config{RequestTimeout: time.Hour, BackendTimeout: 10 * time.Second, ReapInterval: 24 * time.Hour,
					DefaultSamplingRate: time.Hour}
				if tc.noCache {
					cfg.StatusCacheTTL = -1
				}
				all := backend.Backend{Status: be, Reader: be, Writer: be, Browser: be, Properties: be}
				if tc.backend != nil {
					all.Status = tc.backend(be)
				}
				h := newTestHandler(t, all, cfg, bubbleClock{})
				w := heldWriter{httptest.NewRecorder(), make(chan struct{})}
				done := make(chan struct{})
				go func() {
					defer close(done)
					req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(tc.body))
					req.Header.Set("Content-Type", "text/xml")
					h.ServeHTTP(w, req)
				}()
				time.Sleep(9 * time.Second)
				synctest.Wait()
				if n := be.inBackend.Load(); n != 1 {
					t.Errorf("%d calls in the backend before BackendTimeout, want 1", n)
				}
				time.Sleep(2 * time.Second)
				synctest.Wait()
				if n := be.inBackend.Load(); n != 0 {
					t.Errorf("%d calls left behind after BackendTimeout, want none", n)
				}
				close(w.release)
				<-done
				synctest.Wait()
				_ = h.Shutdown(context.Background())
			})
		})
	}
}

// TestBackendTimeout_StatusFetchesLeaveNothingBehind: request after request, of
// a GetStatus that honours its context.
func TestBackendTimeout_StatusFetchesLeaveNothingBehind(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		be := ctxBackend{calledBackend{&atomic.Int64{}}, "GetStatus", &atomic.Int64{}}
		h := newTestHandler(t, backend.Backend{Status: be, Reader: be},
			Config{RequestTimeout: 30 * time.Second, BackendTimeout: 10 * time.Second, ReapInterval: time.Hour}, bubbleClock{})
		for range 5 {
			start := time.Now()
			resp := doPostSOAP(h, opElement("Read", "", `<ItemList><Items ItemName="A"/></ItemList>`))
			_ = resp.Body.Close()
			if got := time.Since(start); got != 10*time.Second {
				t.Errorf("answered after %v, want 10s", got)
			}
		}
		synctest.Wait()
		if n := be.inBackend.Load(); n != 0 {
			t.Errorf("%d calls of GetStatus left behind, want none", n)
		}
		_ = h.Shutdown(context.Background())
	})
}
