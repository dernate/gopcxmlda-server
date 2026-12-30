package server

// Tests of Config.MaxConcurrentBackendCalls.

import (
	"context"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/internal/soap"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// callLog records every line logged.
type callLog struct {
	mu    sync.Mutex
	lines []string
}

func (l *callLog) add(level, msg string, args []any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, level+" "+msg+" "+fmt.Sprint(args...))
}

func (l *callLog) Debug(msg string, args ...any) { l.add("DEBUG", msg, args) }
func (l *callLog) Info(msg string, args ...any)  { l.add("INFO", msg, args) }
func (l *callLog) Warn(msg string, args ...any)  { l.add("WARN", msg, args) }
func (l *callLog) Error(msg string, args ...any) { l.add("ERROR", msg, args) }

// check reports lines that blame the backend for a call it never got, and
// whether there is none that says, at WARN or ERROR, that the call of the
// operation with message was not made.
func (l *callLog) check(t *testing.T, message string) {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	said := false
	for _, line := range l.lines {
		if strings.Contains(line, "did not return") || strings.Contains(line, "did not respond") {
			t.Errorf("logged: %s", line)
		}
		said = said || (strings.HasPrefix(line, "WARN ") || strings.HasPrefix(line, "ERROR ")) &&
			strings.Contains(line, message) && strings.Contains(line, "the call was not made: no free backend slot within ")
	}
	if !said {
		t.Errorf("no line with %q says that the call was not made:\n%s", message, strings.Join(l.lines, "\n"))
	}
}

func newRecordedHandler(t *testing.T, be backend.Backend, cfg Config) (*Handler, *callLog) {
	t.Helper()
	log := &callLog{}
	h, err := New(Deps{Backend: be, Clock: bubbleClock{}, Logger: log}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Shutdown(context.Background()) })
	return h, log
}

// slotBackend implements every method there is, and counts who is inside.
type slotBackend struct {
	mu          sync.Mutex
	inside, max int
	calls       map[string]int
	// hook, if set, runs inside the method.
	hook func(method string)
}

func (b *slotBackend) enter(method string) (leave func()) {
	b.mu.Lock()
	b.inside++
	b.max = max(b.max, b.inside)
	if b.calls == nil {
		b.calls = map[string]int{}
	}
	b.calls[method]++
	hook := b.hook
	b.mu.Unlock()
	if hook != nil {
		hook(method)
	}
	return func() {
		b.mu.Lock()
		b.inside--
		b.mu.Unlock()
	}
}

func (b *slotBackend) count(method string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.calls[method]
}

func (b *slotBackend) setHook(hook func(method string)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.hook = hook
}

func (b *slotBackend) GetStatus(context.Context) (backend.ServerStatus, error) {
	defer b.enter("GetStatus")()
	return backend.ServerStatus{State: xmlda.ServerStateRunning, StartTime: testEpoch, SupportedLocaleIDs: []string{"en-US"}}, nil
}

func (b *slotBackend) Read(_ context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	defer b.enter("Read")()
	out := make([]backend.Result[backend.ItemSample], len(items))
	for i := range out {
		out[i].Value = backend.ItemSample{Value: xmlda.NewInt32(1), Quality: xmlda.NewGoodQuality(), Timestamp: testEpoch}
	}
	return out, nil
}

func (b *slotBackend) Write(_ context.Context, items []backend.WriteRequestItem) ([]backend.Result[backend.WriteOutcome], error) {
	defer b.enter("Write")()
	return make([]backend.Result[backend.WriteOutcome], len(items)), nil
}

func (b *slotBackend) Browse(context.Context, backend.BrowseRequest) (backend.BrowseResult, error) {
	defer b.enter("Browse")()
	return backend.BrowseResult{}, nil
}

func (b *slotBackend) GetProperties(_ context.Context, reqs []backend.PropertyRequest) ([]backend.Result[[]backend.Property], error) {
	defer b.enter("GetProperties")()
	out := make([]backend.Result[[]backend.Property], len(reqs))
	for i := range out {
		out[i].Value = []backend.Property{
			{ID: xmlda.PropHighEU, Value: xmlda.NewFloat64(100)},
			{ID: xmlda.PropLowEU, Value: xmlda.NewFloat64(0)},
		}
	}
	return out, nil
}

