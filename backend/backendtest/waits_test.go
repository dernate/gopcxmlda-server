package backendtest

import (
	"testing"
	"time"
)

// shortWaits keeps the backends that never answer from costing seconds each.
func shortWaits(t *testing.T) {
	old := []time.Duration{unrevisedWait, callWait, laterWait, cancelWait, applyWait, watchEventWait}
	unrevisedWait = time.Second
	callWait, laterWait = time.Second, 50*time.Millisecond
	cancelWait, applyWait, watchEventWait = 500*time.Millisecond, 100*time.Millisecond, 500*time.Millisecond
	t.Cleanup(func() {
		unrevisedWait, callWait, laterWait, cancelWait, applyWait, watchEventWait = old[0], old[1], old[2], old[3], old[4], old[5]
	})
}
