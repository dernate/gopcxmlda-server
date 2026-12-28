package subscription

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestReduce_TooLargeIsToldOnce: a value of 1000 or more takes that much of a
// room of 100, any other 10. Without a room of its own it is replaced by
// E_OUTOFMEMORY ("#") until that is delivered, for polled and pushed items.
func TestReduce_TooLargeIsToldOnce(t *testing.T) {
	size := func(e RefreshItemResult) int64 {
		if v, _ := e.Sample.Value.Int32(); e.HaveSample && v >= 1000 {
			return int64(v)
		}
		return 10
	}
	type step struct {
		a    int32 // the new value of item 0, or 0
		all  bool
		lost bool
		want string
	}
	for name, tc := range map[string]struct {
		owed  bool
		steps []step
	}{
		"change":         {false, []step{{1000, false, false, "#"}, {0, false, false, ""}, {2, false, false, "2"}}},
		"owed":           {true, []step{{0, false, false, "# 5"}, {0, false, false, ""}, {2, false, false, "2"}}},
		"lost":           {false, []step{{1000, false, true, "#"}, {0, false, false, "#"}, {0, false, false, ""}}},
		"ReturnAllItems": {false, []step{{1000, true, false, "# 5"}, {0, false, false, ""}, {0, true, false, "# 5"}, {2, true, false, "2 5"}}},
		"lost, then all": {true, []step{{0, false, true, "# 5"}, {0, true, false, "# 5"}, {0, false, false, ""}}},
		"a second one":   {false, []step{{1000, false, false, "#"}, {1001, false, false, "#"}, {0, false, false, ""}}},
	} {
		for _, push := range []bool{false, true} {
			for _, buffered := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/push=%v/buffered=%v", name, push, buffered), func(t *testing.T) {
					clk := clocktest.New(testEpoch)
					first := int32(1)
					if tc.owed {
						first = 1000
					}
					r := &modelReader{items: map[string]modelState{"0": {val: first}, "1": {val: 5}}, clk: clk}
					pusher := &modelPusher{modelReader: r}
					be := backend.Backend{Reader: r}
					if push {
						be.Reader = pusher
					}
					m := NewManager(be, clk, nil, nil, Config{ReapInterval: 1000 * time.Hour, MaxTotalBufferedSamples: 10})
					defer shutdownManager(t, m)
					req := CreateRequest{ReturnValuesOnReply: !tc.owed}
					for i := range 2 {
						req.Items = append(req.Items, CreateItemRequest{Ref: backend.ItemRef{ItemName: fmt.Sprint(i)},
							RequestedSamplingRate: time.Second, EnableBuffering: buffered})
					}
					created, err := m.Create(context.Background(), req)
					if err != nil {
						t.Fatal(err)
					}
					if push {
						s := m.subs[created.Handle]
						eventually(t, 10*time.Second, "the re-read after the watch began", func() bool { return s.rereads.Load() == 1 })
					}
					for i, st := range tc.steps {
						if st.a != 0 {
							r.mu.Lock()
							r.items["0"] = modelState{val: st.a}
							r.mu.Unlock()
							clk.Advance(time.Second)
							if push {
								pusher.events[0] <- backend.ChangeEvent{Ref: backend.ItemRef{ItemName: "0"}, Sample: modelState{val: st.a}.sample(clk.Now())}
								pusher.events[0] <- backend.ChangeEvent{Ref: backend.ItemRef{ItemName: "nobody's"}}
							}
						}
						err := m.PolledRefreshFunc(context.Background(), RefreshRequest{Handles: []Handle{created.Handle}, ReturnAllItems: st.all}, func(res *RefreshResult) error {
							res.Reduce(100, size)
							var got []string
							for _, s := range res.Subscriptions {
								for _, e := range s.Items {
									if v, _ := e.Sample.Value.Int32(); e.HaveSample {
										got = append(got, fmt.Sprint(v))
										continue
									}
									got = append(got, "#")
									if e.ResultID != xmlda.ErrOutOfMemory || !e.TooLarge || e.DiagnosticInfo == "" {
										t.Errorf("step %d: an entry without value: %+v", i, e)
									}
								}
							}
							if s := strings.Join(got, " "); s != st.want || res.DataBufferOverflow {
								t.Errorf("step %d: %q (overflow %v), want %q", i, s, res.DataBufferOverflow, st.want)
							}
							if st.lost {
								return errLost
							}
							return nil
						})
						if err != nil {
							t.Fatal(err)
						}
					}
					if n := m.budget.count(); n != 0 {
						t.Errorf("%d budget slots are held for empty buffers", n)
					}
				})
			}
		}
	}
}

