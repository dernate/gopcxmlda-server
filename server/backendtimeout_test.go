package server

import (
	"context"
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
