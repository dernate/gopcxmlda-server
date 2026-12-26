package server

import (
	"strings"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/xmlda"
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

// TestPolledRefresh_ReductionKeepsWhatFits: 20 changes of 3 KB and 20 tiny
// ones do not fit into 60,000 bytes. The reply was 4,305 bytes, with the
// latest value of each subscription only.
func TestPolledRefresh_ReductionKeepsWhatFits(t *testing.T) {
	const limit = 60_000
	h, r, fake, handles := undeliveredSetup(t, Config{MaxResponseBytes: limit}, "Large", "Small")
	for i := range 20 {
		letter := string(rune('a' + i))
		r.Set(backend.ItemRef{ItemName: "Large"}, xmlda.NewString(letter+strings.Repeat("v", 3000)))
		r.Set(backend.ItemRef{ItemName: "Small"}, xmlda.NewString(letter))
		fake.Advance(time.Second)
	}
	raw := readBody(t, postSOAP(t, h, refreshBody("false", handles...)))
	if len(raw) > limit || len(raw) < limit-3500 {
		t.Errorf("the reply has %d bytes: it should use the limit of %d but for less than one change", len(raw), limit)
	}
	got := decodeResponseFrom[xmlda.SubscriptionPolledRefreshResponse](t, raw)
	s := texts(t, got)
	large, small, _ := strings.Cut(s, "t")
	if small != "abcdefghijklmnopqrst" {
		t.Errorf("the small subscription lost changes: %q", small)
	}
	if !strings.HasPrefix(large, "!") || !strings.HasSuffix("abcdefghijklmnopqrs", large[1:]) || !got.DataBufferOverflow {
		t.Errorf("large subscription: %q (overflow %v), want its latest changes, marked", large, got.DataBufferOverflow)
	}
}