// TestReduce_Alone: a value that only a reply with a single subscription has room
// for is not given up, but waits, and goes first.
func TestReduce_Alone(t *testing.T) {
	for name, tc := range map[string]struct {
		a, b, room int32
		want       []string
	}{
		"one":          {12, 3, 10, []string{"3", "12", ""}},
		"both":         {12, 11, 10, []string{"12", "11", ""}},
		"room unknown": {13, 13, 0, []string{"13 13", ""}},
		"a single one": {13, 14, -1, []string{"13", "14", ""}},
	} {
		t.Run(name, func(t *testing.T) {
			r, clk := newFakeReader(), clocktest.New(testEpoch)
			m := newTestManager(r, clk, Config{ReapInterval: 1000 * time.Hour})
			defer shutdownManager(t, m)
			set := func(name string, v int32) { r.Set(backend.ItemRef{ItemName: name}, xmlda.NewInt32(v)) }
			set("a", 1)
			set("b", 1)
			item := func(name string) CreateItemRequest {
				return CreateItemRequest{Ref: backend.ItemRef{ItemName: name}, RequestedSamplingRate: time.Second}
			}
			handles := []Handle{subscribe(t, m, item("a")), subscribe(t, m, item("b"))}
			set("a", tc.a)
			set("b", tc.b)
			clk.Advance(time.Second)
			for i, want := range tc.want {
				if got := reducedRefresh(t, m, handles, 12, int64(tc.room), func(v int32) int64 { return int64(v) }); got != want {
					t.Errorf("refresh %d: %q, want %q", i, got, want)
				}
			}
		})
	}
}

// TestReduce_AloneOldestFirst: an item of which only one entry fits, and only
// alone, loses none of the others for it.
func TestReduce_AloneOldestFirst(t *testing.T) {
	r, clk := newFakeReader(), clocktest.New(testEpoch)
	m := newTestManager(r, clk, Config{ReapInterval: 1000 * time.Hour})
	defer shutdownManager(t, m)
	r.Set(backend.ItemRef{ItemName: "a"}, xmlda.NewInt32(0))
	h := subscribe(t, m, CreateItemRequest{Ref: backend.ItemRef{ItemName: "a"}, RequestedSamplingRate: time.Second, EnableBuffering: true})
	for _, v := range []int32{11, 12} {
		r.Set(backend.ItemRef{ItemName: "a"}, xmlda.NewInt32(v))
		clk.Advance(time.Second)
	}
	for i, want := range []string{"11", "12", ""} {
		if got := reducedRefresh(t, m, []Handle{h}, 12, 10, func(v int32) int64 { return int64(v) }); got != want {
			t.Errorf("refresh %d: %q, want %q", i, got, want)
		}
	}
}

// TestReduce_MarksEachLoss: a value dropped because it is too large, and older ones
// for which no room was left, are missing at two places.
func TestReduce_MarksEachLoss(t *testing.T) {
	r, clk := newFakeReader(), clocktest.New(testEpoch)
	m := newTestManager(r, clk, Config{ReapInterval: 1000 * time.Hour})
	defer shutdownManager(t, m)
	h := func() Handle {
		r.Set(backend.ItemRef{ItemName: "a"}, xmlda.NewInt32(0))
		return subscribe(t, m, CreateItemRequest{Ref: backend.ItemRef{ItemName: "a"}, RequestedSamplingRate: time.Second, EnableBuffering: true})
	}()
	for _, v := range []int32{1, 2, 1000, 4} {
		r.Set(backend.ItemRef{ItemName: "a"}, xmlda.NewInt32(v))
		clk.Advance(time.Second)
	}
	size := func(v int32) int64 {
		if v == 1000 {
			return 1000
		}
		return 10
	}
	if got := reducedRefresh(t, m, []Handle{h}, 0, 25, size); got != "!2 !4" {
		t.Errorf("got %q, want both places marked", got)
	}
}

// reducedRefresh returns the values of a refresh after Reduce, "!" for marked ones.
func reducedRefresh(t *testing.T, m *Manager, handles []Handle, alone, room int64, size func(int32) int64) string {
	t.Helper()
	var got []string
	if err := m.PolledRefreshFunc(context.Background(), RefreshRequest{Handles: handles}, func(res *RefreshResult) error {
		res.Alone = alone
		res.Reduce(room, func(e RefreshItemResult) int64 { v, _ := e.Sample.Value.Int32(); return size(v) })
		for _, s := range res.Subscriptions {
			for _, e := range s.Items {
				v, _ := e.Sample.Value.Int32()
				mark := ""
				if isMarked(e) {
					mark = "!"
				}
				got = append(got, mark+fmt.Sprint(v))
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return strings.Join(got, " ")
}
