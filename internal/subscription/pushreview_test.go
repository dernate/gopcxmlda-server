package subscription

import (
	"context"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// What follows are situations in which the reading of watched items after late
// events once went wrong. Each says how many of an item's changes reach the
// client, after how many Reads (Subscribe's and that after the watch are two of
// them), and which value it has in the end.

// scenario is a device whose item a counts its changes, one each every.
type scenario struct {
	every   time.Duration
	changes int
	// transit is how long an event takes, lag how far the clock that stamps
	// them is behind that of Read, latency how long a Read takes.
	transit, lag, latency time.Duration
	// setBackAt and stampedAt are the numbers of the changes before which the
	// device's clock is set back by an hour, and whose event is stamped 2099.
	setBackAt, stampedAt int
	// lateOf is an item one of whose events comes late, after 10 s.
	lateOf string
}

type outcome struct {
	delivered, reads int
	last             float64
}

func (s scenario) run(t *testing.T) (got outcome) {
	synctest.Test(t, func(t *testing.T) {
		d := newCountingDevice()
		d.latency = s.latency
		c := newWatchingClient(t, d, "a", "b")
		defer shutdownManager(t, c.m)
		time.Sleep(100*time.Millisecond + s.latency)

		var actions []action
		add := func(at time.Duration, do func()) { actions = append(actions, action{at, do}) }
		for i := 1; i <= s.changes; i++ {
			at := time.Duration(i) * s.every
			var sample = d.sample(0, time.Time{})
			add(at, func() {
				if i == s.setBackAt {
					d.mu.Lock()
					d.offset = -time.Hour
					d.mu.Unlock()
				}
				sample = d.set("a", float64(i))
				sample.Timestamp = sample.Timestamp.Add(-s.lag)
				if i == s.stampedAt {
					sample.Timestamp = time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)
				}
			})
			// A microsecond, so that no event falls on a read or a refresh.
			add(at+s.transit+time.Microsecond, func() { d.send("a", sample) })
		}
		if s.lateOf != "" {
			add(10*time.Second+50*time.Millisecond, func() {
				d.send(s.lateOf, d.sample(0, d.now().Add(-time.Hour)))
			})
		}
		end := time.Duration(s.changes)*s.every + s.transit + 3*time.Minute
		for at := 33 * time.Millisecond; at < end; at += time.Second {
			add(at, c.refresh)
		}
		run(actions)
		got = outcome{c.delivered("a"), d.readCount(), c.last("a")}
	})
	return got
}

