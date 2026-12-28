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

// TestPoll_SameArrayForItemsWithDifferentLastValues: items that get the same array
// share a comparison only if they had the same one before. Otherwise the outcome for
// one item would swallow the change of the other, or invent one.
func TestPoll_SameArrayForItemsWithDifferentLastValues(t *testing.T) {
	array := func(v int32) xmlda.Value { return xmlda.NewArrayValue(xmlda.NewInt32Array([]int32{1, v})) }
	old, latest := array(1), array(2)
	for _, order := range []string{"unchanged first", "changed first"} {
		t.Run(order, func(t *testing.T) {
			r, clk := newFakeReader(), clocktest.New(testEpoch)
			m := newTestManager(r, clk, Config{ReapInterval: 1000 * time.Hour})
			defer shutdownManager(t, m)
			first := map[string]xmlda.Value{"a": latest, "b": old}
			if order == "changed first" {
				first = map[string]xmlda.Value{"a": old, "b": latest}
			}
			var items []CreateItemRequest
			for _, name := range []string{"a", "b"} {
				r.Set(backend.ItemRef{ItemName: name}, first[name])
				items = append(items, CreateItemRequest{Ref: backend.ItemRef{ItemName: name}, RequestedSamplingRate: time.Second})
			}
			h := subscribe(t, m, items...)
			for name := range first {
				r.Set(backend.ItemRef{ItemName: name}, latest)
			}
			clk.Advance(time.Second)
			var got []string
			if err := m.PolledRefreshFunc(context.Background(), RefreshRequest{Handles: []Handle{h}}, func(res *RefreshResult) error {
				for _, s := range res.Subscriptions {
					for _, e := range s.Items {
						got = append(got, e.Ref.ItemName)
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			want := "b"
			if order == "changed first" {
				want = "a"
			}
			if s := strings.Join(got, " "); s != want {
				t.Errorf("changes of %q, want only of %q", s, want)
			}
		})
	}
}

// longText gives every value a DiagnosticInfo of 500 bytes.
type longText struct{ *fakeReader }

func (r longText) Read(ctx context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	out, err := r.fakeReader.Read(ctx, items)
	for i := range out {
		out[i].DiagnosticInfo = strings.Repeat("d", 500)
	}
	return out, err
}

// TestReduce_LongTextIsLeftOutBeforeTheValue: where only the text is too long for
// a reply, the client gets the value without it.
func TestReduce_LongTextIsLeftOutBeforeTheValue(t *testing.T) {
	r := newFakeReader()
	r.Set(backend.ItemRef{ItemName: "a"}, xmlda.NewInt32(7))
	m := NewManager(backend.Backend{Reader: longText{r}}, clocktest.New(testEpoch), nil, nil, Config{ReapInterval: 1000 * time.Hour})
	defer shutdownManager(t, m)
	// Without ReturnValuesOnReply, the first refresh has the value.
	c, err := m.Create(context.Background(), CreateRequest{Items: []CreateItemRequest{{Ref: backend.ItemRef{ItemName: "a"}, RequestedSamplingRate: time.Second}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.PolledRefreshFunc(context.Background(), RefreshRequest{Handles: []Handle{c.Handle}}, func(res *RefreshResult) error {
		res.Reduce(100, func(e RefreshItemResult) int64 { return 50 + int64(len(e.DiagnosticInfo)) })
		if len(res.Subscriptions) != 1 || len(res.Subscriptions[0].Items) != 1 {
			t.Fatalf("got %+v", res.Subscriptions)
		}
		e := res.Subscriptions[0].Items[0]
		if v, _ := e.Sample.Value.Int32(); !e.HaveSample || v != 7 || e.DiagnosticInfo != "" || !e.ResultID.IsZero() || e.TooLarge {
			t.Errorf("got %+v, want the value without a text", e)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// TestReduce_AllItemsLeaveRoomForTheErrorText: with ReturnAllItems the values, the
// items without one, and the text of E_OUTOFMEMORY fit together.
func TestReduce_AllItemsLeaveRoomForTheErrorText(t *testing.T) {
	r := newFakeReader()
	m := newTestManager(r, clocktest.New(testEpoch), Config{ReapInterval: 1000 * time.Hour})
	defer shutdownManager(t, m)
	var items []CreateItemRequest
	for i := range 3 {
		ref := backend.ItemRef{ItemName: fmt.Sprint(i)}
		r.Set(ref, xmlda.NewInt32(1))
		items = append(items, CreateItemRequest{Ref: ref, RequestedSamplingRate: time.Second})
	}
	h := subscribe(t, m, items...)
	if err := m.PolledRefreshFunc(context.Background(), RefreshRequest{Handles: []Handle{h}, ReturnAllItems: true}, func(res *RefreshResult) error {
		size := func(e RefreshItemResult) int64 {
			if e.HaveSample {
				return 40
			}
			return 10
		}
		res.TextRoom = 30
		res.Reduce(100, size)
		total, values := res.TextRoom, 0
		for _, e := range res.Subscriptions[0].Items {
			total += size(e)
			if e.HaveSample {
				values++
			}
		}
		if n := len(res.Subscriptions[0].Items); n != 3 || values != 1 || total > 100 {
			t.Errorf("%d items, %d values, %d bytes; want 3, 1, and at most 100", n, values, total)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
