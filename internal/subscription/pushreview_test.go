package subscription

import (
	"testing"
	"testing/synctest"
	"time"
)

// TestPush_ItemThatChangesFasterThanItIsRead: a device clock is set back by an
// hour, or one event is stamped 2099, while the item changes every 100 ms and a
// Read needs longer than that. There is always an event that came late while
// the read was under way, which the read must not be held against: it would
// never count, and the client would get nothing for as long as the clock takes
// to catch up.
func TestPush_ItemThatChangesFasterThanItIsRead(t *testing.T) {
	for _, stamp2099 := range []bool{false, true} {
		name := "clock set back"
		if stamp2099 {
			name = "one stamp of 2099"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				d := newCountingDevice()
				d.latency = 150 * time.Millisecond
				c := newWatchingClient(t, d, "a")
				defer shutdownManager(t, c.m)

				const changes, every = 600, 100 * time.Millisecond
				var actions []action
				for i := 1; i <= changes; i++ {
					at := time.Duration(i) * every
					actions = append(actions, action{at, func() {
						if i == 100 && !stamp2099 {
							d.mu.Lock()
							d.offset = -time.Hour
							d.mu.Unlock()
						}
						sample := d.set("a", float64(i))
						if i == 100 && stamp2099 {
							sample.Timestamp = time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)
						}
						d.send("a", sample)
					}})
				}
				for at := 33 * time.Millisecond; at < changes*every+5*time.Second; at += time.Second {
					actions = append(actions, action{at, c.refresh})
				}
				run(actions)

				// Those of the period in which the read is waited for are
				// missing, the others come.
				if got := c.delivered("a"); got < changes-20 {
					t.Errorf("%d of %d changes delivered", got, changes)
				}
				if got := c.last("a"); got != changes {
					t.Errorf("the last value is %v, want %d", got, changes)
				}
			})
		})
	}
}
