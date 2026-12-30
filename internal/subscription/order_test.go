package subscription

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// laggingReader is a backend whose events lag behind its Read, as with a
// publishing interval: the test decides when they arrive.
type laggingReader struct {
	mu    sync.Mutex
	reads []backend.ItemSample // what successive Reads return; the last one stays
	n     int
	ch    chan backend.ChangeEvent
}

func (r *laggingReader) Read(_ context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]backend.Result[backend.ItemSample], len(items))
	for i := range out {
		out[i].Value = r.reads[min(r.n, len(r.reads)-1)]
	}
	r.n++
	return out, nil
}

func (r *laggingReader) count() int { r.mu.Lock(); defer r.mu.Unlock(); return r.n }

func (r *laggingReader) WatchItems(context.Context, []backend.WatchRequest) (<-chan backend.ChangeEvent, error) {
	return r.ch, nil
}

// at is a sample taken at second sec, or without a timestamp if negative.
func at(v float64, sec int) backend.ItemSample {
	s := backend.ItemSample{Value: xmlda.NewFloat64(v), Quality: xmlda.NewGoodQuality()}
	if sec >= 0 {
		s.Timestamp = testEpoch.Add(time.Duration(sec) * time.Second)
	}
	return s
}

func push(s backend.ItemSample) backend.ChangeEvent {
	return backend.ChangeEvent{Ref: tableRef, Sample: s}
}

// TestPush_LaggingEventsStayInOrder: §2.5.4 (p. 18), "values for any
// specific item must be ordered by time for that item". The read made once
// the watch is in place can be ahead of the events still on their way;
// those must neither follow it nor repeat it.
func TestPush_LaggingEventsStayInOrder(t *testing.T) {
	broken := backend.ChangeEvent{Ref: tableRef, Err: errors.New("watch broke")}
	brokenAt := func(sec int) backend.ChangeEvent {
		e := broken
		e.Sample.Timestamp = testEpoch.Add(time.Duration(sec) * time.Second)
		return e
	}
	for _, tc := range []struct {
		name   string
		reads  []backend.ItemSample // Subscribe's own, the one after the watch
		events []backend.ChangeEvent
		// What the client gets for: the re-read, then each event, with a
		// refresh after every one.
		want []string
		// atOnce is what one refresh returns after all of them, buffered, if
		// that is not the entries of want one after the other: the events are
		// then put in the order of their times, and nothing older than what
		// the client has is dropped before it has had anything newer.
		atOnce string
	}{
		{"behind the re-read", []backend.ItemSample{at(1, 0), at(3, 2)},
			[]backend.ChangeEvent{push(at(2, 1)), push(at(3, 2)), push(at(4, 3)), push(at(2, 4))},
			[]string{"3, t2", "", "", "4, t3", "2, t4"}, "2, t1; 3, t2; 4, t3; 2, t4"},
		{"behind Subscribe's read", []backend.ItemSample{at(3, 2)},
			[]backend.ChangeEvent{push(at(2, 1)), push(at(3, 2)), push(at(4, 3))},
			[]string{"", "", "", "4, t3"}, ""},
		// It is the re-read that lags behind: a cache, for example.
		{"re-read behind Subscribe's read", []backend.ItemSample{at(3, 2), at(1, 1)},
			[]backend.ChangeEvent{push(at(4, 3))},
			[]string{"", "4, t3"}, ""},
		// Neither is known to be the later one. Leaving the event out could
		// hide the item's present value for good.
		{"same timestamp, other value", []backend.ItemSample{at(1, 0), at(3, 2)},
			[]backend.ChangeEvent{push(at(4, 2))},
			[]string{"3, t2", "4, t2"}, ""},
		{"no timestamps", []backend.ItemSample{at(1, 0), at(3, 2)},
			[]backend.ChangeEvent{{Ref: tableRef, Sample: backend.ItemSample{Value: xmlda.NewFloat64(4), Quality: xmlda.NewGoodQuality(), Timestamp: time.Time{}}}},
			[]string{"3, t2", "4, no time"}, ""},
		{"old error", []backend.ItemSample{at(1, 0), at(3, 2)},
			[]backend.ChangeEvent{brokenAt(1), push(at(3, 2))},
			[]string{"3, t2", "", ""}, "E_FAIL; 3, t2"},
		// An error without a time has to be taken as current. The end of it
		// must then get through as well, with the newest value known.
		{"undated error, recovery behind the re-read", []backend.ItemSample{at(1, 0), at(3, 2)},
			[]backend.ChangeEvent{broken, push(at(2, 1)), push(at(4, 3))},
			[]string{"3, t2", "E_FAIL", "3, t2", "4, t3"}, "2, t1; 3, t2; E_FAIL; 3, t2; 4, t3"},
	} {
		for _, buffering := range []bool{true, false} {
			name := tc.name
			if buffering {
				name += ", buffered"
			}
			t.Run(name, func(t *testing.T) {
				r := &laggingReader{reads: tc.reads, ch: make(chan backend.ChangeEvent)}
				m := newTestManager(r, clocktest.New(testEpoch), Config{ReapInterval: time.Hour})
				defer shutdownManager(t, m)
				h := createOneItem(t, m, tableRef, time.Second, buffering)
				drained := drainPoint(t, m, h, r)

				var got []string
				drained()
				got = append(got, refreshAsTable(t, m, h, false))
				for _, ev := range tc.events {
					r.ch <- ev
					drained()
					got = append(got, refreshAsTable(t, m, h, false))
				}
				for i := range got {
					got[i] = strings.ReplaceAll(got[i], "t"+undated, "no time")
				}
				if strings.Join(got, " | ") != strings.Join(tc.want, " | ") {
					t.Errorf("after the re-read and each event: got %q, want %q", got, tc.want)
				}

				// All at once, only the buffer can tell them apart.
				if !buffering {
					return
				}
				r2 := &laggingReader{reads: tc.reads, ch: make(chan backend.ChangeEvent)}
				m2 := newTestManager(r2, clocktest.New(testEpoch), Config{ReapInterval: time.Hour})
				defer shutdownManager(t, m2)
				h2 := createOneItem(t, m2, tableRef, time.Second, true)
				drained = drainPoint(t, m2, h2, r2)
				drained()
				for _, ev := range tc.events {
					r2.ch <- ev
				}
				drained()
				var want []string
				for _, w := range tc.want {
					if w != "" {
						want = append(want, w)
					}
				}
				atOnce := tc.atOnce
				if atOnce == "" {
					atOnce = strings.Join(want, "; ")
				}
				all := strings.ReplaceAll(refreshAsTable(t, m2, h2, false), "t"+undated, "no time")
				if all != atOnce {
					t.Errorf("in one refresh: got %q, want %q", all, atOnce)
				}
			})
		}
	}
}

