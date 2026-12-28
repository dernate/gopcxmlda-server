package subscription

import (
	"context"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestCreate_OwedValuesAreInTheBudget: what the first refresh is to deliver
// counts like any other buffered sample, and is given back with it, with the
// subscription, and by a Subscribe that fails.
func TestCreate_OwedValuesAreInTheBudget(t *testing.T) {
	fake, r := clocktest.New(testEpoch), newFakeReader()
	m := newTestManager(r, fake, Config{ReapInterval: time.Hour, MaxTotalBufferedSamples: 10, MaxConcurrentSubscriptions: 2})
	defer shutdownManager(t, m)
	create := func() (Handle, error) {
		var reqs []CreateItemRequest
		for _, name := range []string{"a", "b", "c"} {
			r.Set(backend.ItemRef{ItemName: name}, xmlda.NewInt32(1))
			reqs = append(reqs, CreateItemRequest{Ref: backend.ItemRef{ItemName: name}, RequestedSamplingRate: time.Second, EnableBuffering: true})
		}
		res, err := m.Create(context.Background(), CreateRequest{Items: reqs})
		return res.Handle, err
	}
	count := func(what string, want int64) {
		t.Helper()
		if n := m.budget.count(); n != want {
			t.Errorf("%s: %d slots taken, want %d", what, n, want)
		}
	}
	first, err := create()
	if err != nil {
		t.Fatal(err)
	}
	count("one subscription", 3)
	second, err := create()
	if err != nil {
		t.Fatal(err)
	}
	count("two subscriptions", 6)
	if _, err := create(); err == nil {
		t.Fatal("a third subscription was created")
	}
	count("after a refused one", 6)
	res, err := m.PolledRefresh(context.Background(), RefreshRequest{Handles: []Handle{first}})
	if err != nil || len(res.Subscriptions) != 1 || len(res.Subscriptions[0].Items) != 3 || res.DataBufferOverflow {
		t.Errorf("the first refresh: %+v, %v", res, err)
	}
	count("after a refresh", 3)
	m.Cancel(second)
	count("after cancelling the other", 0)
}

// TestPolledRefresh_OwedValueEndsTheWait: the first refresh has something to
// report, so there is nothing to wait for after the HoldTime.
func TestPolledRefresh_OwedValueEndsTheWait(t *testing.T) {
	r, ref := newFakeReader(), backend.ItemRef{ItemName: "a"}
	r.Set(ref, xmlda.NewInt32(1))
	m := NewManager(backend.Backend{Reader: r}, nil, nil, nil, Config{ReapInterval: time.Hour})
	defer shutdownManager(t, m)
	created, err := m.Create(context.Background(), CreateRequest{Items: []CreateItemRequest{{Ref: ref, RequestedSamplingRate: time.Hour}}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	hold := time.Now()
	res, err := m.PolledRefresh(ctx, RefreshRequest{Handles: []Handle{created.Handle}, HoldTime: &hold, WaitTime: time.Hour})
	if err != nil || len(res.Subscriptions) != 1 {
		t.Errorf("%+v, %v", res, err)
	}
}
