package subscription

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestPoll_RealClock_SamplesEveryPeriod runs against the real clock on
// purpose. §2.5.3: "the server will poll the underlying device at the
// SamplingRate". The defect it pins is a comparison between two jittered
// timestamps, which no clock without jitter can show: a tick marginally
// less late than its predecessor used to skip the item for a whole
// interval, losing about 40 % of all samples.
//
// It asserts on the number of samples taken over a window, never on when
// an individual tick fired. The window is what actually elapsed, measured
// by the test, so a machine that pauses the test itself does not distort
// the expectation; the tolerance leaves room for ticks a loaded machine
// genuinely delays by more than a whole period.
//
// The tolerances lie between the two things to tell apart. The defect, as
// measured when it was fixed, took 58 of 100, 18 of 30 and 6 of 10 samples.
// A machine with a load of about 50, under the race detector, has been seen to
// take 78 of 100 at 20 ms, where a period is shorter than such a machine takes
// to schedule a goroutine; at the longer rates nothing of the kind.
func TestPoll_RealClock_SamplesEveryPeriod(t *testing.T) {
	for _, tc := range []struct {
		rate    time.Duration
		periods int
		slack   int // samples a loaded machine may lose
	}{
		{20 * time.Millisecond, 100, 30},
		{100 * time.Millisecond, 30, 4},
		{500 * time.Millisecond, 10, 1},
	} {
		t.Run(tc.rate.String(), func(t *testing.T) {
			t.Parallel()
			r := newFakeReader()
			ref := backend.ItemRef{ItemName: "Item1"}
			r.Set(ref, xmlda.NewInt32(1))
			m := NewManager(backend.Backend{Reader: r}, clock.Real{}, nil, nil, Config{ReapInterval: time.Hour})
			defer shutdownManager(t, m)
			createOneItem(t, m, ref, tc.rate, false)

			before, start := r.RefReadCount(ref), time.Now()
			time.Sleep(time.Duration(tc.periods)*tc.rate + tc.rate/2)
			got, elapsed := r.RefReadCount(ref)-before, time.Since(start)

			want := int(elapsed / tc.rate)
			if got < want-tc.slack || got > want+1 {
				t.Errorf("item was sampled %d times in %v at a rate of %v, want %d (-%d/+1)",
					got, elapsed, tc.rate, want, tc.slack)
			}
		})
	}
}

// jitterClock wraps a Fake and delays every AfterFunc callback by the next
// entry of a repeating pattern — a deterministic stand-in for the
// scheduling jitter of a real timer.
type jitterClock struct {
	*clocktest.Fake
	jitter []time.Duration
	n      int
}

func (c *jitterClock) AfterFunc(d time.Duration, f func()) clock.Timer {
	d += c.jitter[c.n%len(c.jitter)]
	c.n++
	return c.Fake.AfterFunc(d, f)
}

// TestPoll_TimerJitterDoesNotSkipSamples is the deterministic counterpart:
// ticks alternately 5 ms and 1 ms late must neither skip a sample nor
// accumulate as drift.
func TestPoll_TimerJitterDoesNotSkipSamples(t *testing.T) {
	const rate, periods = 100 * time.Millisecond, 200
	fake := clocktest.New(testEpoch)
	jc := &jitterClock{Fake: fake, jitter: []time.Duration{5 * time.Millisecond, time.Millisecond, 3 * time.Millisecond}}
	r := newFakeReader()
	ref := backend.ItemRef{ItemName: "Item1"}
	r.Set(ref, xmlda.NewInt32(1))
	m := NewManager(backend.Backend{Reader: r}, jc, nil, nil, Config{ReapInterval: time.Hour})
	defer shutdownManager(t, m)
	createOneItem(t, m, ref, rate, false)

	before := r.RefReadCount(ref)
	fake.Advance(periods*rate + rate/2)
	if got := r.RefReadCount(ref) - before; got != periods {
		t.Errorf("item was sampled %d times over %d periods with a jittering timer, want %d", got, periods, periods)
	}
}

