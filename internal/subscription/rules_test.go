package subscription

import (
	"bytes"
	"context"
	"fmt"
	"runtime/pprof"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// ownGoroutines counts the goroutines that the test, from this call on, has
// started, and those that these have started, not counting its own: what
// belongs to a manager it creates then. Other tests of the package, and what
// they left behind, do not count, whenever they start or end: a goroutine
// inherits the profile labels of the one that started it, and this label is
// given to no other. One that a time.AfterFunc of package time begins has no
// label and is not counted; one of those that stays blocked makes a test that
// runs in a synctest bubble panic when it ends, and one that ends with
// Shutdown nothing catches. The timers of the Clock are counted: the fake one
// calls on the goroutine of the test.
type ownGoroutines struct{ label string }

var ownGoroutineSets atomic.Int64

func countOwnGoroutines(t *testing.T) ownGoroutines {
	t.Helper()
	id := fmt.Sprint(t.Name(), "#", ownGoroutineSets.Add(1))
	pprof.SetGoroutineLabels(pprof.WithLabels(context.Background(), pprof.Labels("goroutines-of", id)))
	t.Cleanup(func() { pprof.SetGoroutineLabels(context.Background()) })
	return ownGoroutines{fmt.Sprintf("%q:%q", "goroutines-of", id)}
}

// count reads the goroutine profile, which is taken of one instant. It has a
// line "N @ addresses" for the goroutines with one stack and one set of labels,
// followed by the labels.
func (o ownGoroutines) count(t *testing.T) int {
	t.Helper()
	var profile bytes.Buffer
	if err := pprof.Lookup("goroutine").WriteTo(&profile, 1); err != nil {
		t.Fatal(err)
	}
	total, group := 0, 0
	for line := range strings.Lines(profile.String()) {
		if n, _, found := strings.Cut(line, " @ "); found {
			group, _ = strconv.Atoi(n)
		} else if strings.HasPrefix(line, "# labels:") && strings.Contains(line, o.label) {
			total += group
		}
	}
	return total - 1
}

// settlesAt waits until exactly want of them run.
func (o ownGoroutines) settlesAt(t *testing.T, want int) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		n := o.count(t)
		if n == want {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("%d goroutines, want %d", n, want)
		}
	}
}

func threeRates(r *fakeReader) []CreateItemRequest {
	var items []CreateItemRequest
	for i := range 3 {
		ref := backend.ItemRef{ItemName: fmt.Sprint("i", i)}
		r.Set(ref, xmlda.NewInt32(1))
		items = append(items, CreateItemRequest{Ref: ref, RequestedSamplingRate: time.Duration(i+1) * time.Second})
	}
	return items
}

// TestPoll_OneTimerAndNoGoroutineWhileNothingIsDue: a polled subscription
// costs one timer, however many items and rates it has, and no goroutine until
// that fires (ADR-015).
func TestPoll_OneTimerAndNoGoroutineWhileNothingIsDue(t *testing.T) {
	r := newFakeReader()
	items := threeRates(r)
	fake := clocktest.New(testEpoch)
	own := countOwnGoroutines(t)
	m := newTestManager(r, fake, Config{ReapInterval: time.Hour})
	defer shutdownManager(t, m)
	const subscriptions = 20
	for range subscriptions {
		if _, err := m.Create(context.Background(), CreateRequest{Items: items}); err != nil {
			t.Fatal(err)
		}
	}
	// The other timer is the reaper's.
	for round := range 3 {
		own.settlesAt(t, 0)
		if !fake.WaitForPending(subscriptions+1, time.Second) || fake.PendingCount() != subscriptions+1 {
			t.Fatalf("round %d: %d timers for %d subscriptions, want one each and the reaper's",
				round, fake.PendingCount(), subscriptions)
		}
		fake.Advance(time.Second)
	}
}

// quietReader reports changes on channels that cost it no goroutine, so that
// those there are are the engine's.
type quietReader struct{ *fakeReader }

func (quietReader) WatchItems(ctx context.Context, _ []backend.WatchRequest) (<-chan backend.ChangeEvent, error) {
	ch := make(chan backend.ChangeEvent)
	context.AfterFunc(ctx, func() { close(ch) })
	return ch, nil
}

// TestPush_OneGoroutineForEachSubscription.
func TestPush_OneGoroutineForEachSubscription(t *testing.T) {
	r := newFakeReader()
	items := threeRates(r)
	own := countOwnGoroutines(t)
	m := newTestManager(quietReader{r}, clocktest.New(testEpoch), Config{ReapInterval: time.Hour})
	defer shutdownManager(t, m)
	for i := range 20 {
		if _, err := m.Create(context.Background(), CreateRequest{Items: items}); err != nil {
			t.Fatal(err)
		}
		own.settlesAt(t, i+1)
	}
}

// deafCalls hangs in Read or in ReviseSamplingRates, whatever the context says.
type deafCalls struct {
	*fakeReader
	read    bool
	release chan struct{}
}

func (d deafCalls) Read(ctx context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	if d.read {
		<-d.release
	}
	return d.fakeReader.Read(ctx, items)
}

func (d deafCalls) ReviseSamplingRates(context.Context, []backend.RateRequest) ([]time.Duration, error) {
	<-d.release
	return nil, nil
}

