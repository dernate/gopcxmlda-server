package server

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock"
)

// TestBackendPanic_AfterItWasGivenUp: nobody waits for such a call any more,
// so the log is the only place that can tell of the panic.
func TestBackendPanic_AfterItWasGivenUp(t *testing.T) {
	be, _, _ := newRWBackend(t)
	release := make(chan struct{})
	be.Reader = funcReader(func(context.Context, []backend.ReadRequestItem) (readResults, error) {
		<-release
		panic("driver gone")
	})
	h := newTestHandler(t, be, Config{StatusCacheTTL: time.Hour}, clock.Real{})
	// BackendTimeout is for the server state as well. If fetching that took
	// too long, the answer would be the same, but there would be no Read.
	postSOAP(t, h, getStatusRequestBody("c"))
	h.cfg.BackendTimeout = 20 * time.Millisecond
	log := &recordingLogger{}
	h.log = log
	if f := decodeFault(t, postSOAP(t, h, readRequestBody([]string{"A"}))); f == nil || f.Code.Local != "E_TIMEDOUT" {
		t.Fatalf("got %+v, want E_TIMEDOUT", f)
	}
	panics := func() (n int) {
		for _, line := range log.Lines() {
			if strings.HasPrefix(line, "ERROR ") && strings.Contains(line, "driver gone") && strings.Contains(line, "operation Read") && strings.Contains(line, "latepanic_test.go") {
				n++
			}
		}
		return n
	}
	if panics() != 0 {
		t.Fatal("logged before it happened")
	}
	close(release)
	waitFor(t, "the panic is logged", eventually, func() bool { return panics() > 0 })
	if n := panics(); n != 1 {
		t.Errorf("logged %d times, want once: %q", n, log.Lines())
	}
}
