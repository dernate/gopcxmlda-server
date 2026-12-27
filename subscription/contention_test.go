package subscription

import (
	"fmt"
	"testing"
	"time"
)

// These tests are about suspects of several subscriptions, which share the
// slots for tests and the limit on all polls.

// healthyFailing counts the items that report an error although they are
// not in dead.
func healthyFailing(t *testing.T, m *Manager, dead map[string]bool, handles ...Handle) int {
	t.Helper()
	n := 0
	for _, h := range handles {
		for name, code := range conditions(t, m, h) {
			if !code.IsZero() && !dead[name] {
				n++
			}
		}
	}
	return n
}

// TestSuspects_NotStarvedByOtherSubscriptions: the backend honours its
// context. Dead items of other subscriptions are retried for ever, and
// every retry takes a whole timeout. The 999 healthy neighbours of an item
// that dies must not have to stand in line behind them.
func TestSuspects_NotStarvedByOtherSubscriptions(t *testing.T) {
	const timeout = 200 * time.Millisecond
	for _, tc := range []struct{ others, polls, dead, within int }{
		{64, 32, 1, 40}, {200, 32, 1, 60}, {200, 32, 5, 60}, {5, 1, 1, 60},
	} {
		t.Run(fmt.Sprintf("others=%d polls=%d dead=%d", tc.others, tc.polls, tc.dead), func(t *testing.T) {
			r := newSlowDevice(false)
			r.honours = true
			m := newSlowManager(t, r, timeout, tc.polls)
			var others []string
			for i := range tc.others {
				others = append(others, fmt.Sprint("other", i))
				subscribe(t, m, item(others[i], timeout))
			}
			items, names, dead := manyItems(1000, 5*timeout, every(1000, tc.dead))
			h := subscribe(t, m, items...)
			r.set(0, others...)
			time.Sleep(time.Duration(5+tc.others/tc.polls) * timeout)

			r.set(0, names...)
			eventually(t, 20*timeout, "the hung read", func() bool { return healthyFailing(t, m, dead, h) > 0 })
			start := time.Now()
			for healthyFailing(t, m, dead, h) > 0 {
				if time.Since(start) > time.Duration(tc.within)*timeout {
					t.Fatalf("%d healthy items are still failing after %d timeouts", healthyFailing(t, m, dead, h), tc.within)
				}
				time.Sleep(timeout / 10)
			}
			t.Logf("cleared after %.1f timeouts", float64(time.Since(start))/float64(timeout))
		})
	}
}
