package subscription

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// deviceReader is a backend whose samples carry the time they were read.
type deviceReader struct {
	clk *clocktest.Fake
	mu  sync.Mutex
	v   float64
}

func (r *deviceReader) set(v float64) { r.mu.Lock(); defer r.mu.Unlock(); r.v = v }

func (r *deviceReader) sample() backend.ItemSample {
	r.mu.Lock()
	defer r.mu.Unlock()
	return backend.ItemSample{Value: xmlda.NewFloat64(r.v), Quality: xmlda.NewGoodQuality(), Timestamp: r.clk.Now()}
}

func (r *deviceReader) Read(_ context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	out := make([]backend.Result[backend.ItemSample], len(items))
	for i := range items {
		out[i].Value = r.sample()
	}
	return out, nil
}

// exceptionReader is a deviceReader that pushes its changes.
type exceptionReader struct {
	*deviceReader
	ch    chan backend.ChangeEvent
	reads atomic.Int32
}

func (r *exceptionReader) Read(ctx context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	defer r.reads.Add(1)
	return r.deviceReader.Read(ctx, items)
}

func (r *exceptionReader) WatchItems(context.Context, []backend.WatchRequest) (<-chan backend.ChangeEvent, error) {
	return r.ch, nil
}

var tableRef = backend.ItemRef{ItemName: "Item"}

// push sends the device's present value and waits until it has arrived.
func (r *exceptionReader) push(t *testing.T, m *Manager, h Handle) {
	t.Helper()
	sample := r.sample()
	r.ch <- backend.ChangeEvent{Ref: tableRef, Sample: sample}
	m.mu.RLock()
	it := m.subs[h].items[0]
	m.mu.RUnlock()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(100 * time.Microsecond) {
		it.mu.Lock()
		arrived := it.cached.Timestamp.Equal(sample.Timestamp)
		it.mu.Unlock()
		if arrived {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the pushed change never arrived")
		}
	}
}

func renderSeconds(ts time.Time) string { return fmt.Sprintf("t%v", ts.Sub(testEpoch).Seconds()) }

// refreshAsTable renders a refresh's entries as the specification's table
// does: "value, t<second>".
func refreshAsTable(t *testing.T, m *Manager, h Handle, all bool) string {
	t.Helper()
	res, err := m.PolledRefresh(context.Background(), RefreshRequest{Handles: []Handle{h}, ReturnAllItems: all})
	if err != nil {
		t.Fatalf("PolledRefresh: %v", err)
	}
	var cells []string
	for _, s := range res.Subscriptions {
		for _, it := range s.Items {
			if !it.HaveSample {
				cells = append(cells, it.ResultID.Local)
				continue
			}
			v, _ := it.Sample.Value.Float64()
			cells = append(cells, fmt.Sprintf("%v, %s", v, renderSeconds(it.Sample.Timestamp)))
		}
	}
	return strings.Join(cells, "; ")
}

// TestPolledRefresh_SpecTimestampTable reproduces §2.5.5's two tables
// (p. 20) cell by cell: F101 is sampled every 2 s, B101 is exception
// based, and both are refreshed every 2 s — with and without buffering
// ("BE"), with and without ReturnAllItems.
func TestPolledRefresh_SpecTimestampTable(t *testing.T) {
	f101 := map[int]float64{0: 2, 2: 2, 4: 5, 6: 10, 8: 10, 10: 11}
	b101 := map[int]float64{0: 1, 3: 3, 5: 6, 7: 9, 9: 10, 10: 5}

	for _, tc := range []struct {
		name           string
		exception, all bool
		be             bool
		want           []string // the refreshes at t2, t4, t6, t8, t10
	}{
		{name: "F101", want: []string{"", "5, t4", "10, t6", "", "11, t10"}},
		{name: "B101", exception: true, want: []string{"", "3, t3", "6, t5", "9, t7", "5, t10"}},
		{name: "F101 BE", be: true, want: []string{"", "5, t4", "10, t6", "", "11, t10"}},
		{name: "B101 BE", exception: true, be: true, want: []string{"", "3, t3", "6, t5", "9, t7", "10, t9; 5, t10"}},

		{name: "F101 ReturnAllItems", all: true, want: []string{"2, t2", "5, t4", "10, t6", "10, t8", "11, t10"}},
		{name: "B101 ReturnAllItems", exception: true, all: true, want: []string{"1, t2", "3, t3", "6, t5", "9, t7", "5, t10"}},
		{name: "F101 BE ReturnAllItems", be: true, all: true, want: []string{"2, t2", "5, t4", "10, t6", "10, t8", "11, t10"}},
		{name: "B101 BE ReturnAllItems", exception: true, be: true, all: true,
			want: []string{"1, t2", "3, t3", "6, t5", "9, t7", "10, t9; 5, t10"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := clocktest.New(testEpoch)
			dev := &deviceReader{clk: fake}
			ex := &exceptionReader{deviceReader: dev, ch: make(chan backend.ChangeEvent)}
			var reader backend.Reader = dev
			values := f101
			if tc.exception {
				reader, values = ex, b101
			}
			dev.set(values[0])
			m := newTestManager(reader, fake, Config{ReapInterval: time.Hour})
			defer shutdownManager(t, m)
			h := createOneItem(t, m, tableRef, 2*time.Second, tc.be)
			// The engine reads once more when the watch is in place; let
			// that happen at t0, before the device moves on.
			if tc.exception {
				eventually(t, 5*time.Second, "the read after the watch is in place", func() bool { return ex.reads.Load() >= 2 })
			}

			var got []string
			for sec := 1; sec <= 10; sec++ {
				if v, ok := values[sec]; ok {
					dev.set(v) // before the tick, so a poll at this second sees it
				}
				fake.Advance(time.Second)
				if _, ok := values[sec]; ok && tc.exception {
					ex.push(t, m, h)
				}
				if sec%2 == 0 {
					got = append(got, refreshAsTable(t, m, h, tc.all))
				}
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("refreshes at t2, t4, t6, t8, t10:\n got %q\nwant %q", got, tc.want)
			}
		})
	}
}