// undated is how refreshAsTable renders the zero time.
var undated = strings.TrimSpace(strings.TrimPrefix(renderSeconds(time.Time{}), "t"))

// drainPoint returns a function that waits until everything sent so far,
// and the re-read, has been applied.
func drainPoint(t *testing.T, m *Manager, h Handle, r *laggingReader) func() {
	t.Helper()
	eventually(t, 5*time.Second, "the read after the watch", func() bool { return r.count() >= 2 })
	eventually(t, 5*time.Second, "its result to be applied", func() bool {
		m.mu.RLock()
		defer m.mu.RUnlock()
		return m.subs[h].rereads.Load() >= 1
	})
	// The channel is unbuffered and events are applied one after another:
	// one for an unknown item is received only when the last is done.
	return func() { r.ch <- backend.ChangeEvent{Ref: backend.ItemRef{ItemName: "nobody"}} }
}

// TestPush_DroppedEventIsVerified: a source whose clock is behind the one
// that stamps its Read makes every event look old. The values must reach
// the client all the same, through another read.
func TestPush_DroppedEventIsVerified(t *testing.T) {
	fake := clocktest.New(testEpoch)
	r := &laggingReader{reads: []backend.ItemSample{at(1, 100), at(1, 100), at(2, 105)}, ch: make(chan backend.ChangeEvent)}
	m := newTestManager(r, fake, Config{ReapInterval: time.Hour})
	defer shutdownManager(t, m)
	h := createOneItem(t, m, tableRef, time.Second, true)
	drained := drainPoint(t, m, h, r)

	before := fake.PendingCount()
	r.ch <- push(at(2, 3))
	drained()
	if got := refreshAsTable(t, m, h, false); got != "" {
		t.Fatalf("got %q, want nothing that is older than what the client has", got)
	}
	waitForPending(t, fake, before+1)
	if n := r.count(); n != 2 {
		t.Fatalf("%d reads, want the verification to wait for one sampling period", n)
	}
	fake.Advance(time.Second)
	got := ""
	eventually(t, 5*time.Second, "the changed value", func() bool { got = refreshAsTable(t, m, h, false); return got != "" })
	if got != "2, t105" {
		t.Errorf("got %q, want the value of the verifying read", got)
	}
}

// itemFailReader is a laggingReader whose reads after the first report
// the item as broken.
type itemFailReader struct{ *laggingReader }

func (r itemFailReader) Read(ctx context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	first := r.count() == 0
	out, err := r.laggingReader.Read(ctx, items)
	if !first {
		for i := range out {
			out[i] = backend.Result[backend.ItemSample]{ResultID: xmlda.ErrFail}
		}
	}
	return out, err
}

// TestPush_RereadDoesNotReportErrors: whether a watched item is broken is
// for its watch to say, which will also say when it is not any more.
func TestPush_RereadDoesNotReportErrors(t *testing.T) {
	r := itemFailReader{&laggingReader{reads: []backend.ItemSample{at(1, 0)}, ch: make(chan backend.ChangeEvent)}}
	m := newTestManager(r, clocktest.New(testEpoch), Config{ReapInterval: time.Hour})
	defer shutdownManager(t, m)
	h := createOneItem(t, m, tableRef, time.Second, true)
	drainPoint(t, m, h, r.laggingReader)()
	if got := refreshAsTable(t, m, h, false); got != "" {
		t.Errorf("got %q, want no change", got)
	}
	r.ch <- push(at(2, 1))
	drainPoint(t, m, h, r.laggingReader)()
	if got := refreshAsTable(t, m, h, false); got != "2, t1" {
		t.Errorf("got %q, want the event after it", got)
	}
}