// TestCreate_WhatBoundsItsCalls: Subscribe's read and rate revision are bounded
// by BackendTimeout and the request's context, and by PollTimeout, 30 s by
// default, only if neither sets a limit.
func TestCreate_WhatBoundsItsCalls(t *testing.T) {
	const s = time.Second
	for name, tc := range map[string]struct {
		poll, backend, request, want time.Duration
	}{
		"BackendTimeout":                    {poll: 10 * s, backend: 5 * s, want: 5 * s},
		"BackendTimeout above PollTimeout":  {poll: 10 * s, backend: 40 * s, want: 40 * s},
		"the request":                       {poll: 10 * s, request: 20 * s, want: 20 * s},
		"the request before BackendTimeout": {poll: 10 * s, backend: 40 * s, request: 20 * s, want: 20 * s},
		"PollTimeout":                       {poll: 10 * s, want: 10 * s},
		"the default of PollTimeout":        {want: 30 * s},
	} {
		for _, read := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/read=%v", name, read), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					r := newFakeReader()
					ref := backend.ItemRef{ItemName: "a"}
					r.Set(ref, xmlda.NewInt32(1))
					d := deafCalls{r, read, make(chan struct{})}
					m := NewManager(backend.Backend{Reader: d}, bubbleClock{}, nil, nil,
						Config{ReapInterval: time.Hour, PollTimeout: tc.poll, BackendTimeout: tc.backend})
					ctx := context.Background()
					if tc.request > 0 {
						var cancel context.CancelFunc
						ctx, cancel = context.WithTimeout(ctx, tc.request)
						defer cancel()
					}
					start := time.Now()
					res, err := m.Create(ctx, CreateRequest{Items: []CreateItemRequest{{Ref: ref, RequestedSamplingRate: time.Hour}}})
					if took := time.Since(start); took != tc.want {
						t.Errorf("Create took %v, want %v", took, tc.want)
					}
					if read && backend.ErrorCodeFor(err) != xmlda.ErrTimedOut {
						t.Errorf("error %v, want one that is E_TIMEDOUT", err)
					}
					if !read && (err != nil || res.Items[0].RevisedSamplingRate != time.Hour) {
						t.Errorf("error %v, items %+v; want the requested rate", err, res.Items)
					}
					close(d.release)
					synctest.Wait()
					shutdownManager(t, m)
				})
			})
		}
	}
}

// revisingPush counts what the engine asks of it.
type revisingPush struct {
	*pushReader
	revisions, watches *int
}

func (r revisingPush) ReviseSamplingRates(_ context.Context, reqs []backend.RateRequest) ([]time.Duration, error) {
	*r.revisions++
	return slices.Repeat([]time.Duration{time.Minute}, len(reqs)), nil
}

func (r revisingPush) WatchItems(ctx context.Context, items []backend.WatchRequest) (<-chan backend.ChangeEvent, error) {
	*r.watches++
	return r.pushReader.WatchItems(ctx, items)
}

// TestCreate_RefusedRateRevisionAndWatch: with no call left for them, a
// subscription keeps the rates asked for and is polled.
func TestCreate_RefusedRateRevisionAndWatch(t *testing.T) {
	var revisions, watches int
	r := revisingPush{newPushReader(), &revisions, &watches}
	ref := backend.ItemRef{ItemName: "a"}
	r.Set(ref, xmlda.NewInt32(1))
	fake := clocktest.New(testEpoch)
	m := newTestManager(r, fake, Config{ReapInterval: time.Hour})
	defer shutdownManager(t, m)
	m.optionalGate = newCallGate("Subscribe rates and watches", 0, 0, 0, time.Second)

	res, err := m.Create(context.Background(), CreateRequest{Items: []CreateItemRequest{{Ref: ref, RequestedSamplingRate: time.Second}}})
	if err != nil || res.Handle == "" || res.Items[0].RevisedSamplingRate != time.Second {
		t.Fatalf("Create: %+v, %v; want a subscription at the rate asked for", res, err)
	}
	if revisions != 0 || watches != 0 {
		t.Errorf("%d revisions and %d watches, want none", revisions, watches)
	}
	reads := r.ReadCount()
	if !fake.WaitForPending(2, time.Second) {
		t.Fatal("no poll is scheduled")
	}
	fake.Advance(time.Second)
	for end := time.Now().Add(5 * time.Second); r.ReadCount() == reads; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the subscription is not polled")
		}
	}
}

// TestSuspects_RetryIntervalsAndTotals pins point (e) of suspects.go, with T
// the call timeout: a dead item whose calls stay stuck is retried after T, 2T,
// 4T and so on, as often as there are calls left for it.
func TestSuspects_RetryIntervalsAndTotals(t *testing.T) {
	x := newSearch(t, 1, []int{0})
	x.poll(x.items...)
	for want := time.Second; ; want *= 2 {
		items, due := x.s.nextTest(x.now)
		if items == nil {
			if want != time.Second<<17 {
				t.Errorf("the retries end before the one after %v", want)
			}
			break
		}
		if got := due.Sub(x.now); got != want {
			t.Fatalf("a retry after %v, want %v", got, want)
		}
		x.step()
	}

	// How long the retries last, in T from the first read that hung.
	for _, tc := range []struct{ dead, n, retries, timeouts int }{
		{1, 1, 17, 131089},
		{1, 1000, 15, 32785},
		{1000, 1000, 17, 65553},
		{10, 1000, 6, 144},
	} {
		x := newSearch(t, tc.n, every(tc.n, tc.dead))
		x.poll(x.items...)
		for x.left() > 0 {
			x.step()
		}
		retries := 0
		for x.step() {
			retries++
		}
		if retries != tc.retries || x.timeouts() != tc.timeouts {
			t.Errorf("%d of %d dead: %d retries, the last one %d T after the start; want %d and %d",
				tc.dead, tc.n, retries, x.timeouts(), tc.retries, tc.timeouts)
		}
	}
}
