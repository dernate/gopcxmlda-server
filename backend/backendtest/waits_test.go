package backendtest

import (
	"testing"
	"time"
)

// shortWaits keeps the backends that never answer from costing seconds each.
func shortWaits(t *testing.T) {
	old := []time.Duration{cancelWait, applyWait, watchEventWait}
	cancelWait, applyWait, watchEventWait = 500*time.Millisecond, 100*time.Millisecond, 500*time.Millisecond
	t.Cleanup(func() { cancelWait, applyWait, watchEventWait = old[0], old[1], old[2] })
}