func (b *slotBackend) ReviseSamplingRates(_ context.Context, reqs []backend.RateRequest) ([]time.Duration, error) {
	defer b.enter("ReviseSamplingRates")()
	out := make([]time.Duration, len(reqs))
	for i := range out {
		out[i] = 2 * time.Second
	}
	return out, nil
}

// WatchItems has no watch for items whose name starts with "polled".
func (b *slotBackend) WatchItems(ctx context.Context, items []backend.WatchRequest) (<-chan backend.ChangeEvent, error) {
	defer b.enter("WatchItems")()
	if strings.HasPrefix(items[0].Ref.ItemName, "polled") {
		return nil, &backend.Error{Code: xmlda.ErrNotSupported}
	}
	ch := make(chan backend.ChangeEvent)
	go func() {
		<-ctx.Done()
		close(ch)
	}()
	return ch, nil
}

func (b *slotBackend) all() backend.Backend {
	return backend.Backend{Status: b, Reader: b, Writer: b, Browser: b, Properties: b}
}

var backendMethods = []string{"Browse", "GetProperties", "GetStatus", "Read", "ReviseSamplingRates", "WatchItems", "Write"}

func localizedStatusRequestBody() string {
	return soapEnvelopeOpen + `<GetStatus xmlns="` + xmlda.Namespace + `" LocaleID="en-US"/>` + soapEnvelopeClose
}

func deadbandSubscribeBody(itemName string) string {
	return strings.Replace(subscribeRequestBody(itemName, "c", true), `ClientItemHandle="c"`, `ClientItemHandle="c" Deadband="10"`, 1)
}

// reply posts body and returns status and body of the reply, without the
// subscription's handle, which is random.
func reply(h *Handler, body string) string {
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	req.Header.Set("Content-Type", "text/xml; charset=utf-8")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	raw, _ := io.ReadAll(rec.Result().Body)
	return regexp.MustCompile(`ServerSubHandle="[^"]*"`).ReplaceAllString(rec.Result().Status+" "+string(raw), "ServerSubHandle")
}

// TestBackendCalls_Bound drives every operation and subscriptions, pushed and
// polled, at once: no more than the configured number of calls are inside the
// backend, over all methods.
func TestBackendCalls_Bound(t *testing.T) {
	for name, tc := range map[string]struct {
		bound int
		ttl   time.Duration
	}{
		"1":                  {bound: 1},
		"1, status uncached": {bound: 1, ttl: -1},
		"3":                  {bound: 3},
		"3, status uncached": {bound: 3, ttl: -1},
		"none":               {bound: 0},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := &slotBackend{hook: func(string) { time.Sleep(10 * time.Millisecond) }}
				h := newTestHandler(t, b.all(), Config{MaxConcurrentBackendCalls: tc.bound, StatusCacheTTL: tc.ttl}, bubbleClock{})
				bodies := []string{
					getStatusRequestBody("a"), localizedStatusRequestBody(), readRequestBody([]string{"a"}),
					writeRequestBody("a", "int", "1", true), browseRequestBody(), getPropertiesRequestBody("a"),
					deadbandSubscribeBody("pushed"), deadbandSubscribeBody("polled"),
				}
				var wg sync.WaitGroup
				for range 5 {
					for _, body := range bodies {
						wg.Go(func() {
							if got := reply(h, body); !strings.HasPrefix(got, "200 ") || strings.Contains(got, "E_TIMEDOUT") {
								t.Errorf("%s", got)
							}
						})
					}
				}
				wg.Wait()
				time.Sleep(5 * time.Second) // polls
				before := b.count("Read")
				time.Sleep(5 * time.Second)
				if b.count("Read") == before {
					t.Error("nothing is polled")
				}
				ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
				defer cancel()
				if err := h.Shutdown(ctx); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				b.mu.Lock()
				defer b.mu.Unlock()
				if called := slices.Sorted(maps.Keys(b.calls)); !slices.Equal(called, backendMethods) {
					t.Errorf("called %v, want all of %v", called, backendMethods)
				}
				switch {
				case tc.bound == 0 && b.max <= 3:
					t.Errorf("at most %d inside without a bound: the test does not load enough", b.max)
				case tc.bound > 0 && b.max != tc.bound:
					t.Errorf("%d inside the backend at once, want %d", b.max, tc.bound)
				}
			})
		})
	}
}