func TestPush_ReadingAfterLateEvents(t *testing.T) {
	const ms = time.Millisecond
	// steady is 60 s of changes, ten a second.
	steady := func(s scenario) scenario {
		s.every, s.changes, s.latency = 100*ms, 600, 20*ms
		return s
	}
	for _, tc := range []struct {
		name string
		scenario
		want outcome
	}{
		// A device clock that is set back, or one stamp far in the future,
		// while the item changes faster than a Read answers.
		{"clock set back, Read takes no time", scenario{every: 100 * ms, changes: 600, latency: 0, setBackAt: 100}, outcome{590, 3, 600}},
		{"clock set back, Read takes 20 ms", scenario{every: 100 * ms, changes: 600, latency: 20 * ms, setBackAt: 100}, outcome{590, 3, 600}},
		{"clock set back, Read takes 0.55 s", scenario{every: 100 * ms, changes: 600, latency: 550 * ms, setBackAt: 100}, outcome{585, 3, 600}},
		{"clock set back", scenario{every: 100 * ms, changes: 600, latency: 150 * ms, setBackAt: 100}, outcome{589, 3, 600}},
		{"one stamp of 2099", scenario{every: 100 * ms, changes: 600, latency: 150 * ms, stampedAt: 100}, outcome{589, 3, 600}},
		// One clock, events 1.5 s under way and in order: one of them late,
		// of another item or of this one, costs nothing.
		{"under way, none late", steady(scenario{transit: 1500 * ms}), outcome{600, 2, 600}},
		{"under way, another item late", steady(scenario{transit: 1500 * ms, lateOf: "b"}), outcome{600, 3, 600}},
		{"under way, one of its own late", steady(scenario{transit: 1500 * ms, lateOf: "a"}), outcome{600, 2, 600}},
		// Events whose clock is behind that of Read. The read after the watch
		// is ahead of the first ones.
		{"not behind", scenario{every: 100 * ms, changes: 60, latency: 20 * ms}, outcome{60, 2, 60}},
		{"0.2 s behind", scenario{every: 100 * ms, changes: 60, latency: 20 * ms, lag: 200 * ms}, outcome{60, 2, 60}},
		{"0.5 s behind", scenario{every: 100 * ms, changes: 60, latency: 20 * ms, lag: 500 * ms}, outcome{57, 2, 60}},
		{"1.5 s behind", scenario{every: 100 * ms, changes: 60, latency: 20 * ms, lag: 1500 * ms}, outcome{42, 3, 60}},
		{"1 min behind", scenario{every: 100 * ms, changes: 60, latency: 20 * ms, lag: time.Minute}, outcome{3, 5, 60}},
		{"1 h behind, changing for 10 min", scenario{every: 100 * ms, changes: 6000, latency: 20 * ms, lag: time.Hour}, outcome{15, 17, 6000}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.run(t); got != tc.want {
				t.Errorf("%d changes delivered, %d reads, last value %v; want %d, %d and %v",
					got.delivered, got.reads, got.last, tc.want.delivered, tc.want.reads, tc.want.last)
			}
		})
	}
}

// TestPush_LateEventDuringARead: an event of a clock that is behind comes late
// while the read after an earlier one is under way, and the read after it fails.
// The read that was under way does not have what the second event was about, so
// that the failed one must be made again.
func TestPush_LateEventDuringARead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newCountingDevice()
		c := newWatchingClient(t, d, "a")
		defer shutdownManager(t, c.m)
		time.Sleep(20 * time.Second)

		// Subscribe's read and that after the watch are 1 and 2. The third is
		// made a period after the first event, and takes half a second.
		d.mu.Lock()
		d.latency, d.failRead = 500*time.Millisecond, 4
		d.mu.Unlock()
		send := func(v float64) {
			sample := d.set("a", v)
			sample.Timestamp = sample.Timestamp.Add(-30 * time.Second)
			d.send("a", sample)
		}
		send(1)
		time.Sleep(1200 * time.Millisecond)
		if n := d.readCount(); n != 3 {
			t.Fatalf("%d reads, want the third to be under way", n)
		}
		send(2)
		time.Sleep(time.Hour)
		c.refresh()
		if got, reads := c.last("a"), d.readCount(); got != 2 || reads != 5 {
			t.Errorf("the client has %v after %d reads, want 2 after 5", got, reads)
		}
	})
}

// TestItem_IgnoredReadKeepsTheLaterLateEvent: a read that is older than what is
// known of the item and began before any late event is ignored. A late event
// that came while it was under way stays for the next read, which may then
// take the item's time back.
func TestItem_IgnoredReadKeepsTheLaterLateEvent(t *testing.T) {
	m := newTestManager(newFakeReader(), clocktest.New(testEpoch), Config{ReapInterval: time.Hour})
	defer shutdownManager(t, m)
	it := &itemState{enableBuffering: true, haveLast: true, last: at(1, 100), cached: at(1, 100),
		newest: at(1, 100).Timestamp, floor: at(1, 100).Timestamp}
	read := func(v float64, sec int) time.Time {
		_, setBack := it.reread(backend.Result[backend.ItemSample]{Value: at(v, sec)}, 10, m.budget, m.metrics, comparisons{})
		return setBack
	}

	it.begin(testEpoch)
	it.late, it.lates = at(0, 50).Timestamp, it.lates+1 // while it is under way
	if setBack := read(2, 10); !setBack.IsZero() {
		t.Fatal("the read after the watch took the item's time back, though no event was late when it began")
	}
	it.begin(testEpoch)
	if setBack := read(3, 60); setBack.IsZero() {
		t.Error("the read that began after the late event was ignored")
	}
}

