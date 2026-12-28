package subscription

import (
	"context"
	"math/rand"
	"slices"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestPostpone_LosesNothing: whatever entries a refresh leaves for later, alone
// or with others that Reduce has left, whether or not the client gets the reply,
// and with or without ReturnAllItems: in the end the client has had every change
// of a buffered item, in order, and the last one of the others. What counts
// against the sample budget is what is held.
func TestPostpone_LosesNothing(t *testing.T) {
	postponed, owed := 0, 0
	for seed := range 60 {
		rng, clk, r := rand.New(rand.NewSource(int64(seed))), clocktest.New(testEpoch), newFakeReader()
		m := newTestManager(r, clk, Config{ReapInterval: 1000 * time.Hour, MaxTotalBufferedSamples: 100_000, MaxBufferedSamplesPerItem: 1000})
		names := []string{"a", "b", "c", "d"}
		values := map[string]int32{}
		want, got := map[string][]int32{}, map[string][]int32{}
		var reqs []CreateItemRequest
		for i, name := range names {
			ref := backend.ItemRef{ItemName: name}
			r.Set(ref, xmlda.NewInt32(0))
			reqs = append(reqs, CreateItemRequest{Ref: ref, EnableBuffering: i%2 == 0, RequestedSamplingRate: time.Second})
			want[name] = []int32{0}
		}
		res, err := m.Create(context.Background(), CreateRequest{Items: reqs, ReturnValuesOnReply: false})
		if err != nil {
			t.Fatal(err)
		}
		s := m.subs[res.Handle]
		change := func() {
			for _, name := range names {
				if rng.Intn(2) == 0 {
					values[name]++
					r.Set(backend.ItemRef{ItemName: name}, xmlda.NewInt32(values[name]))
					want[name] = append(want[name], values[name])
				}
			}
			clk.Advance(time.Second)
		}
		last := false
		refresh := func(all, lose, reduce bool, chance int) {
			_ = m.PolledRefreshFunc(context.Background(), RefreshRequest{Handles: []Handle{res.Handle}, ReturnAllItems: all}, func(res *RefreshResult) error {
				attempts := 1 + rng.Intn(2)
				if reduce && !all { // which would purge entries
					// Everything waits here, so that this leaves out nothing for good.
					for _, s := range res.Subscriptions {
						if slices.ContainsFunc(s.Items, func(e RefreshItemResult) bool { return e.waitsSince == 0 }) {
							reduce = false
						}
					}
					if reduce {
						res.Reduce(int64(1+rng.Intn(5)), func(RefreshItemResult) int64 { return 1 })
					}
				}
				left := map[int]bool{}
				for range attempts {
					left = map[int]bool{}
					line := res.InLine()
					for i, e := range line {
						if i > 0 && rng.Intn(100) < chance {
							left[e.Seq] = true
							postponed++
						}
					}
					res.Postpone(left)
				}
				if res.DataBufferOverflow {
					t.Fatalf("seed %d: DataBufferOverflow, but nothing is lost", seed)
				}
				seen := map[*itemState]bool{}
				for _, s := range res.Subscriptions {
					for _, e := range s.Items {
						// What follows an entry without a value has none either.
						if seen[e.item] = seen[e.item] || left[e.Seq]; seen[e.item] || lose {
							continue
						}
						v, err := e.Sample.Value.Int32()
						if err != nil {
							t.Fatal(err)
						}
						name := e.Ref.ItemName
						if all && len(got[name]) > 0 && got[name][len(got[name])-1] == v {
							continue // the present value, once more
						}
						got[name] = append(got[name], v)
					}
				}
				for _, si := range res.sending {
					if si.owed {
						owed++
					}
				}
				if !last && rng.Intn(2) == 0 {
					change()
				}
				if lose {
					return errLost
				}
				return nil
			})
			held := int64(0)
			for _, it := range s.items {
				if it.enableBuffering {
					held += int64(len(it.buffer))
				}
			}
			if n := m.budget.count(); n != held {
				t.Fatalf("seed %d: %d budget slots taken for %d entries", seed, n, held)
			}
		}
		for range 100 {
			change()
			refresh(rng.Intn(3) == 0, rng.Intn(4) == 0, rng.Intn(3) == 0, rng.Intn(100))
		}
		last = true
		refresh(false, false, false, 0)
		for i, name := range names {
			// An owed value is reported again although it has not changed.
			g, w := slices.Compact(got[name]), want[name]
			if i%2 == 1 {
				if len(g) == 0 || g[len(g)-1] != w[len(w)-1] || !slices.IsSorted(g) {
					t.Fatalf("seed %d: item %s delivered %v, want the last of %v", seed, name, g, w)
				}
				continue
			}
			if !slices.Equal(g, w) {
				t.Fatalf("seed %d: item %s delivered %v, want %v", seed, name, g, w)
			}
		}
		if n := m.budget.count(); n != 0 {
			t.Errorf("seed %d: %d budget slots taken in the end", seed, n)
		}
		shutdownManager(t, m)
	}
	if postponed == 0 || owed == 0 {
		t.Errorf("%d entries postponed, %d items owed", postponed, owed)
	}
}

// TestPostpone_AnOwedValueIsReportedAgain: ReturnAllItems reports an item that
// has not changed. If it could not have its value, that is still to come.
func TestPostpone_AnOwedValueIsReportedAgain(t *testing.T) {
	for _, buffering := range []bool{false, true} {
		r, ref := newFakeReader(), backend.ItemRef{ItemName: "a"}
		r.Set(ref, xmlda.NewInt32(1))
		m := newTestManager(r, clocktest.New(testEpoch), Config{ReapInterval: time.Hour})
		h := subscribe(t, m, CreateItemRequest{Ref: ref, EnableBuffering: buffering})
		req := RefreshRequest{Handles: []Handle{h}, ReturnAllItems: true}
		err := m.PolledRefreshFunc(context.Background(), req, func(res *RefreshResult) error {
			res.Postpone(map[int]bool{res.InLine()[0].Seq: true})
			if len(res.Subscriptions) != 1 || len(res.Subscriptions[0].Items) != 1 {
				t.Errorf("got %+v, want the item to stay", res.Subscriptions)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		req.ReturnAllItems = false
		for i, want := range []int{1, 0} {
			res, err := m.PolledRefresh(context.Background(), req)
			if err != nil || len(res.Subscriptions) != want {
				t.Errorf("buffering %v, refresh %d: got %+v, %v, want %d", buffering, i, res.Subscriptions, err, want)
			}
		}
		shutdownManager(t, m)
	}
}

// TestPostpone_WhoHadNoValueIsNextInLine also if every refresh asks for all.
func TestPostpone_WhoHadNoValueIsNextInLine(t *testing.T) {
	r := newFakeReader()
	var reqs []CreateItemRequest
	for _, name := range []string{"a", "b", "c"} {
		r.Set(backend.ItemRef{ItemName: name}, xmlda.NewInt32(1))
		reqs = append(reqs, CreateItemRequest{Ref: backend.ItemRef{ItemName: name}})
	}
	m := newTestManager(r, clocktest.New(testEpoch), Config{ReapInterval: time.Hour})
	defer shutdownManager(t, m)
	h := subscribe(t, m, reqs...)
	served := ""
	for range 6 {
		err := m.PolledRefreshFunc(context.Background(), RefreshRequest{Handles: []Handle{h}, ReturnAllItems: true}, func(res *RefreshResult) error {
			left := map[int]bool{}
			for i, e := range res.InLine() {
				if left[e.Seq] = i > 0; i == 0 {
					served += e.Ref.ItemName
				}
			}
			res.Postpone(left)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if served != "abcabc" {
		t.Errorf("the only value went to %s, want abcabc", served)
	}
}

// TestPostpone_TellsOfALossWithTheNextEntry: DataBufferOverflow and
// S_DATAQUEUEOVERFLOW go together, in the reply that has the item.
func TestPostpone_TellsOfALossWithTheNextEntry(t *testing.T) {
	for _, tc := range []struct {
		name        string
		all, reduce bool
	}{{"changes", false, false}, {"present value", true, true}} {
		t.Run(tc.name, func(t *testing.T) {
			clk, r, ref := clocktest.New(testEpoch), newFakeReader(), backend.ItemRef{ItemName: "a"}
			r.Set(ref, xmlda.NewInt32(0))
			m := newRangedManager(r, clk, Config{ReapInterval: time.Hour, MaxBufferedSamplesPerItem: 2})
			defer shutdownManager(t, m)
			h := subscribe(t, m, CreateItemRequest{Ref: ref, EnableBuffering: true, Deadband: 10})
			for _, v := range []int32{20, 40, 60, 65} { // the last one is within the deadband
				r.Set(ref, xmlda.NewInt32(v))
				clk.Advance(time.Second)
			}
			err := m.PolledRefreshFunc(context.Background(), RefreshRequest{Handles: []Handle{h}, ReturnAllItems: tc.all}, func(res *RefreshResult) error {
				if !res.DataBufferOverflow {
					t.Error("no DataBufferOverflow before")
				}
				if tc.reduce && (!res.Reduce(1, func(RefreshItemResult) int64 { return 1 }) || len(res.InLine()) != 1) {
					t.Errorf("reduced to %+v", res.Subscriptions)
				}
				res.Postpone(map[int]bool{res.InLine()[0].Seq: true})
				if res.DataBufferOverflow {
					t.Error("DataBufferOverflow, but no entry of the item is delivered")
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			for i, want := range []bool{true, false} {
				res, err := m.PolledRefresh(context.Background(), RefreshRequest{Handles: []Handle{h}})
				if err != nil {
					t.Fatal(err)
				}
				marked := len(res.InLine()) > 0 && isMarked(*res.InLine()[0])
				if res.DataBufferOverflow != want || marked != want {
					t.Errorf("refresh %d: DataBufferOverflow %v, marked %v, want %v", i, res.DataBufferOverflow, marked, want)
				}
			}
		})
	}
}
