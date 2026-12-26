package subscription

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/telemetry"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

type dropCounter struct {
	telemetry.Metrics
	dropped int
}

func (c *dropCounter) IncDroppedSamples(n int) { c.dropped += n }

// TestPolledRefreshFunc_PutsBackWhatIsNotDelivered covers what putBack has to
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
		"budget partly taken":     {cfg: Config{MaxTotalBufferedSamples: 4}, before: []int32{1, 2, 3}, during: []int32{other, other + 1}, want: "!2 3", overflow: true, dropped: 1},
		"budget taken":            {cfg: Config{MaxTotalBufferedSamples: 2}, before: []int32{1, 2}, during: []int32{other, other + 1}, want: "!2", overflow: true, dropped: 1},
		"budget taken, something new": {cfg: Config{MaxTotalBufferedSamples: 2}, before: []int32{1, 2}, during: []int32{other, other + 1, 3},
			want: "!3", overflow: true, dropped: 2},
		"unbuffered":                {unbuffered: true, before: []int32{1, 2}, want: "2"},
		"unbuffered, something new": {unbuffered: true, before: []int32{1, 2}, during: []int32{3}, want: "3"},
		// 105 is within 10 % of 100, 112 of 105 but not of 100.
		"deadband":                       {deadband: 10, all: true, before: []int32{100, 105}, during: []int32{112}, want: "100 112"},
		"deadband, unchanged":            {deadband: 10, all: true, before: []int32{100, 105}, want: "100"},
		"deadband, nothing else pending": {deadband: 10, all: true, delivered: []int32{100}, before: []int32{105}, during: []int32{112}, want: "112"},
		"cancelled":                      {cfg: Config{MaxTotalBufferedSamples: 9}, before: []int32{1, 2}, cancel: true},
	} {
		t.Run(name, func(t *testing.T) {
			r, fake, metrics := newFakeReader(), clocktest.New(testEpoch), &dropCounter{Metrics: telemetry.NoopMetrics()}
			tc.cfg.ReapInterval = time.Hour
			m := NewManager(backend.Backend{Reader: r}, fake, nil, metrics, tc.cfg)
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
			err := m.PolledRefreshFunc(context.Background(), RefreshRequest{Handles: []Handle{h}, ReturnAllItems: tc.all}, func(*RefreshResult) bool {
				feed(tc.during)
				if tc.cancel {
					m.Cancel(h)
				}
				return false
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
		err := m.PolledRefreshFunc(context.Background(), RefreshRequest{Handles: []Handle{h}}, func(res *RefreshResult) bool {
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
			return delivered
		})
		if err != nil {
			t.Fatal(err)
		}
		if want := map[bool]int{true: 2}[delivered]; metrics.dropped != want {
			t.Errorf("delivered=%v: %d samples counted as dropped, want %d", delivered, metrics.dropped, want)
		}
	}
}