// occupy takes the next slot that h has to give, and keeps it until release
// is called. Call it from within a bubble.
func occupy(h *Handler) (release func()) {
	ticket := h.calls.Ticket()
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

// TestBackendCalls_WaitingEndsLikeATimeout: for every place the server calls
// the backend from, a call that gets no slot in time is answered as one that
// the backend did not answer in time, after the same time, and the backend is
// not called for it, then or later.
func TestBackendCalls_WaitingEndsLikeATimeout(t *testing.T) {
	bounds := map[string]Config{
		"BackendTimeout": {BackendTimeout: time.Second},
		"RequestTimeout": {BackendTimeout: -1, RequestTimeout: time.Second},
	}
	sites := map[string]struct {
		method string
		// after names the method from within which the slot is taken, so that
		// the call of method after it finds none; "" if it is taken before.
		after string
		body  string
		ttl   time.Duration
		// logged is part of the line that reports the call not made.
		logged string
		// unbounded says that a negative BackendTimeout leaves this call to
		// the backend's goodwill, so that there is nothing to compare with.
		unbounded bool
		// optional says that a Subscribe does without the call, so that the
		// slot is freed again after its wait, for what comes next.
		optional bool
	}{
		"status, cached":    {logged: "backend call failed", method: "GetStatus", body: readRequestBody([]string{"a"}), unbounded: true},
		"status, uncached":  {logged: "backend call failed", method: "GetStatus", body: readRequestBody([]string{"a"}), ttl: -1, unbounded: true},
		"status, localized": {logged: "backend call failed", method: "GetStatus", after: "GetStatus", body: localizedStatusRequestBody(), unbounded: true},
		"read":              {logged: "backend call failed", method: "Read", body: readRequestBody([]string{"a"}), ttl: time.Hour, unbounded: true},
		"write":             {logged: "backend call failed", method: "Write", body: writeRequestBody("a", "int", "1", false), ttl: time.Hour, unbounded: true},
		"read after write":  {logged: "could not be read back", method: "Read", after: "Write", body: writeRequestBody("a", "int", "1", true), ttl: time.Hour, unbounded: true},
		"browse":            {logged: "backend call failed", method: "Browse", body: browseRequestBody(), ttl: time.Hour, unbounded: true},
		"properties":        {logged: "backend call failed", method: "GetProperties", body: getPropertiesRequestBody("a"), ttl: time.Hour, unbounded: true},
		"subscribe, read":   {logged: "backend call failed", method: "Read", body: subscribeRequestBody("a", "c", true), ttl: time.Hour},
		"subscribe, rates":  {logged: "ReviseSamplingRates failed", method: "ReviseSamplingRates", after: "Read", body: deadbandSubscribeBody("pushed"), ttl: time.Hour, optional: true},
		"subscribe, deadband": {
			logged: "was not called, ignoring the deadbands", method: "GetProperties", after: "ReviseSamplingRates", body: deadbandSubscribeBody("pushed"), ttl: time.Hour, optional: true,
		},
		"subscribe, watch": {logged: "WatchItems not called", method: "WatchItems", after: "GetProperties", body: deadbandSubscribeBody("pushed"), ttl: time.Hour, optional: true},
	}
	for boundName, cfg := range bounds {
		for name, site := range sites {
			// The cached state is fetched apart from any request, within
			// BackendTimeout alone: without one the fetch waits for its slot,
			// and the request gives it up, not the server.
			if boundName == "RequestTimeout" && name == "status, cached" {
				continue
			}
			t.Run(boundName+", "+name, func(t *testing.T) {
				run := func(t *testing.T, limit int, freeAfter time.Duration) (got string, took time.Duration, entered int) {
					synctest.Test(t, func(t *testing.T) {
						b := &slotBackend{}
						cfg := cfg
						cfg.StatusCacheTTL, cfg.MaxConcurrentBackendCalls = site.ttl, limit
						h, log := newRecordedHandler(t, b.all(), cfg)
						if site.ttl > 0 {
							reply(h, getStatusRequestBody("prime"))
						}
						hang := make(chan struct{})
						release := func() {}
						switch {
						case limit == 0:
							// The backend itself does not answer.
							var reached atomic.Bool // calls can be made at once
							reached.Store(site.after == "")
							b.setHook(func(method string) {
								switch {
								case method == site.method && reached.Load():
									<-hang
								case method == site.after:
									reached.Store(true)
								}
							})
						case site.after == "":
							release = occupy(h)
						default:
							var once sync.Once
							b.setHook(func(method string) {
								if method == site.after {
									once.Do(func() {
										release = occupy(h)
										if site.optional {
											time.AfterFunc(freeAfter, release)
										}
									})
								}
							})
						}
						before := b.count(site.method)
						if site.after == site.method {
							before++
						}
						start := time.Now()
						got = reply(h, site.body)
						took = time.Since(start)
						b.setHook(nil)
						release()
						close(hang)
						time.Sleep(time.Hour)
						synctest.Wait()
						entered = b.count(site.method) - before
						if limit > 0 {
							log.check(t, site.logged)
						}
					})
					return got, took, entered
				}
				// First as it is for a backend that does not answer. Without a
				// BackendTimeout some calls are waited for until they return:
				// there is no such answer then.
				compare := boundName == "BackendTimeout" || !site.unbounded
				var want string
				wantTook := time.Second
				if compare {
					want, wantTook, _ = run(t, 0, 0)
				}
				got, took, entered := run(t, 1, wantTook+time.Millisecond)
				// The one difference: of a Write that was not made, the reply
				// does not leave open what became of it.
				if site.method == "Write" {
					want = strings.Replace(want, "The write did not complete within the allowed time. "+writeOutcomeUnknown, writeNotReached, 1)
				}
				if entered != 0 {
					t.Errorf("%s was called %d times although there was no slot in time", site.method, entered)
				}
				if !site.optional && took != time.Second {
					t.Errorf("answered after %v, want 1s", took)
				}
				if site.optional {
					// What comes next waits for the slot until it is freed.
					later := regexp.MustCompile(`ReplyTime="[^"]*"`)
					got, want = later.ReplaceAllString(got, ""), later.ReplaceAllString(want, "")
					if took == wantTook+time.Millisecond {
						took = wantTook
					}
				}
				switch {
				case compare && (got != want || took != wantTook):
					t.Errorf("after %v: %s\nas for a backend that does not answer, after %v: %s", took, got, wantTook, want)
				case !compare && !strings.Contains(got, "E_TIMEDOUT") && !strings.HasPrefix(got, "200 "):
					t.Errorf("%s", got)
				}
			})
		}
	}
}

// TestBackendCalls_Optional: what a Subscribe can do without, it does without
// if there is no slot in time, and none of it is called later.
func TestBackendCalls_Optional(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := &slotBackend{}
		h := newTestHandler(t, b.all(), Config{MaxConcurrentBackendCalls: 1, BackendTimeout: time.Second, StatusCacheTTL: time.Hour}, bubbleClock{})
		release := func() {}
		var once sync.Once
		b.setHook(func(method string) {
			if method == "Read" {
				once.Do(func() { release = occupy(h) })
			}
		})
		got := reply(h, deadbandSubscribeBody("pushed"))
		if !strings.HasPrefix(got, "200 ") || !strings.Contains(got, "ServerSubHandle") {
			t.Errorf("%s", got)
		}
		time.Sleep(10 * time.Second) // polls instead of watching; none gets through
		release()
		synctest.Wait()
		for _, method := range []string{"ReviseSamplingRates", "GetProperties", "WatchItems"} {
			if n := b.count(method); n != 0 {
				t.Errorf("%s was called %d times", method, n)
			}
		}
		before := b.count("Read")
		time.Sleep(5 * time.Second)
		if b.count("Read") == before {
			t.Error("not polled once there is a slot again")
		}
	})
}

