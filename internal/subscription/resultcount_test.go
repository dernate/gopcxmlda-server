package subscription

import (
	"context"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// miscountReader returns extra results too many, or too few if negative.
type miscountReader struct {
	*fakeReader
	extra int
}

func (r *miscountReader) Read(ctx context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	out, err := r.fakeReader.Read(ctx, items)
	if r.extra < 0 {
		// The first ones are missing, so that every other is shifted.
		return out[min(-r.extra, len(out)):], err
	}
	return append(out, make([]backend.Result[backend.ItemSample], r.extra)...), err
}

// TestWrongResultCount_FailsEveryItem: results are matched to items by
// position, so with a wrong number of them any item may have got another
// one's value. None can be trusted.
func TestWrongResultCount_FailsEveryItem(t *testing.T) {
	names := []string{"a", "b", "c"}
	for _, extra := range []int{-1, 1, -3} {
		setup := func(t *testing.T) (*miscountReader, *Manager, *clocktest.Fake, *logCounter) {
			r := &miscountReader{fakeReader: newFakeReader()}
			for i, n := range names {
				r.Set(backend.ItemRef{ItemName: n}, xmlda.NewInt32(int32(i)))
			}
			log, fake := newLogCounter(), clocktest.New(testEpoch)
			m := NewManager(backend.Backend{Reader: r}, fake, log, nil, Config{ReapInterval: time.Hour})
			t.Cleanup(func() { shutdownManager(t, m) })
			return r, m, fake, log
		}
		reqs := make([]CreateItemRequest, len(names))
		for i, n := range names {
			reqs[i] = item(n, time.Second)
		}

		t.Run("Create", func(t *testing.T) {
			r, m, _, log := setup(t)
			r.extra = extra
			res, err := m.Create(context.Background(), CreateRequest{Items: reqs, ReturnValuesOnReply: true})
			if err != nil {
				t.Fatalf("extra=%d: %v", extra, err)
			}
			if res.Handle != "" || m.Count() != 0 {
				t.Errorf("extra=%d: a subscription was created", extra)
			}
			for _, it := range res.Items {
				if it.ResultID != xmlda.ErrFail || it.HaveSample {
					t.Errorf("extra=%d: item %s reports %v (value: %v), want E_FAIL and no value", extra, it.ClientItemHandle, it.ResultID, it.HaveSample)
				}
			}
			if log.count("wrong number of results") != 1 {
				t.Errorf("extra=%d: logged %q", extra, log.lines)
			}
		})
		t.Run("poll", func(t *testing.T) {
			r, m, fake, log := setup(t)
			h := subscribe(t, m, reqs...)
			r.extra = extra
			fake.Advance(3 * time.Second)
			for name, code := range conditions(t, m, h) {
				if code != xmlda.ErrFail {
					t.Errorf("extra=%d: item %s reports %v, want E_FAIL", extra, name, code)
				}
			}
			if n := log.count("wrong number of results"); n != 1 {
				t.Errorf("extra=%d: logged %d times in three polls, want once", extra, n)
			}
			r.extra = 0
			fake.Advance(time.Second)
			for name, code := range conditions(t, m, h) {
				if !code.IsZero() {
					t.Errorf("extra=%d: item %s still reports %v", extra, name, code)
				}
			}
		})
	}

	t.Run("re-read of watched items", func(t *testing.T) {
		m := newTestManager(newFakeReader(), clocktest.New(testEpoch), Config{ReapInterval: time.Hour})
		defer shutdownManager(t, m)
		r := &miscountReader{fakeReader: newFakeReader(), extra: -1}
		m.backend.Reader = r
		s := &subState{ctx: context.Background(), callGate: newCallGate("", 24, 18, 0, 0), pushed: true, mgr: m,
			drainEnded: make(chan struct{})}
		items := []*itemState{{ref: backend.ItemRef{ItemName: "a"}}, {ref: backend.ItemRef{ItemName: "b"}}}
		m.pollItems(s, items)
		for _, it := range items {
			if it.haveLast || len(it.buffer) != 0 || !it.lastResultID.IsZero() {
				t.Errorf("item %s got something of results that cannot be matched", it.ref.ItemName)
			}
		}
		if s.rereads.Load() != 1 {
			t.Error("the read was not dealt with")
		}
	})
}
