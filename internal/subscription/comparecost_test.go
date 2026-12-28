package subscription

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/internal/valuecheck"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// longArray returns an array of numbers of any type; all but the last are the
// same in each.
func longArray(n int, last float64) xmlda.Value {
	a := make([]float64, n)
	a[n-1] = last
	return xmlda.NewArrayValue(xmlda.NewFloat64Array(a))
}

// TestComparing_DoesNotGrowWithDuplicates: a client that subscribes to the same
// large array many times must not have it compared as often. Polling 200 items
// of 50,000 elements took 6.8 s of CPU time.
func TestComparing_DoesNotGrowWithDuplicates(t *testing.T) {
	const items, elements = 100, 1000
	ref := backend.ItemRef{ItemName: "A"}
	quality := xmlda.NewGoodQuality()
	for _, deadband := range []float64{0, 10} {
		for _, tc := range []struct {
			name   string
			update func(m *Manager, s *subState, r *fakeReader, v xmlda.Value)
		}{
			{"poll", func(m *Manager, s *subState, r *fakeReader, v xmlda.Value) {
				r.Set(ref, v)
				m.pollItems(s, s.items)
			}},
			{"event", func(m *Manager, s *subState, _ *fakeReader, v xmlda.Value) {
				m.handlePushEvent(s, backend.ChangeEvent{Ref: ref, Sample: backend.ItemSample{Value: v, Quality: quality}},
					map[backend.ItemRef][]*itemState{ref: s.items})
			}},
		} {
			t.Run(fmt.Sprint(tc.name, " deadband ", deadband), func(t *testing.T) {
				r := newFakeReader()
				r.Set(ref, longArray(elements, 0))
				m := newRangedManager(r, clocktest.New(testEpoch), Config{ReapInterval: time.Hour})
				defer shutdownManager(t, m)
				req := CreateRequest{ReturnValuesOnReply: true}
				for range items {
					req.Items = append(req.Items, CreateItemRequest{Ref: ref, Deadband: deadband, EnableBuffering: true})
				}
				res, err := m.Create(context.Background(), req)
				if err != nil {
					t.Fatal(err)
				}
				s := m.subs[res.Handle]

				compared := 0
				count := func(n int) { compared += n }
				valuecheck.Compared.Store(&count)
				defer valuecheck.Compared.Store(nil)
				for i, v := range []struct {
					value xmlda.Value
					want  bool
				}{{longArray(elements, 0), false}, {longArray(elements, 20), true}, {longArray(elements, 40), true}} {
					compared = 0
					tc.update(m, s, r, v.value)
					if compared > elements {
						t.Errorf("value %d: %d elements compared for %d items, want at most %d", i, compared, items, elements)
					}
					for _, it := range s.items {
						if n := len(it.buffer); n != i {
							t.Fatalf("value %d: an item has %d changes, want %d", i, n, i)
						}
					}
				}

				// All items now have another array than the last they reported.
				tc.update(m, s, r, longArray(elements, 40))
				compared = 0
				got, err := m.PolledRefresh(context.Background(), RefreshRequest{Handles: []Handle{res.Handle}, ReturnAllItems: true})
				if err != nil || len(got.Subscriptions[0].Items) != 2*items {
					t.Fatalf("got %+v, %v, want two changes of each item", got, err)
				}
				if compared > 2*elements {
					t.Errorf("refresh: %d elements compared for %d items, want at most %d", compared, items, 2*elements)
				}
			})
		}
	}
}

// TestComparing_EachItemHasItsDeadband: what is remembered for one item must not
// decide for another that wants to know less.
func TestComparing_EachItemHasItsDeadband(t *testing.T) {
	r, ref := newFakeReader(), backend.ItemRef{ItemName: "A"}
	r.Set(ref, longArray(10, 0))
	m := newRangedManager(r, clocktest.New(testEpoch), Config{ReapInterval: time.Hour})
	defer shutdownManager(t, m)
	res, err := m.Create(context.Background(), CreateRequest{ReturnValuesOnReply: true,
		Items: []CreateItemRequest{{Ref: ref, Deadband: 50}, {Ref: ref}, {Ref: ref, Deadband: 10}, {Ref: ref, Deadband: 60}}})
	if err != nil {
		t.Fatal(err)
	}
	s := m.subs[res.Handle]
	r.Set(ref, longArray(10, 20))
	m.pollItems(s, s.items)
	for i, want := range []int{0, 1, 1, 0} {
		if got := len(s.items[i].buffer); got != want {
			t.Errorf("deadband %v: %d changes, want %d", s.items[i].deadband, got, want)
		}
	}
}
