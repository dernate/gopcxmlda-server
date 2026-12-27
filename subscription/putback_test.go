package subscription

import (
	"context"
	"errors"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/telemetry"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

var errLost = errors.New("connection reset")

type dropCounter struct {
	telemetry.Metrics
	dropped int
}

func (c *dropCounter) IncDroppedSamples(n int) { c.dropped += n }

// TestPolledRefreshFunc_PutsBackWhatIsNotDelivered covers what settle has to
// reconcile: the limits, what arrived during the delivery, and the reference
// a deadband is measured from. Values are listed oldest first, "!" marks
// S_DATAQUEUEOVERFLOW.
func TestPolledRefreshFunc_PutsBackWhatIsNotDelivered(t *testing.T) {
	const other = 1000 // values from here on are the other subscription's
	for name, tc := range map[string]struct {
		cfg            Config
		unbuffered     bool
		deadband       float64
		all            bool    // the refresh that fails is a ReturnAllItems
		delivered      []int32 // by an earlier refresh
		before, during []int32
		cancel         bool // the subscription, during the delivery
		want           string
		overflow       bool
		dropped        int
	}{
		"nothing new":             {before: []int32{1, 2}, want: "1 2"},
		"new ones go behind":      {before: []int32{1, 2}, during: []int32{3}, want: "1 2 3"},
		"over the item's limit":   {cfg: Config{MaxBufferedSamplesPerItem: 3}, before: []int32{1, 2, 3}, during: []int32{4, 5}, want: "!3 4 5", overflow: true, dropped: 2},
		"no room at all":          {cfg: Config{MaxBufferedSamplesPerItem: 2}, before: []int32{1, 2}, during: []int32{3, 4}, want: "!3 4", overflow: true, dropped: 2},
		"overflow reported again": {cfg: Config{MaxBufferedSamplesPerItem: 2}, before: []int32{1, 2, 3}, want: "!2 3", overflow: true, dropped: 1},
		// The undelivered samples keep their slots, so it is the other
		// subscription that has to make do with one.
		"budget taken": {cfg: Config{MaxTotalBufferedSamples: 2}, before: []int32{1, 2}, during: []int32{other, other + 1}, want: "1 2", overflow: true, dropped: 1},
		// 3 has no slot but is kept, being the latest value; 4 replaces it,
		// and 1 makes room for it.
		"budget taken, something new": {cfg: Config{MaxTotalBufferedSamples: 2}, before: []int32{1, 2}, during: []int32{3, 4}, want: "!2 4", overflow: true, dropped: 2},
		"unbuffered":                  {unbuffered: true, before: []int32{1, 2}, want: "2"},
		"unbuffered, something new":   {unbuffered: true, before: []int32{1, 2}, during: []int32{3}, want: "3"},
		// 105 is within 10 % of 100, 112 of 105 but not of 100.
		"deadband":                       {deadband: 10, all: true, before: []int32{100, 105}, during: []int32{112}, want: "100 112"},
		"deadband, unchanged":            {deadband: 10, all: true, before: []int32{100, 105}, want: "100"},
		"deadband, nothing else pending": {deadband: 10, all: true, delivered: []int32{100}, before: []int32{105}, during: []int32{112}, want: "112"},
		// The band is around what the client has seen, 100, until it has seen
		// something else.
		"deadband, there and back":  {deadband: 10, all: true, delivered: []int32{100}, before: []int32{105}, during: []int32{112, 104}, want: "112"},
		"deadband, one more change": {deadband: 10, all: true, delivered: []int32{100}, before: []int32{105}, during: []int32{112, 130}, want: "112 130"},
		"cancelled":                 {cfg: Config{MaxTotalBufferedSamples: 9}, before: []int32{1, 2}, cancel: true},
	} {
		t.Run(name, func(t *testing.T) {
			r, fake, metrics := newFakeReader(), clocktest.New(testEpoch), &dropCounter{Metrics: telemetry.NoopMetrics()}
			tc.cfg.ReapInterval = time.Hour
			m := NewManager(backend.Backend{Reader: r, Properties: euRange(100)}, fake, nil, metrics, tc.cfg)
			t.Cleanup(func() { shutdownManager(t, m) })
			create := func(name string, buffering bool) Handle {
				r.Set(backend.ItemRef{ItemName: name}, xmlda.NewInt32(0))
				return subscribe(t, m, CreateItemRequest{Ref: backend.ItemRef{ItemName: name}, RequestedSamplingRate: time.Second,
					Deadband: tc.deadband, EnableBuffering: buffering})
			}
			h, otherH := create("it", !tc.unbuffered), create("other", true)
			feed := func(vs []int32) {
				for _, v := range vs {
					name := "it"
					if v >= other {
						name = "other"
					}
					r.Set(backend.ItemRef{ItemName: name}, xmlda.NewInt32(v))
					fake.Advance(time.Second)
				}
			}

			if feed(tc.delivered); tc.delivered != nil {
				if _, err := m.PolledRefresh(context.Background(), RefreshRequest{Handles: []Handle{h}}); err != nil {
					t.Fatal(err)
				}
			}
			feed(tc.before)
			err := m.PolledRefreshFunc(context.Background(), RefreshRequest{Handles: []Handle{h}, ReturnAllItems: tc.all}, func(*RefreshResult) error {
				feed(tc.during)
				if tc.cancel {
					m.Cancel(h)
				}
				return errLost
			})
			if err != nil {
				t.Fatal(err)
			}
			if metrics.dropped != tc.dropped {
				t.Errorf("%d samples counted as dropped, want %d", metrics.dropped, tc.dropped)
			}
			res, err := m.PolledRefresh(context.Background(), RefreshRequest{Handles: []Handle{h, otherH}})
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, s := range res.Subscriptions {
				if s.Handle != h {
					continue
				}
				for _, it := range s.Items {
					v, _ := it.Sample.Value.Int32()
					mark := ""
					if it.ResultID == xmlda.SuccessDataQueueOverflow {
						mark = "!"
					}
					got = append(got, mark+strconv.Itoa(int(v)))
				}
			}
			if s := strings.Join(got, " "); s != tc.want || res.DataBufferOverflow != tc.overflow {
				t.Errorf("the next refresh returned %q (overflow %v), want %q (%v)", s, res.DataBufferOverflow, tc.want, tc.overflow)
			}
			if n := m.budget.count(); n != 0 {
				t.Errorf("%d budget slots are held for empty buffers", n)
			}
		})
	}
}

// TestReduce_ToTheLatest: only what a delivered reply left out counts as dropped,
// and a condition is not hidden by the overflow mark.
func TestReduce_ToTheLatest(t *testing.T) {
	r, fake, metrics := newFakeReader(), clocktest.New(testEpoch), &dropCounter{Metrics: telemetry.NoopMetrics()}
	m := NewManager(backend.Backend{Reader: r}, fake, nil, metrics, Config{ReapInterval: time.Hour})
	t.Cleanup(func() { shutdownManager(t, m) })
	var items []CreateItemRequest
	for _, name := range []string{"twice", "once", "never", "fails"} {
		r.Set(backend.ItemRef{ItemName: name}, xmlda.NewInt32(0))
		items = append(items, CreateItemRequest{Ref: backend.ItemRef{ItemName: name}, RequestedSamplingRate: time.Second, EnableBuffering: true})
	}
	h := subscribe(t, m, items...)
	r.Set(backend.ItemRef{ItemName: "twice"}, xmlda.NewInt32(1))
	r.Set(backend.ItemRef{ItemName: "fails"}, xmlda.NewInt32(1))
	fake.Advance(time.Second)
	r.Set(backend.ItemRef{ItemName: "twice"}, xmlda.NewInt32(2))
	r.Set(backend.ItemRef{ItemName: "once"}, xmlda.NewInt32(1))
	r.SetNotFound(backend.ItemRef{ItemName: "fails"})
	fake.Advance(time.Second)

	for _, delivered := range []bool{false, true} {
		err := m.PolledRefreshFunc(context.Background(), RefreshRequest{Handles: []Handle{h}}, func(res *RefreshResult) error {
			size := func(RefreshItemResult) int64 { return 1 }
			if !res.Reduce(0, size) || res.Reduce(0, size) {
				t.Error("Reduce must have an effect once")
			}
			got := map[string]xmlda.ErrorCode{}
			for _, it := range res.Subscriptions[0].Items {
				got[it.Ref.ItemName] = it.ResultID
			}
			if len(got) != 3 || len(res.Subscriptions[0].Items) != 3 || !res.DataBufferOverflow ||
				got["twice"] != xmlda.SuccessDataQueueOverflow || !got["once"].IsZero() || !got["fails"].IsError() {
				t.Errorf("got %+v", res)
			}
			if !delivered {
				return errLost
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if want := map[bool]int{true: 2}[delivered]; metrics.dropped != want {
			t.Errorf("delivered=%v: %d samples counted as dropped, want %d", delivered, metrics.dropped, want)
		}
	}
}

// TestPolledRefreshFunc_DeliveredValueIsTheNewReference: once the client has
// a value from a ReturnAllItems refresh, a deadband is measured from it,
// beginning with what the item came to during the delivery.
func TestPolledRefreshFunc_DeliveredValueIsTheNewReference(t *testing.T) {
	for during, want := range map[int32]int{94: 1, 97: 0} { // 94 is within 10 of 100, but not of the 105 sent
		r, fake := newFakeReader(), clocktest.New(testEpoch)
		m := newRangedManager(r, fake, Config{ReapInterval: time.Hour})
		ref := backend.ItemRef{ItemName: "it"}
		set := func(v int32) { r.Set(ref, xmlda.NewInt32(v)); fake.Advance(time.Second) }
		r.Set(ref, xmlda.NewInt32(100))
		h := subscribe(t, m, CreateItemRequest{Ref: ref, RequestedSamplingRate: time.Second, Deadband: 10, EnableBuffering: true})
		set(105)
		if err := m.PolledRefreshFunc(context.Background(), RefreshRequest{Handles: []Handle{h}, ReturnAllItems: true},
			func(*RefreshResult) error { set(during); return nil }); err != nil {
			t.Fatal(err)
		}
		res, err := m.PolledRefresh(context.Background(), RefreshRequest{Handles: []Handle{h}})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Subscriptions) != want {
			t.Errorf("from 105 to %d: %d changes reported, want %d", during, len(res.Subscriptions), want)
		}
		shutdownManager(t, m)
	}
}

// TestPolledRefreshFunc_SamplesBeingSentCountAgainstTheBudget: a client that
// does not read must not get to hold samples that no limit covers.
func TestPolledRefreshFunc_SamplesBeingSentCountAgainstTheBudget(t *testing.T) {
	for _, tc := range []struct {
		err    error
		cancel bool
		after  int64
	}{{nil, false, 0}, {errLost, false, 3}, {nil, true, 0}, {errLost, true, 0}} {
		r, fake := newFakeReader(), clocktest.New(testEpoch)
		m := newTestManager(r, fake, Config{ReapInterval: time.Hour, MaxTotalBufferedSamples: 5})
		ref := backend.ItemRef{ItemName: "it"}
		r.Set(ref, xmlda.NewInt32(0))
		h := subscribe(t, m, CreateItemRequest{Ref: ref, RequestedSamplingRate: time.Second, EnableBuffering: true})
		for v := range int32(3) {
			r.Set(ref, xmlda.NewInt32(v+1))
			fake.Advance(time.Second)
		}
		if err := m.PolledRefreshFunc(context.Background(), RefreshRequest{Handles: []Handle{h}}, func(*RefreshResult) error {
			if tc.cancel {
				m.Cancel(h)
			}
			if n := m.budget.count(); n != 3 {
				t.Errorf("%+v: %d slots taken during the delivery, want 3", tc, n)
			}
			return tc.err
		}); err != nil {
			t.Fatal(err)
		}
		if n := m.budget.count(); n != tc.after {
			t.Errorf("%+v: %d slots taken after the delivery, want %d", tc, n, tc.after)
		}
		shutdownManager(t, m)
	}
}

// TestPolledRefreshFunc_OnlyAnAnswerKeepsTheSubscription: a subscription may
// end when its ping rate "has elapsed since the last response to a refresh
// service call" (§2.5.4). A fault is a response, a lost reply is not.
func TestPolledRefreshFunc_OnlyAnAnswerKeepsTheSubscription(t *testing.T) {
	for name, tc := range map[string]struct {
		deliver error
		alive   bool
	}{
		"delivered": {nil, true},
		"faulted":   {ErrFaulted, true},
		"lost":      {errLost, false},
	} {
		t.Run(name, func(t *testing.T) {
			r, fake := newFakeReader(), clocktest.New(testEpoch)
			m := newTestManager(r, fake, Config{ReapInterval: time.Second, ReapGraceMultiplier: 1})
			defer shutdownManager(t, m)
			ref := backend.ItemRef{ItemName: "it"}
			r.Set(ref, xmlda.NewInt32(1))
			res, err := m.Create(context.Background(), CreateRequest{ReturnValuesOnReply: true, Items: []CreateItemRequest{{Ref: ref}}, SubscriptionPingRate: 10 * time.Second})
			if err != nil {
				t.Fatal(err)
			}
			seconds := func(n int) {
				for range n {
					fake.Advance(time.Second)
				}
			}
			seconds(5)
			err = m.PolledRefreshFunc(context.Background(), RefreshRequest{Handles: []Handle{res.Handle}}, func(*RefreshResult) error {
				seconds(4) // the time of the answer counts, not of the request
				return tc.deliver
			})
			if err != nil {
				t.Fatal(err)
			}
			seconds(9) // 18 after the Subscribe, 13 after the request, 9 after the answer
			if alive := m.Count() == 1; alive != tc.alive {
				t.Errorf("subscription alive: %v, want %v", alive, tc.alive)
			}
			if seconds(3); m.Count() != 0 {
				t.Error("the subscription is still there, 12 s after the last answer")
			}
		})
	}
}

// TestPolledRefreshFunc_NothingWaitsDuringTheDelivery: the goroutines that
// watch several subscriptions during the hold and the wait are not needed
// any more, and a delivery may take minutes.
func TestPolledRefreshFunc_NothingWaitsDuringTheDelivery(t *testing.T) {
	r := newFakeReader()
	m := NewManager(backend.Backend{Reader: r}, nil, nil, nil, Config{ReapInterval: time.Hour})
	defer shutdownManager(t, m)
	ref := backend.ItemRef{ItemName: "it"}
	r.Set(ref, xmlda.NewInt32(1))
	for _, cancelled := range []bool{false, true} {
		handles := []Handle{subscribe(t, m, item("it", time.Hour)), subscribe(t, m, item("it", time.Hour))}
		hold := time.Now()
		if cancelled { // both, which ends the hold
			hold = hold.Add(time.Hour)
			s := m.subs[handles[0]]
			go func() {
				for !s.isBusy() {
					time.Sleep(time.Millisecond)
				}
				time.Sleep(20 * time.Millisecond)
				m.Cancel(handles[0])
				m.Cancel(handles[1])
			}()
		}
		err := m.PolledRefreshFunc(context.Background(), RefreshRequest{Handles: handles, HoldTime: &hold, WaitTime: time.Millisecond},
			func(res *RefreshResult) error {
				if (len(res.InvalidHandles) == 2) != cancelled {
					t.Errorf("invalid handles: %v", res.InvalidHandles)
				}
				eventually(t, 10*time.Second, "the watching goroutines to end", func() bool {
					buf := make([]byte, 1<<20)
					stacks := string(buf[:runtime.Stack(buf, true)])
					return !strings.Contains(stacks, "subscription.fanIn") && !strings.Contains(stacks, "subscription.allClosed")
				})
				return nil
			})
		if err != nil {
			t.Fatal(err)
		}
	}
}

// TestPolledRefresh_AbandonedCallIsNoAnswer: the same for a client that is
// gone before there is anything to deliver.
func TestPolledRefresh_AbandonedCallIsNoAnswer(t *testing.T) {
	r, fake := newFakeReader(), clocktest.New(testEpoch)
	m := newTestManager(r, fake, Config{ReapInterval: time.Hour})
	defer shutdownManager(t, m)
	ref := backend.ItemRef{ItemName: "it"}
	r.Set(ref, xmlda.NewInt32(1))
	h := subscribe(t, m, item("it", time.Hour))
	fake.Advance(time.Second)
	for name, hold := range map[string]time.Duration{"holding": time.Hour, "waiting": 0} {
		ctx, cancel := context.WithCancel(context.Background())
		until := fake.Now().Add(hold)
		done := make(chan error, 1)
		go func() {
			_, err := m.PolledRefresh(ctx, RefreshRequest{Handles: []Handle{h}, HoldTime: &until, WaitTime: time.Hour})
			done <- err
		}()
		eventually(t, 10*time.Second, "the refresh to begin", func() bool { return m.subs[h].isBusy() })
		fake.Advance(time.Millisecond) // ends a hold of 0
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("%s: %v", name, err)
		}
		if at := m.subs[h].lastPolledAt; !at.Equal(testEpoch) {
			t.Errorf("%s: the abandoned call counts as answered, at %v", name, at)
		}
	}
}
