package subscription

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/telemetry"
)

// warnings records what is logged about dropped events, a line each with its
// arguments as key=value.
type warnings struct {
	telemetry.Logger
	mu    sync.Mutex
	lines []string
}

func (w *warnings) Warn(msg string, kv ...any) {
	if !strings.Contains(msg, "pushed event was dropped") {
		return
	}
	for i := 0; i+1 < len(kv); i += 2 {
		v := kv[i+1]
		if at, ok := v.(time.Time); ok {
			v = at.Sub(testEpoch) // as the table of this package has times
		}
		msg += fmt.Sprintf(" %v=%v", kv[i], v)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.lines = append(w.lines, msg)
}

func (w *warnings) logged() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.lines...)
}

// TestPush_DroppedEventIsLogged: an event that is older than what the client
// has of its item is lost to it, so it is logged: the item, the two timestamps
// and how far the event is behind. Those that follow are counted.
func TestPush_DroppedEventIsLogged(t *testing.T) {
	log := &warnings{Logger: telemetry.NoopLogger()}
	r := &laggingReader{reads: []backend.ItemSample{at(1, 100)}, ch: make(chan backend.ChangeEvent)}
	m := NewManager(backend.Backend{Reader: r, Properties: euRange(100)}, clocktest.New(testEpoch), log, telemetry.NoopMetrics(), Config{ReapInterval: time.Hour})
	h := createOneItem(t, m, tableRef, time.Second, true)
	drained := drainPoint(t, m, h, r)

	// Admitted ones: at the time of the read, and after it.
	r.ch <- push(at(2, 100))
	r.ch <- push(at(3, 101))
	drained()
	if got := log.logged(); len(got) != 0 {
		t.Fatalf("logged for admitted events: %q", got)
	}
	shutdownManager(t, m)

	log = &warnings{Logger: telemetry.NoopLogger()}
	r = &laggingReader{reads: []backend.ItemSample{at(1, 100)}, ch: make(chan backend.ChangeEvent)}
	m = NewManager(backend.Backend{Reader: r, Properties: euRange(100)}, clocktest.New(testEpoch), log, telemetry.NoopMetrics(), Config{ReapInterval: time.Hour})
	h = createOneItem(t, m, tableRef, time.Second, true)
	drained = drainPoint(t, m, h, r)
	for i := range 5 {
		r.ch <- push(at(float64(2+i), 3))
	}
	drained()
	want := fmt.Sprintf("handle=%s itemPath=%s itemName=%s eventTimestamp=3s deliveredTimestamp=1m40s behind=1m37s", h.Short(), tableRef.ItemPath, tableRef.ItemName)
	if got := log.logged(); len(got) != 1 || !strings.HasSuffix(got[0], want) {
		t.Fatalf("logged %q, want one line ending in %q", got, want)
	}
	res, err := m.PolledRefresh(context.Background(), RefreshRequest{Handles: []Handle{h}})
	if err != nil {
		t.Fatalf("PolledRefresh: %v", err)
	}
	for _, sub := range res.Subscriptions {
		if len(sub.Items) != 0 {
			t.Errorf("got %d items: a dropped event is not to reach the client", len(sub.Items))
		}
	}
	// Nothing was purged from a buffer: the flag, which is about that
	// (§3.6.2, p.65), stays unset. The warning is all that tells of the loss.
	if res.DataBufferOverflow {
		t.Error("DataBufferOverflow is set for an event dropped for its timestamp")
	}
	// The others are counted, and the count is logged at the end at the latest.
	shutdownManager(t, m)
	if got := log.logged(); len(got) != 2 || !strings.Contains(got[1], "count=4 ") {
		t.Errorf("logged %q, want a second line with the count of the other 4", got)
	}
}