// TestPoll_EveryItemKeepsItsOwnRate covers rates that are not multiples of
// one another. An item at 1500 ms next to one at 1000 ms used to be read
// only on the faster item's ticks, i.e. every 2000 ms.
func TestPoll_EveryItemKeepsItsOwnRate(t *testing.T) {
	fake := clocktest.New(testEpoch)
	r := newFakeReader()
	rates := []time.Duration{700 * time.Millisecond, time.Second, 1500 * time.Millisecond, 4 * time.Second}
	reqs := make([]CreateItemRequest, len(rates))
	for i, rate := range rates {
		ref := backend.ItemRef{ItemName: fmt.Sprint(rate)}
		r.Set(ref, xmlda.NewInt32(1))
		reqs[i] = CreateItemRequest{Ref: ref, RequestedSamplingRate: rate}
	}
	m := newTestManager(r, fake, Config{ReapInterval: time.Hour})
	defer shutdownManager(t, m)
	if _, err := m.Create(context.Background(), CreateRequest{ReturnValuesOnReply: true, Items: reqs, SubscriptionPingRate: time.Hour}); err != nil {
		t.Fatalf("Create: %v", err)
	}

	const window = 10 * time.Minute
	fake.Advance(window)
	for i, rate := range rates {
		got, want := r.RefReadCount(reqs[i].Ref)-1, int(window/rate) // -1: Create's own read
		if got < want-1 || got > want+1 {
			t.Errorf("item at %v was sampled %d times in %v, want %d ±1", rate, got, window, want)
		}
	}
}

// TestTakeIfDue_DropsMissedSlots pins what happens when polling falls
// behind by more than a whole interval: the missed slots are dropped, at
// most one read follows immediately, and the item is back on its original
// grid — no backlog of stale slots is worked off against a device that is
// already too slow.
func TestTakeIfDue_DropsMissedSlots(t *testing.T) {
	at := func(ms int) time.Time { return testEpoch.Add(time.Duration(ms) * time.Millisecond) }
	it := &itemState{revisedSamplingRate: 100 * time.Millisecond, nextDue: at(100)}

	for _, step := range []struct {
		now     int
		due     bool
		nextDue int
	}{
		{99, false, 100},
		{100, true, 200},
		{230, true, 300},  // late by less than an interval: the grid is unaffected
		{290, false, 300}, // 60 ms after the previous read, and not due yet
		{305, true, 400},  // 75 ms after the previous read, but due
		{955, true, 900},  // five slots missed: one immediate catch-up ...
		{955, true, 1000}, // ... and then back on the grid
		{999, false, 1000},
	} {
		if got := it.takeIfDue(at(step.now)); got != step.due {
			t.Fatalf("at %d ms: due = %v, want %v", step.now, got, step.due)
		}
		if !it.nextDue.Equal(at(step.nextDue)) {
			t.Fatalf("at %d ms: next due at %v, want %d ms", step.now, it.nextDue.Sub(testEpoch), step.nextDue)
		}
	}
}

// timedReader records when each item was read, and how many calls it took.
type timedReader struct {
	clk   *clocktest.Fake
	calls int
	times map[string][]time.Time
}

func (r *timedReader) Read(_ context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	r.calls++
	for _, it := range items {
		r.times[it.Ref.ItemName] = append(r.times[it.Ref.ItemName], r.clk.Now())
	}
	return make([]backend.Result[backend.ItemSample], len(items)), nil
}