// TestBackendCalls_GivenUpCallKeepsItsSlot: a call that the server has given up
// is still inside the backend.
func TestBackendCalls_GivenUpCallKeepsItsSlot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := &slotBackend{}
		h := newTestHandler(t, b.all(), Config{MaxConcurrentBackendCalls: 1, BackendTimeout: time.Second, StatusCacheTTL: time.Hour}, bubbleClock{})
		reply(h, getStatusRequestBody("prime"))
		device := make(chan struct{})
		var hung atomic.Bool // only the first; a Once would hold up the others, too
		b.setHook(func(method string) {
			if method == "Read" && !hung.Swap(true) {
				<-device // ignores its context
			}
		})
		for i := range 3 {
			if got := reply(h, readRequestBody([]string{"a"})); !strings.Contains(got, "E_TIMEDOUT") {
				t.Errorf("Read %d: %s", i, got)
			}
		}
		if got := reply(h, writeRequestBody("a", "int", "1", false)); !strings.Contains(got, "E_TIMEDOUT") {
			t.Errorf("Write: %s", got)
		}
		if reads, writes := b.count("Read"), b.count("Write"); reads != 1 || writes != 0 {
			t.Errorf("%d reads and %d writes entered the backend, want the first Read only", reads, writes)
		}
		close(device)
		synctest.Wait()
		if got := reply(h, readRequestBody([]string{"a"})); !strings.HasPrefix(got, "200 ") || b.count("Read") != 2 {
			t.Errorf("after the first call returned: %d reads, %s", b.count("Read"), got)
		}
	})
}