// TestPolledRefresh_ReturnAllItemsIsCurrent covers what the table leaves
// out: polls more frequent than refreshes, and a deadband. §3.6.1 (p. 63):
// "return with all current values (and any buffered values if
// EnableBuffering) ignoring the change status of the items".
func TestPolledRefresh_ReturnAllItemsIsCurrent(t *testing.T) {
	for _, tc := range []struct {
		name     string
		be       bool
		deadband float64
		samples  []float64 // one per second, from t1 on
		want     string
		// afterwards: one more sample, then a refresh for changes only.
		next     float64
		wantNext string
	}{
		{name: "change confirmed by a later poll", samples: []float64{5, 5, 5}, want: "5, t3", next: 5},
		{name: "change confirmed by a later poll, buffered", be: true, samples: []float64{4, 5, 5}, want: "4, t1; 5, t2", next: 5},
		{name: "within the deadband", deadband: 10, samples: []float64{104, 108}, want: "108, t2", next: 109},
		{name: "within the deadband, buffered", be: true, deadband: 10, samples: []float64{120, 125}, want: "120, t1; 125, t2", next: 126},
		// The value returned is what the next deadband comparison starts
		// from: 117 is 9 away from the 108 the client has, 120 is 12.
		{name: "deadband counts from the value returned", deadband: 10, samples: []float64{108}, want: "108, t1", next: 117},
		{name: "deadband exceeded from the value returned", deadband: 10, samples: []float64{108}, want: "108, t1", next: 120, wantNext: "120, t2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := clocktest.New(testEpoch)
			dev := &deviceReader{clk: fake, v: 100}
			m := newRangedManager(dev, fake, Config{ReapInterval: time.Hour})
			defer shutdownManager(t, m)
			res, err := m.Create(context.Background(), CreateRequest{ReturnValuesOnReply: true, Items: []CreateItemRequest{{
				Ref: tableRef, RequestedSamplingRate: time.Second, EnableBuffering: tc.be, Deadband: tc.deadband,
			}}})
			if err != nil {
				t.Fatalf("Create: %v", err)
			}
			for _, v := range tc.samples {
				dev.set(v)
				fake.Advance(time.Second)
			}
			if got := refreshAsTable(t, m, res.Handle, true); got != tc.want {
				t.Errorf("ReturnAllItems: got %q, want %q", got, tc.want)
			}
			dev.set(tc.next)
			fake.Advance(time.Second)
			if got := refreshAsTable(t, m, res.Handle, false); got != tc.wantNext {
				t.Errorf("next refresh for changes: got %q, want %q", got, tc.wantNext)
			}
		})
	}
}

// TestPolledRefresh_ReturnAllItems_ErrorReportedOnce: the item's present
// condition is the newest buffered entry, so it must not be repeated.
func TestPolledRefresh_ReturnAllItems_ErrorReportedOnce(t *testing.T) {
	fake := clocktest.New(testEpoch)
	r := newFakeReader()
	r.Set(tableRef, xmlda.NewFloat64(1))
	m := newTestManager(r, fake, Config{ReapInterval: time.Hour})
	defer shutdownManager(t, m)
	h := createOneItem(t, m, tableRef, time.Second, true)
	r.SetNotFound(tableRef)
	fake.Advance(2 * time.Second)
	for range 2 {
		if got := refreshAsTable(t, m, h, true); got != xmlda.ErrUnknownItemName.Local {
			t.Errorf("got %q, want the condition exactly once", got)
		}
	}
}