// TestPoll_ManyRatesAreReadTogether: the client chooses the sampling rates,
// and a thousand different ones used to cost 27 000 Read calls a minute
// where one rate costs 60. The number of calls must be bounded by the
// fastest item alone, and every item must still get its rate: one sample
// per period, none late, and none more than a tenth of a period early.
func TestPoll_ManyRatesAreReadTogether(t *testing.T) {
	const window = time.Minute
	for _, tc := range []struct {
		name     string
		rate     func(i int) time.Duration
		maxCalls int // within window
	}{
		{"500 rates", func(i int) time.Duration { return time.Duration(1000+2*i) * time.Millisecond }, 60 * earlyFraction},
		{"500 rates over a wide range", func(i int) time.Duration { return time.Duration(1000+74*i) * time.Millisecond }, 60 * earlyFraction},
		{"nearly equal", func(i int) time.Duration { return []time.Duration{1000, 1001, 1003}[i%3] * time.Millisecond }, 60 * earlyFraction},
		{"multiples", func(i int) time.Duration { return []time.Duration{1000, 2000, 4000}[i%3] * time.Millisecond }, 60},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := clocktest.New(testEpoch)
			r := &timedReader{clk: fake, times: map[string][]time.Time{}}
			m := newTestManager(r, fake, Config{ReapInterval: time.Hour})
			defer shutdownManager(t, m)
			reqs := make([]CreateItemRequest, 500)
			for i := range reqs {
				reqs[i] = item(fmt.Sprint(i), tc.rate(i))
			}
			res, err := m.Create(context.Background(), CreateRequest{ReturnValuesOnReply: true, Items: reqs, SubscriptionPingRate: time.Hour})
			if err != nil {
				t.Fatalf("Create: %v", err)
			}
			r.calls = 0
			fake.Advance(window)

			if r.calls > tc.maxCalls {
				t.Errorf("%d Read calls in %v, want at most %d", r.calls, window, tc.maxCalls)
			}
			t.Logf("%d Read calls per minute", r.calls/int(window/time.Minute))
			for i := range reqs {
				rate := tc.rate(i)
				if got := res.Items[i].RevisedSamplingRate; got != rate {
					t.Fatalf("item %d was promised %v, want %v", i, got, rate)
				}
				times := r.times[fmt.Sprint(i)][1:] // without Create's own read
				if want := int((window-time.Second)/rate) + 1; len(times) < want || len(times) > want+1 {
					t.Fatalf("item at %v was sampled %d times, want %d or one more", rate, len(times), want)
				}
				for n, at := range times {
					due := testEpoch.Add(time.Second + time.Duration(n)*rate)
					if at.After(due) || due.Sub(at) > rate/earlyFraction {
						t.Fatalf("item at %v: sample %d was taken %v before it was due", rate, n, due.Sub(at))
					}
				}
			}
		})
	}
}

// partialFailReader fails every Read that includes ref.
type partialFailReader struct {
	*fakeReader
	ref  backend.ItemRef
	fail bool
}

func (r *partialFailReader) Read(ctx context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	results, err := r.fakeReader.Read(ctx, items)
	for _, it := range items {
		if r.fail && it.Ref == r.ref {
			return nil, context.DeadlineExceeded
		}
	}
	return results, err
}

// TestPoll_FailedReadAffectsOnlyTheItemsRead: only the items that were due
// — and therefore part of the failed read — report the failure.
func TestPoll_FailedReadAffectsOnlyTheItemsRead(t *testing.T) {
	fake := clocktest.New(testEpoch)
	fast, slow := backend.ItemRef{ItemName: "Fast"}, backend.ItemRef{ItemName: "Slow"}
	r := &partialFailReader{fakeReader: newFakeReader(), ref: fast}
	r.Set(fast, xmlda.NewInt32(1))
	r.Set(slow, xmlda.NewInt32(1))
	m := newTestManager(r, fake, Config{ReapInterval: time.Hour})
	defer shutdownManager(t, m)
	res, err := m.Create(context.Background(), CreateRequest{ReturnValuesOnReply: true, Items: []CreateItemRequest{
		{Ref: fast, ClientItemHandle: "fast", RequestedSamplingRate: time.Second},
		{Ref: slow, ClientItemHandle: "slow", RequestedSamplingRate: 10 * time.Second},
	}})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	fake.Advance(time.Second) // both items' first tick
	r.fail = true
	fake.Advance(time.Second) // only the fast item is due

	got, err := m.PolledRefresh(context.Background(), RefreshRequest{Handles: []Handle{res.Handle}})
	if err != nil {
		t.Fatalf("PolledRefresh: %v", err)
	}
	if len(got.Subscriptions) != 1 || len(got.Subscriptions[0].Items) != 1 {
		t.Fatalf("got %+v, want exactly the fast item", got.Subscriptions)
	}
	if it := got.Subscriptions[0].Items[0]; it.Ref != fast || it.ResultID != xmlda.ErrTimedOut || it.HaveSample {
		t.Errorf("got %+v, want the fast item with E_TIMEDOUT and no sample", it)
	}
}