// TestBackendCalls_ShutdownEndsWaiting: nobody waits for a slot once the server
// shuts down, and nothing is left behind (which the bubble would report).
func TestBackendCalls_ShutdownEndsWaiting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := &slotBackend{}
		h := newTestHandler(t, b.all(), Config{
			MaxConcurrentBackendCalls: 1, BackendTimeout: -1, RequestTimeout: time.Hour, PollTimeout: time.Hour, StatusCacheTTL: time.Hour,
		}, bubbleClock{})
		reply(h, deadbandSubscribeBody("polled"))
		release := occupy(h)
		reads := b.count("Read")
		var wg sync.WaitGroup
		for _, body := range []string{readRequestBody([]string{"a"}), subscribeRequestBody("a", "c", true), browseRequestBody()} {
			wg.Go(func() {
				if got := reply(h, body); !strings.Contains(got, "E_TIMEDOUT") {
					t.Errorf("%s", got)
				}
			})
		}
		time.Sleep(3 * time.Second) // a poll waits, too
		start := time.Now()
		h.BeginShutdown()
		wg.Wait()
		if err := h.Shutdown(t.Context()); err != nil {
			t.Error(err)
		}
		if took := time.Since(start); took != 0 {
			t.Errorf("shutting down took %v", took)
		}
		release()
		synctest.Wait()
		if n := b.count("Read") - reads; n != 0 || b.count("Browse") != 0 {
			t.Errorf("%d reads and %d browses entered the backend after all", n, b.count("Browse"))
		}
	})
}

// writingRecorder runs onWrite when the reply is written.
type writingRecorder struct {
	*httptest.ResponseRecorder
	onWrite func()
}

func (w writingRecorder) Write(p []byte) (int, error) {
	w.onWrite()
	return w.ResponseRecorder.Write(p)
}

