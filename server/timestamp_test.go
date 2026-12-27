package server

import (
	"strings"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestZeroTimestamp: a backend that sets no timestamp must not have the
// client told that the value dates from the year 1. The value itself is good.
func TestZeroTimestamp(t *testing.T) {
	for name, ts := range map[string]time.Time{
		"zero":               {},
		"zero, another zone": time.Time{}.In(time.FixedZone("", 3600)),
		"year 0":             testEpoch.AddDate(-2024, 0, 0),
	} {
		be, _, _ := newMinimalBackend()
		be.Reader = sampleReader{backend.ItemSample{Value: xmlda.NewInt32(5), Quality: xmlda.NewGoodQuality(), Timestamp: ts}}
		log := &recordingLogger{}
		h := newTestHandler(t, be, Config{}, clock.Real{})
		h.log = log
		for op, got := range readAndSubscribe(t, h) {
			if got.Timestamp != nil || got.Value == nil || !got.ResultID.IsZero() {
				t.Errorf("%s, %s: Timestamp %v, Value %v, ResultID %v; want only the value", name, op, got.Timestamp, got.Value, got.ResultID)
			}
		}
		if logged := strings.Join(log.Lines(), "\n"); strings.Count(logged, "no usable timestamp") != 1 {
			t.Errorf("%s: want one log entry per handler:\n%s", name, logged)
		}
	}
}
