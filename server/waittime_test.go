package server

import (
	"net/http"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestPolledRefresh_WaitTimeWithoutHoldTime: "This attribute is optional. If
// HoldTime is missing, then WaitTime is ignored." (§3.6.1, p.62, on
// HoldTime.) The reply comes although the clock stands still and nothing has
// changed.
func TestPolledRefresh_WaitTimeWithoutHoldTime(t *testing.T) {
	be, _, r := newRWBackend(t)
	r.Set(backend.ItemRef{ItemName: "A"}, xmlda.NewInt32(1))
	h := newTestHandler(t, be, Config{}, clocktest.New(testEpoch))
	sub := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, subscribeRequestBody("A", "CIH1", true)))
	if sub.ServerSubHandle == "" {
		t.Fatalf("no subscription: %+v", sub)
	}

	answered := make(chan *http.Response, 1)
	go func() { answered <- doPostSOAP(h, polledRefreshRequestBody(sub.ServerSubHandle, "", 60_000, false)) }()
	select {
	case resp := <-answered:
		got := decodeResponse[wire.SubscriptionPolledRefreshResponse](t, resp)
		for _, l := range got.RItemList {
			if len(l.Items) != 0 {
				t.Errorf("items %+v, want none: nothing changed", l.Items)
			}
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the refresh without a HoldTime waited")
	}
}