// TestBackendCalls_NotCalledAfterGivingUp: the request lives on after the
// server has given up a call, for as long as its reply takes the client. A
// slot that comes free meanwhile is not used for that call.
func TestBackendCalls_NotCalledAfterGivingUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := &slotBackend{}
		h := newTestHandler(t, b.all(), Config{MaxConcurrentBackendCalls: 1, BackendTimeout: time.Second, StatusCacheTTL: time.Hour}, bubbleClock{})
		reply(h, getStatusRequestBody("prime"))
		release := occupy(h)
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(readRequestBody([]string{"a"})))
		req.Header.Set("Content-Type", "text/xml; charset=utf-8")
		rec := httptest.NewRecorder()
		h.ServeHTTP(writingRecorder{rec, func() {
			release()
			synctest.Wait()
		}}, req)
		if !strings.Contains(rec.Body.String(), "E_TIMEDOUT") {
			t.Error(rec.Body)
		}
		if n := b.count("Read"); n != 0 {
			t.Errorf("Read was called %d times after it had been given up", n)
		}
	})
}

// TestBackendCalls_LogsIgnoredDeadbands: a deadband that is ignored for want of
// a slot is warned of, naming the subscription and its items.
func TestBackendCalls_LogsIgnoredDeadbands(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := &slotBackend{}
		h, log := newRecordedHandler(t, b.all(), Config{MaxConcurrentBackendCalls: 1, BackendTimeout: time.Second, StatusCacheTTL: time.Hour})
		release := func() {}
		var once sync.Once
		b.setHook(func(method string) {
			if method == "ReviseSamplingRates" {
				once.Do(func() { release = occupy(h) })
			}
		})
		got := reply(h, deadbandSubscribeBody("pushed"))
		release()
		log.mu.Lock()
		defer log.mu.Unlock()
		found := false
		for _, line := range log.lines {
			found = found || strings.HasPrefix(line, "WARN ") && strings.Contains(line, "ignoring the deadbands") &&
				strings.Contains(line, `"pushed"`) && strings.Contains(line, "handle")
		}
		if !found || !strings.HasPrefix(got, "200 ") {
			t.Errorf("%s\n%s", got, strings.Join(log.lines, "\n"))
		}
	})
}

// TestBackendCalls_CountsIgnoredDeadbands: of many subscriptions whose
// deadbands are ignored the first eleven are named, and the others counted.
func TestBackendCalls_CountsIgnoredDeadbands(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := &slotBackend{}
		h, log := newRecordedHandler(t, b.all(), Config{MaxConcurrentBackendCalls: 1, BackendTimeout: time.Second, StatusCacheTTL: time.Hour})
		var release func()
		b.setHook(func(method string) {
			if method == "ReviseSamplingRates" {
				release = occupy(h)
			}
		})
		for range 20 {
			reply(h, deadbandSubscribeBody("polled"))
			release()
		}
		if err := h.Shutdown(context.Background()); err != nil {
			t.Fatal(err)
		}
		log.mu.Lock()
		defer log.mu.Unlock()
		named, counted := 0, false
		for _, line := range log.lines {
			switch {
			case !strings.Contains(line, "ignoring the deadbands"):
			case strings.Contains(line, "only counted") && strings.Contains(line, "events that were"):
				counted = strings.Contains(line, "count9")
			default:
				named++
			}
		}
		if named != 11 || !counted {
			t.Errorf("%d named, count of the others logged: %t\n%s", named, counted, strings.Join(log.lines, "\n"))
		}
	})
}

// TestBackendCalls_LogsPollNotMade is the log of the thirteenth place, the
// read of a poll.
func TestBackendCalls_LogsPollNotMade(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := &slotBackend{}
		h, log := newRecordedHandler(t, b.all(), Config{MaxConcurrentBackendCalls: 1, BackendTimeout: time.Second, StatusCacheTTL: time.Hour})
		reply(h, deadbandSubscribeBody("polled"))
		release := occupy(h)
		defer release()
		time.Sleep(5 * time.Second)
		log.check(t, "subscription poll failed")
	})
}

