package subscription

import (
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
)

// The tests here pin what the server does with pushed events where that is not
// what the specification says. They are not the behaviour to aim for: whoever
// changes it changes these tests with it, and the documentation that lists the
// limitations.

// pushedAndRefreshed sends events for one item, that was last read at t100 with
// the value 1, and returns what the next refresh delivers.
func pushedAndRefreshed(t *testing.T, rate time.Duration, buffering bool, events ...backend.ItemSample) string {
	t.Helper()
	r := &laggingReader{reads: []backend.ItemSample{at(1, 100)}, ch: make(chan backend.ChangeEvent)}
	// The clock stands still: no event is a sampling period after another, and
	// the item is not read again after a drop.
	m := newTestManager(r, clocktest.New(testEpoch), Config{ReapInterval: time.Hour})
	t.Cleanup(func() { shutdownManager(t, m) })
	h := createOneItem(t, m, tableRef, rate, buffering)
	drained := drainPoint(t, m, h, r)
	for _, s := range events {
		r.ch <- push(s)
	}
	drained()
	return refreshAsTable(t, m, h, false)
}

// TestPush_Deviation_EventsAreNotPutInOrderOfTime pins a DEVIATION from
// REQ-BUFFER-002: "The server is required to return values for any particular
// item in chronological order" (p.18). Pushed events are delivered in the order
// in which they arrive, whatever their timestamps say. Only one that is older
// than the server's last read of the item is dropped, and only until one that is
// not has arrived (admitEvent). Whether to keep it like that is for the owner of
// the project to decide.
func TestPush_Deviation_EventsAreNotPutInOrderOfTime(t *testing.T) {
	got := pushedAndRefreshed(t, time.Second, true,
		at(2, 50),  // older than the read: dropped
		at(3, 110), // not older: from here on the read is no floor any more
		at(4, 105), // older than the one before: delivered after it
		at(5, 60),  // older than the read, too: delivered now
		at(6, 100),
	)
	if want := "3, t110; 4, t105; 5, t60; 6, t100"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// TestPush_Deviation_EventsAreNotThinnedToTheSamplingRate pins a DEVIATION
// from REQ-SUBSCRIPTION-019: "the client should only expect values at the
// negotiated SamplingRate" (p.16), servers are expected to "deliver values in
// which the interval between timestamps is as close to the SamplingRate as
// possible" (p.17), and of a value of an exception based item the note on p.20
// says: "If Sampling Rate for B101=2, then this value would not be returned".
// Pushed events are not thinned: keeping to the rate is up to the backend (WatchRequest).
func TestPush_Deviation_EventsAreNotThinnedToTheSamplingRate(t *testing.T) {
	for name, tc := range map[string]struct {
		buffering bool
		want      string
	}{
		"buffering": {true, "2, t101; 3, t102; 4, t103"},
		// At most one value per refresh (p.17), the latest one.
		"no buffering": {false, "4, t103"},
	} {
		t.Run(name, func(t *testing.T) {
			// Three changes within 3 s, at a rate of one a minute.
			if got := pushedAndRefreshed(t, time.Minute, tc.buffering, at(2, 101), at(3, 102), at(4, 103)); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}
