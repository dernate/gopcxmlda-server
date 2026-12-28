package backendtest

import (
	"testing"
	"time"
)

// shortWaits keeps the backends that never answer from costing seconds each.
func shortWaits(t *testing.T) {
	old := []time.Duration{watchDrain, unrevisedWait, callWait, cancelWait, applyWait, watchEventWait}
	watchDrain, unrevisedWait = 20*time.Millisecond, time.Second
	callWait = time.Second
	cancelWait, applyWait, watchEventWait = 500*time.Millisecond, 40*time.Millisecond, 500*time.Millisecond
	t.Cleanup(func() {
		watchDrain, unrevisedWait, callWait, cancelWait, applyWait, watchEventWait = old[0], old[1], old[2], old[3], old[4], old[5]
	})
}