// TestBackendCalls_WriteNotMade: a Write that got no slot did not write, and
// the reply says so instead of leaving it open. One that the backend got and
// did not answer leaves it open as before.
func TestBackendCalls_WriteNotMade(t *testing.T) {
	const notReached, open = "the server could not reach the device in time", "may or may not have been written"
	soap12 := func(body string) string { return strings.ReplaceAll(body, soap.NS11, soap.NS12) }
	for _, version := range []string{"1.1", "1.2"} {
		for name, tc := range map[string]struct {
			config   Config
			deadline bool
		}{
			"BackendTimeout":  {config: Config{BackendTimeout: time.Second}},
			"RequestTimeout":  {config: Config{BackendTimeout: -1, RequestTimeout: time.Second}},
			"RequestDeadline": {deadline: true},
			"shutting down":   {config: Config{BackendTimeout: time.Hour}},
		} {
			for _, made := range []bool{false, true} {
				if made && (name == "shutting down" || name == "RequestTimeout") {
					continue // the call is waited for
				}
				t.Run(fmt.Sprintf("SOAP %s, %s, made %t", version, name, made), func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						b := &slotBackend{}
						cfg := tc.config
						cfg.MaxConcurrentBackendCalls, cfg.StatusCacheTTL = 1, time.Hour
						h := newTestHandler(t, b.all(), cfg, bubbleClock{})
						reply(h, getStatusRequestBody("prime"))
						hang := make(chan struct{})
						release := func() {}
						if made {
							b.setHook(func(method string) {
								if method == "Write" {
									<-hang
								}
							})
						} else {
							release = occupy(h)
						}
						body := writeRequestBody("a", "int", "1", false)
						if tc.deadline {
							body = strings.Replace(body, `<Options `,
								`<Options RequestDeadline="`+time.Now().Add(time.Second).UTC().Format(time.RFC3339Nano)+`" `, 1)
						}
						if version == "1.2" {
							body = soap12(body)
						}
						if name == "shutting down" {
							time.AfterFunc(time.Second, h.BeginShutdown)
						}
						got := reply(h, body)
						want, not := notReached, open
						if made {
							want, not = open, notReached
						}
						if !strings.Contains(got, "E_TIMEDOUT") || !strings.Contains(got, want) || strings.Contains(got, not) {
							t.Errorf("%s", got)
						}
						if (version == "1.2") != strings.Contains(got, soap.NS12) {
							t.Errorf("not in SOAP %s: %s", version, got)
						}
						release()
						close(hang)
						synctest.Wait()
						if !made && b.count("Write") != 0 {
							t.Error("written after all")
						}
					})
				})
			}
		}
	}
}

// TestBackendCalls_PanicFreesSlot: a call that panics, or ends its goroutine,
// has returned, at each of the three places that release a slot.
func TestBackendCalls_PanicFreesSlot(t *testing.T) {
	for name, tc := range map[string]struct{ method, body string }{
		"a request's call":      {"Browse", browseRequestBody()},
		"a subscription's call": {"Read", subscribeRequestBody("a", "c", true)},
		"WatchItems":            {"WatchItems", deadbandSubscribeBody("pushed")},
	} {
		for how, end := range map[string]func(){"panic": func() { panic("boom") }, "Goexit": runtime.Goexit} {
			t.Run(name+", "+how, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					b := &slotBackend{}
					h := newTestHandler(t, b.all(), Config{MaxConcurrentBackendCalls: 1, BackendTimeout: time.Second, StatusCacheTTL: time.Hour}, bubbleClock{})
					reply(h, getStatusRequestBody("prime"))
					var done atomic.Bool
					b.setHook(func(method string) {
						if method == tc.method && !done.Swap(true) {
							end()
						}
					})
					reply(h, tc.body)
					if !done.Load() {
						t.Fatalf("%s was not called", tc.method)
					}
					if got := reply(h, getPropertiesRequestBody("a")); !strings.HasPrefix(got, "200 ") {
						t.Errorf("no slot is left: %s", got)
					}
				})
			})
		}
	}
}

