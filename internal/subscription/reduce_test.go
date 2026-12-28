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
		{"a1*9 | b5", 2, "1 | 2!"},  // the 9 cannot be sent, and E_OUTOFMEMORY for it takes 0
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

// TestReduce_AllItemsCountTheMark: the same with ReturnAllItems if the latest
// value has to give way to E_OUTOFMEMORY, so that an older one gets the mark.
func TestReduce_AllItemsCountTheMark(t *testing.T) {
	const older, latest, other = 2, 5, 4
	sample := func(n int32) RefreshItemResult {
		return RefreshItemResult{HaveSample: true, Sample: backend.ItemSample{Value: xmlda.NewInt32(n)}}
	}
	size := func(e RefreshItemResult) int64 {
		n := int64(1)
		if v, _ := e.Sample.Value.Int32(); e.HaveSample {
			n = int64(v)
		}
		if e.ResultID == xmlda.SuccessDataQueueOverflow {
			n += 2
		}
		return n
	}
	for room, want := range map[int64]string{
		8:  "4 | 1",     // no room for an older one with the mark
		9:  "4 | 4 1",   // now there is; that both would fit without a mark is not noticed
		11: "4 | 7",     // the latest with the mark
		12: "4 | 7",     // and not two marks
		13: "4 | 4 5",   // the mark is with the older one
		15: "4 | 2 2 5", // everything
	} {
		a, b := &itemState{}, &itemState{}
		entries := []RefreshItemResult{sample(other), sample(older), sample(older), sample(latest)}
		entries[0].item = a
		for i := range entries[1:] {
			entries[1+i].item = b
		}
		res := RefreshResult{all: true, Subscriptions: []RefreshSubscriptionResult{{Items: entries}}}
		res.Reduce(room, size)
		got, total := "", int64(0)
		for i, e := range res.Subscriptions[0].Items {
			if i == 1 {
				got += " |"
			}
			got, total = fmt.Sprint(got, " ", size(e)), total+size(e)
		}
		if got = strings.TrimSpace(got); got != want || total > room {
			t.Errorf("room for %d: entries that take %s, %d together; want %s", room, got, total, want)
		}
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

// TestReduce_EveryLossIsReportedOnce polls items of which some are buffered and
// some have values that are too large for any reply, now and then, as the server
// does: once with the room there is, and once without any. Replies are lost or
// turn out to be faults, buffers and the budget overflow. Of a buffered item, an
// entry says that changes are missing if and only if some are, just before it,
// and the reply says so with it. Nothing comes twice or out of order, every item
// ends up with its latest value, no slot of the budget is lost, and an item with
// something to report gets an entry in one of as many replies as there are items.
//
// A value that is too large is reported with E_OUTOFMEMORY, once, unless there was
// a newer one by then. One that only had no room next to the others of a
// ReturnAllItems refresh says that too, but follows. No reply is a fault.
func TestReduce_EveryLossIsReportedOnce(t *testing.T) {
	const items, room = 5, 6
	marks, faults, oversize, reduced, errors := 0, 0, 0, 0, 0
	for seed := range int64(500) {
		rng := rand.New(rand.NewSource(seed))
		r, clk := newFakeReader(), clocktest.New(testEpoch)
		m := newTestManager(r, clk, Config{ReapInterval: 1000 * time.Hour,
			MaxBufferedSamplesPerItem: []int{3, 100}[rng.Intn(2)], MaxTotalBufferedSamples: []int{4, 1000}[rng.Intn(2)]})
		// A value is ten times its number, plus its size.
		var number, last, waited [items]int32
		var buffered, tooLarge [items]bool
		var promised [items]bool // the next refresh has the value, new or not
		set := func(i int, size int32) {
			number[i]++
			r.Set(backend.ItemRef{ItemName: fmt.Sprint(i)}, xmlda.NewInt32(number[i]*10+size))
		}
		change := func(i int) {
			size := 1 + rng.Int31n(2)
			if rng.Intn(8) == 0 {
				size = room + 1 + rng.Int31n(2)
				oversize++
			}
			set(i, size)
			tooLarge[i] = size > room
		}
		var handles []Handle
		for _, own := range [][]int{{0, 1, 2}, {3, 4}} {
			var reqs []CreateItemRequest
			for _, i := range own {
				change(i)
				buffered[i] = rng.Intn(4) > 0
				reqs = append(reqs, CreateItemRequest{Ref: backend.ItemRef{ItemName: fmt.Sprint(i)}, RequestedSamplingRate: time.Second, EnableBuffering: buffered[i]})
			}
			res, err := m.Create(context.Background(), CreateRequest{Items: reqs})
			if err != nil {
				t.Fatal(err)
			}
			handles = append(handles, res.Handle)
		}
		refresh := func(all, lost bool) {
			size := func(e RefreshItemResult) int64 {
				if !e.HaveSample {
					return 1
				}
				v, _ := e.Sample.Value.Int32()
				return int64(v % 10)
			}
			_ = m.PolledRefreshFunc(context.Background(), RefreshRequest{Handles: handles, ReturnAllItems: all}, func(res *RefreshResult) error {
				total := func() (n int64) {
					for _, s := range res.Subscriptions {
						for _, e := range s.Items {
							n += size(e)
						}
					}
					return n
				}
				for _, room := range []int64{room, 0} {
					if total() > 6 && res.Reduce(room, size) {
						reduced++
					}
				}
				if total() > room {
					faults++
					return ErrFaulted
				}
				if lost {
					return errLost
				}
				marked, lostBeforeError, maybe := false, false, false
				var got [items]bool
				for _, s := range res.Subscriptions {
					for _, e := range s.Items {
						i, _ := strconv.Atoi(e.Ref.ItemName)
						v, _ := e.Sample.Value.Int32()
						v /= 10
						if !e.HaveSample {
							if e.ResultID != xmlda.ErrOutOfMemory {
								t.Errorf("seed %d, item %d: no value and %v", seed, i, e.ResultID)
							}
							if !tooLarge[i] {
								if !all {
									t.Errorf("seed %d, item %d: no value although it fits", seed, i)
								}
								promised[i] = true
								continue
							}
							// What is read last is recorded, and no reply is
							// sent before that.
							v = number[i]
							errors++
							maybe = maybe || promised[i]
							if buffered[i] && v > last[i]+1 {
								lostBeforeError = true // which has no place for a mark
								last[i] = v - 1
							}
						}
						if v < last[i] || v == last[i] && !all && !promised[i] {
							t.Errorf("seed %d, item %d: %d after %d", seed, i, v, last[i])
						}
						mark := e.ResultID == xmlda.SuccessDataQueueOverflow
						if missing := v > last[i]+1; buffered[i] && mark != missing && !promised[i] {
							t.Errorf("seed %d, item %d: %d after %d, marked: %v", seed, i, v, last[i], mark)
						}
						promised[i] = false // or its value was purged from the buffer, which the mark says
						if mark {
							marks++
						}
						marked = marked || mark
						last[i], got[i] = v, true
					}
				}
				if told := marked || lostBeforeError; res.DataBufferOverflow != told && (told || !maybe) {
					t.Errorf("seed %d: DataBufferOverflow is %v, an item says so: %v", seed, res.DataBufferOverflow, marked)
				}
				for i := range items {
					waited[i]++
					if got[i] || last[i] == number[i] {
						waited[i] = 0
					}
					if waited[i] >= items {
						t.Errorf("seed %d, item %d: waited for %d replies", seed, i, waited[i])
					}
				}
				return nil
			})
		}
		for range 60 {
			for i := range items {
				if rng.Intn(3) == 0 {
					change(i)
				}
			}
			clk.Advance(time.Second)
			if rng.Intn(3) > 0 {
				refresh(rng.Intn(12) == 0, rng.Intn(5) == 0)
			}
		}
		for i := range items {
			set(i, 1)
			tooLarge[i] = false
		}
		clk.Advance(time.Second)
		for range 200 {
			refresh(false, false)
		}
		if last != number {
			t.Errorf("seed %d: the client has %v, want %v", seed, last, number)
		}
		if n := m.budget.count(); n != 0 {
			t.Errorf("seed %d: %d budget slots are still taken", seed, n)
		}
		shutdownManager(t, m)
		if t.Failed() {
			return
		}
	}
	if marks == 0 || errors == 0 || reduced == 0 {
		t.Error("nothing was tested")
	}
	if faults != 0 {
		t.Errorf("%d refreshes were faults", faults)
	}
	t.Logf("%d oversize values, %d faults, %d reductions, %d marks, %d times E_OUTOFMEMORY", oversize, faults, reduced, marks, errors)
}

// TestReduce_WithoutRoomNothingIsTooLarge: the second attempt of the server has
// no room to give. It says nothing about the size of an entry, and must not cost
// an item that waits all but its last one.
func TestReduce_WithoutRoomNothingIsTooLarge(t *testing.T) {
	a, b := &itemState{}, &itemState{}
	entry := func(it *itemState, since uint64) RefreshItemResult {
		return RefreshItemResult{item: it, waitsSince: since}
	}
	res := RefreshResult{Subscriptions: []RefreshSubscriptionResult{{Items: []RefreshItemResult{
		entry(a, 2), entry(a, 2), entry(b, 1), entry(b, 1), entry(b, 1)}}},
		sending: []sendingItem{{it: a, updates: make([]update, 2)}, {it: b, updates: make([]update, 3)}}}
	if !res.Reduce(0, func(RefreshItemResult) int64 { return 1 }) {
		t.Fatal("nothing was left out")
	}
	if got := res.Subscriptions[0].Items; len(got) != 1 || got[0].item != b || !got[0].ResultID.IsZero() {
		t.Errorf("got %+v, want the first entry of the item that has waited longest", got)
	}
	if res.purged != 0 || res.DataBufferOverflow || res.sending[0].later != 2 || res.sending[1].later != 2 {
		t.Errorf("%d entries are lost, overflow %v, %+v", res.purged, res.DataBufferOverflow, res.sending)
	}
}
