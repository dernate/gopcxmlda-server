package subscription

import (
	"context"
	"fmt"
	"math/rand"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestReduce_SharesTheRoom: "a7" is an item with seven entries of size 1,
// "b7*3" one with entries of size 3. Of each, the number of entries kept is
// listed, with "!" if the oldest of them is marked.
func TestReduce_SharesTheRoom(t *testing.T) {
	for _, tc := range []struct {
		subs string
		room int64
		want string
	}{
		{"a3", 3, "3"}, // everything fits: nothing to reduce
		{"a3", 2, "2!"},
		{"a3", 0, "1!"}, // the latest is never left out
		{"a7 | b2", 6, "4! | 2"},
		{"a7 b7 | c7", 12, "3! 3! | 6!"}, // by subscription first, then by item
		{"a7*3 | b7", 16, "3! | 7"},
		{"a7*3 | b7", 15, "2! | 7"},
		{"a1*9 | b5", 12, "1 | 3!"}, // the latest of each comes first
		{"a1*9 | b5", 2, "1 | 1!"},
	} {
		var res RefreshResult
		total := 0
		for _, sub := range strings.Split(tc.subs, " | ") {
			var s RefreshSubscriptionResult
			for _, f := range strings.Fields(sub) {
				var name rune
				n, size := 0, 1
				_, _ = fmt.Sscanf(f, "%c%d*%d", &name, &n, &size)
				it := &itemState{}
				for k := range n {
					s.Items = append(s.Items, RefreshItemResult{item: it, Ref: backend.ItemRef{ItemName: string(name)}, HaveSample: true,
						ClientItemHandle: fmt.Sprint(k), Sample: backend.ItemSample{Value: xmlda.NewInt32(int32(size))}})
				}
				total += n
			}
			res.Subscriptions = append(res.Subscriptions, s)
		}
		reduced := res.Reduce(tc.room, func(e RefreshItemResult) int64 {
			n, _ := e.Sample.Value.Int32()
			return int64(n)
		})
		kept := 0
		var got []string
		for _, s := range res.Subscriptions {
			var items []string
			for i := 0; i < len(s.Items); {
				n, mark := 0, ""
				if s.Items[i].ResultID == xmlda.SuccessDataQueueOverflow {
					mark = "!"
				}
				for first := s.Items[i].item; i < len(s.Items) && s.Items[i].item == first; i++ {
					if n > 0 && !s.Items[i].ResultID.IsZero() {
						t.Errorf("%s, room %d: an entry that is not the oldest is marked", tc.subs, tc.room)
					}
					n++
				}
				kept += n
				items = append(items, fmt.Sprint(n, mark))
			}
			got = append(got, strings.Join(items, " "))
		}
		if s := strings.Join(got, " | "); s != tc.want {
			t.Errorf("%s, room %d: kept %s, want %s", tc.subs, tc.room, s, tc.want)
		}
		if lost := total - kept; res.purged != lost || reduced != (lost > 0) || res.DataBufferOverflow != (lost > 0) {
			t.Errorf("%s, room %d: %d left out, but purged %d, reduced %v, DataBufferOverflow %v",
				tc.subs, tc.room, lost, res.purged, reduced, res.DataBufferOverflow)
		}
	}
}

// TestReduce_CountsTheMark: S_DATAQUEUEOVERFLOW takes room in the reply too.
func TestReduce_CountsTheMark(t *testing.T) {
	it := &itemState{}
	res := RefreshResult{Subscriptions: []RefreshSubscriptionResult{{Items: []RefreshItemResult{{item: it}, {item: it}, {item: it}}}}}
	size := func(e RefreshItemResult) int64 {
		if e.ResultID == xmlda.SuccessDataQueueOverflow {
			return 6
		}
		return 1
	}
	if !res.Reduce(7, size) {
		t.Fatal("nothing was left out")
	}
	total := int64(0)
	for _, e := range res.Subscriptions[0].Items {
		total += size(e)
	}
	if total != 7 {
		t.Errorf("the entries kept take %d, want the 7 there is room for", total)
	}
}

// TestReduce_MarksOnce: an item whose buffer has overflowed already is
// marked, not necessarily on its oldest entry, and keeps that mark.
func TestReduce_MarksOnce(t *testing.T) {
	it := &itemState{}
	res := RefreshResult{Subscriptions: []RefreshSubscriptionResult{{Items: []RefreshItemResult{
		{item: it, ResultID: xmlda.ErrAccessDenied}, {item: it, ResultID: xmlda.ErrTimedOut}, {item: it, ResultID: xmlda.SuccessDataQueueOverflow}, {item: it}}}}}
	res.Reduce(3, func(RefreshItemResult) int64 { return 1 })
	got := res.Subscriptions[0].Items
	if len(got) != 3 || got[0].ResultID != xmlda.ErrTimedOut || got[1].ResultID != xmlda.SuccessDataQueueOverflow || !got[2].ResultID.IsZero() {
		t.Errorf("got %+v, want the last three as they were", got)
	}
}

// TestReduce_FirstValuesAreNeitherLostNorRepeated: of items that the client was
// subscribed to without a value, it gets every entry, once and in order,
// however little room there is in each reply and whether replies get lost. The
// budget has its slots back in the end.
func TestReduce_FirstValuesAreNeitherLostNorRepeated(t *testing.T) {
	for seed := range int64(300) {
		rng := rand.New(rand.NewSource(seed))
		r, clk := newFakeReader(), clocktest.New(testEpoch)
		// The budget is never used up, but without one no slots are counted.
		m := newTestManager(r, clk, Config{ReapInterval: time.Hour, MaxTotalBufferedSamples: 1000})
		const items = 6
		value, want, got := [items]int32{}, [items][]int32{}, [items][]int32{}
		var reqs []CreateItemRequest
		change := func(i int) {
			value[i]++
			r.Set(backend.ItemRef{ItemName: fmt.Sprint(i)}, xmlda.NewInt32(value[i]))
			want[i] = append(want[i], value[i])
		}
		for i := range items {
			change(i)
			reqs = append(reqs, CreateItemRequest{Ref: backend.ItemRef{ItemName: fmt.Sprint(i)}, RequestedSamplingRate: time.Second, EnableBuffering: true})
		}
		res, err := m.Create(context.Background(), CreateRequest{Items: reqs})
		if err != nil {
			t.Fatal(err)
		}
		refresh := func(room int64) {
			lost := rng.Intn(4) == 0
			_ = m.PolledRefreshFunc(context.Background(), RefreshRequest{Handles: []Handle{res.Handle}}, func(res *RefreshResult) error {
				res.Reduce(room, func(RefreshItemResult) int64 { return 1 })
				if res.DataBufferOverflow {
					t.Errorf("seed %d: an overflow, although every item is still owed its first value", seed)
				}
				if lost {
					return errLost
				}
				for _, s := range res.Subscriptions {
					for _, e := range s.Items {
						v, _ := e.Sample.Value.Int32()
						i, _ := strconv.Atoi(e.Ref.ItemName)
						got[i] = append(got[i], v)
					}
				}
				return nil
			})
		}
		// Up to here an item can have entries, but none is delivered in full.
		for range 3 {
			for i := range items {
				if rng.Intn(2) == 0 {
					change(i)
				}
			}
			clk.Advance(time.Second)
		}
		if m.budget.count() == 0 {
			t.Fatal("no budget slots are in use")
		}
		for range 100 {
			refresh(1 + rng.Int63n(5))
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("seed %d: got %v, want %v", seed, got, want)
		}
		if n := m.budget.count(); n != 0 {
			t.Errorf("seed %d: %d budget slots are still taken", seed, n)
		}
		shutdownManager(t, m)
		if t.Failed() {
			return
		}
	}
}

// TestReduce_WaitingItemsTakeTurns: an item that always has more waiting, as it
// is buffered and goes on changing, does not get ahead of the others with each
// entry it is given, and a lost reply is nobody's turn.
func TestReduce_WaitingItemsTakeTurns(t *testing.T) {
	r, clk := newFakeReader(), clocktest.New(testEpoch)
	m := newTestManager(r, clk, Config{ReapInterval: time.Hour})
	defer shutdownManager(t, m)
	var reqs []CreateItemRequest
	value := int32(0)
	change := func() {
		value++
		for i := range 3 {
			r.Set(backend.ItemRef{ItemName: fmt.Sprint(i)}, xmlda.NewInt32(value))
		}
	}
	change()
	for i := range 3 {
		reqs = append(reqs, CreateItemRequest{Ref: backend.ItemRef{ItemName: fmt.Sprint(i)}, RequestedSamplingRate: time.Second, EnableBuffering: true})
	}
	created, err := m.Create(context.Background(), CreateRequest{Items: reqs})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for n := range 12 {
		_ = m.PolledRefreshFunc(context.Background(), RefreshRequest{Handles: []Handle{created.Handle}}, func(res *RefreshResult) error {
			res.Reduce(1, func(RefreshItemResult) int64 { return 1 })
			if n%4 == 3 {
				return errLost
			}
			for _, s := range res.Subscriptions {
				for _, e := range s.Items {
					v, _ := e.Sample.Value.Int32()
					got = append(got, fmt.Sprint(e.Ref.ItemName, "=", v))
				}
			}
			return nil
		})
		change()
		clk.Advance(time.Second)
	}
	if s, want := strings.Join(got, " "), "0=1 1=1 2=1 0=2 1=2 2=2 0=3 1=3 2=3"; s != want {
		t.Errorf("got %s, want %s", s, want)
	}
}