// TestBackendCalls_GivenUpBeforeTheCall: a request that is given up before the
// backend was called for its operation is answered E_TIMEDOUT; a Write says
// that nothing was written, and no other operation speaks of writing.
func TestBackendCalls_GivenUpBeforeTheCall(t *testing.T) {
	deadline := func(body string, in time.Duration) string {
		return strings.Replace(body, `<Options `,
			`<Options RequestDeadline="`+time.Now().Add(in).UTC().Format(time.RFC3339Nano)+`" `, 1)
	}
	write := func() string { return writeRequestBody("a", "int", "1", false) }
	for _, version := range []string{"1.1", "1.2"} {
		for name, tc := range map[string]struct {
			config Config
			// unprimed: the server has no state yet; hangs: GetStatus hangs,
			// without a bound, instead of the slot being taken.
			unprimed, hangs, shutdown bool
			deadline                  time.Duration
			// notReached is whether the Write reply is writeNotReached.
			notReached bool
		}{
			"state, no slot within BackendTimeout": {config: Config{BackendTimeout: time.Second}, notReached: true},
			// The defaults of the two the other way round, as in the review.
			"state, no slot within RequestTimeout": {config: Config{RequestTimeout: 15 * time.Second}, notReached: true},
			"state, shutting down":                 {config: Config{BackendTimeout: time.Hour}, shutdown: true, notReached: true},
			"state hangs":                          {config: Config{BackendTimeout: time.Second}, hangs: true},
			"state, RequestDeadline, none known":   {unprimed: true, deadline: time.Second},
			"RequestDeadline passed on arrival":    {deadline: -time.Second},
		} {
			for op, body := range map[string]func() string{
				"Write":     write,
				"Read":      func() string { return readRequestBody([]string{"a"}) },
				"Subscribe": func() string { return subscribeRequestBody("a", "c", false) },
			} {
				t.Run("SOAP "+version+", "+name+", "+op, func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						b := &slotBackend{}
						cfg := tc.config
						if !tc.hangs {
							cfg.MaxConcurrentBackendCalls = 1
						}
						h := newTestHandler(t, b.all(), cfg, bubbleClock{})
						if !tc.unprimed {
							reply(h, getStatusRequestBody("prime"))
							time.Sleep(time.Second) // the state is no longer fresh
						}
						hang := make(chan struct{})
						release := func() {}
						if tc.hangs {
							b.setHook(func(string) { <-hang })
						} else {
							release = occupy(h)
						}
						request := body()
						if tc.deadline != 0 {
							request = deadline(request, tc.deadline)
						}
						if version == "1.2" {
							request = strings.ReplaceAll(request, soap.NS11, soap.NS12)
						}
						if tc.shutdown {
							time.AfterFunc(time.Second, h.BeginShutdown)
						}
						before := b.count("Write") + b.count("Read")
						got := reply(h, request)
						if !strings.Contains(got, "E_TIMEDOUT") || strings.Contains(got, "may or may not") {
							t.Errorf("%s", got)
						}
						want := ""
						if op == "Write" {
							want = writeNotStarted
							if tc.notReached {
								want = writeNotReached
							}
						}
						if want == "" && strings.Contains(got, "written") || !strings.Contains(got, want) {
							t.Errorf("want %q: %s", want, got)
						}
						release()
						close(hang)
						synctest.Wait()
						if n := b.count("Write") + b.count("Read") - before; n != 0 {
							t.Errorf("%d calls made", n)
						}
					})
				})
			}
		}
	}
}

// TestBackendCalls_LogsStatusFetchNotMade: a request that gives up the fetch
// of the state before the fetch got a slot says so in the log. At the defaults
// that is how it ends, as RequestTimeout is shorter than BackendTimeout.
func TestBackendCalls_LogsStatusFetchNotMade(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := &slotBackend{}
		h, log := newRecordedHandler(t, b.all(), Config{MaxConcurrentBackendCalls: 1, RequestTimeout: time.Second})
		reply(h, getStatusRequestBody("prime"))
		time.Sleep(time.Second) // the state is no longer fresh
		release := occupy(h)
		reply(h, readRequestBody([]string{"a"}))
		log.check(t, "backend call failed")
		release()
	})
}
