package server

import (
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
)

// TestAnswerFetch_ReleasesTheLockFirst: whoever waits for the status may
// look at Stats as soon as it has the answer.
func TestAnswerFetch_ReleasesTheLockFirst(t *testing.T) {
	h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: newTestReader()}, Config{}, nil)
	h.statusLock <- struct{}{}
	done := make(chan statusFetch) // nobody receives yet
	go h.answerFetch(done, statusFetch{})
	select {
	case h.statusLock <- struct{}{}:
		<-h.statusLock
	case <-time.After(10 * time.Second):
		t.Error("the lock is still held while the answer is being sent")
	}
	<-done
}
