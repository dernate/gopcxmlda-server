package subscription

import (
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestPolledRefresh_WaitTimeWithoutHoldTime_IsIgnored: "This attribute is
// optional. If HoldTime is missing, then WaitTime is ignored." (§3.6.1, p.62,
// on HoldTime.) The clock does not move, so a refresh that waits does not
// return.
func TestPolledRefresh_WaitTimeWithoutHoldTime_IsIgnored(t *testing.T) {
	fake := clocktest.New(testEpoch)
	r := newFakeReader()
	ref := backend.ItemRef{ItemName: "Item1"}
	r.Set(ref, xmlda.NewInt32(1))
	m := newTestManager(r, fake, longPollCfg())
	defer shutdownManager(t, m)
	handle := createOneItem(t, m, ref, time.Hour, false)

	call := awaitRefresh(t, callRefreshAsync(m, RefreshRequest{Handles: []Handle{handle}, WaitTime: time.Minute}))
	if call.err != nil || len(call.result.Subscriptions) != 0 {
		t.Fatalf("got %+v, %v; want an answer without changes", call.result, call.err)
	}
}
