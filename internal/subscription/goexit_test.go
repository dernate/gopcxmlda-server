package subscription

import (
	"context"
	"runtime"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

type exitingWatcher struct{ *fakeReader }

func (exitingWatcher) WatchItems(context.Context, []backend.WatchRequest) (<-chan backend.ChangeEvent, error) {
	runtime.Goexit()
	return nil, nil
}

// TestGoexit_InWatchItems: Subscribe must not wait for a goroutine that has
// ended. The clock stands still, so it would for ever.
func TestGoexit_InWatchItems(t *testing.T) {
	r := newFakeReader()
	ref := backend.ItemRef{ItemName: "a"}
	r.Set(ref, xmlda.NewInt32(1))
	clk := clocktest.New(testEpoch)
	m := newTestManager(exitingWatcher{r}, clk, Config{ReapInterval: time.Hour})
	defer shutdownManager(t, m)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res, err := m.Create(ctx, CreateRequest{Items: []CreateItemRequest{{Ref: ref, RequestedSamplingRate: time.Second}}, ReturnValuesOnReply: true})
	if err != nil || ctx.Err() != nil {
		t.Fatalf("Create: %v, %v", err, ctx.Err())
	}
	r.Set(ref, xmlda.NewInt32(2))
	clk.Advance(time.Second)
	got, err := m.PolledRefresh(context.Background(), RefreshRequest{Handles: []Handle{res.Handle}})
	if err != nil || len(got.Subscriptions) != 1 {
		t.Errorf("got %+v, %v, want the change found by polling", got, err)
	}
}