// TestPush_ReadWaitsTheItemsOwnPeriod: the read after a late event, and the
// back-off of those that late events follow, go by the sampling period of the
// item itself, not by the shortest of its subscription. The back-off ends at
// verifyCap. An item whose period is longer than that is read one period after
// each late event: the cap limits only how far the back-off stretches the time
// from the last read, never the period that passes after an event.
func TestPush_ReadWaitsTheItemsOwnPeriod(t *testing.T) {
	const s = time.Second
	for _, tc := range []struct {
		name   string
		period time.Duration
		// want are the times from the first late event to the first read
		// made for one, and from each such read to the next.
		want []time.Duration
	}{
		{"10 s beside 1 s", 10 * s, []time.Duration{10 * s, 20 * s, 40 * s, 60 * s, 60 * s}},
		{"3 min, longer than the cap", 3 * time.Minute, []time.Duration{180 * s, 180 * s, 180 * s}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				d := newCountingDevice()
				m := NewManager(backend.Backend{Reader: d}, bubbleClock{}, nil, nil, Config{ReapInterval: 100 * time.Hour})
				defer shutdownManager(t, m)
				_, err := m.Create(context.Background(), CreateRequest{ReturnValuesOnReply: true, Items: []CreateItemRequest{
					{Ref: backend.ItemRef{ItemName: "fast"}, ClientItemHandle: "fast", RequestedSamplingRate: s},
					{Ref: backend.ItemRef{ItemName: "slow"}, ClientItemHandle: "slow", RequestedSamplingRate: tc.period},
				}})
				if err != nil {
					t.Fatalf("Create: %v", err)
				}
				time.Sleep(5 * s)
				before, fast := len(d.readsOf("slow")), len(d.readsOf("fast"))
				late := func() { d.send("slow", d.sample(0, time.Now().Add(-time.Hour))) }

				last := time.Now()
				late()
				var got []time.Duration
				for seen := before; len(got) < len(tc.want); {
					time.Sleep(100 * time.Millisecond)
					if reads := d.readsOf("slow"); len(reads) > seen {
						got = append(got, reads[seen].Sub(last).Round(s))
						last, seen = reads[seen], len(reads)
						late()
					}
					if time.Since(last) > time.Hour {
						t.Fatalf("no further read in an hour, after %v", got)
					}
				}
				if !slices.Equal(got, tc.want) {
					t.Errorf("the reads came after %v, want %v", got, tc.want)
				}
				if n := len(d.readsOf("fast")); n != fast {
					t.Errorf("%d reads of the other item, which had no late event", n-fast)
				}
			})
		})
	}
}

// TestPush_PolledSubscriptionKeepsItsTimer: in a subscription that was never
// watched, the poll timer is pollTick's business alone. The end of a suspect's
// test (readOver), which arms it for watched items, leaves it as it is.
func TestPush_PolledSubscriptionKeepsItsTimer(t *testing.T) {
	r := newFakeReader()
	r.Set(tableRef, xmlda.NewInt32(1))
	m := newTestManager(r, clocktest.New(testEpoch), Config{ReapInterval: time.Hour})
	defer shutdownManager(t, m)
	h := createOneItem(t, m, tableRef, time.Second, true)
	m.mu.Lock()
	s := m.subs[h]
	m.mu.Unlock()
	s.mu.Lock()
	s.armed = false // as between a tick and its end
	s.mu.Unlock()
	m.readOver(s)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.armed {
		t.Error("the end of a suspect's test has armed the poll timer of a subscription that was never watched")
	}
}
