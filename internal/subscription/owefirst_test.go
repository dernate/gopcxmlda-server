package subscription

import (
	"context"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestOwe: the first value comes before what has been recorded since, where the
// buffer has a place for it, or else is reported as lost.
func TestOwe(t *testing.T) {
	for name, tc := range map[string]struct {
		buffered       bool
		perItem, total int
		changes        []int32
		want           string
		terminated     bool
	}{
		"unchanged":                {false, 10, 10, nil, "1", false},
		"unchanged, buffered":      {true, 10, 10, nil, "1", false},
		"changed":                  {false, 10, 10, []int32{2}, "2", false},
		"changed, buffered":        {true, 10, 10, []int32{2, 3}, "1 2 3", false},
		"no place in the buffer":   {true, 2, 10, []int32{2, 3}, "!2 3", false},
		"no place in all of them":  {true, 10, 2, []int32{2, 3}, "!2 3", false},
		"gone before":              {true, 10, 10, nil, "", true},
		"back to what it was":      {false, 10, 10, []int32{2, 1}, "1", false},
		"back to it, but buffered": {true, 10, 10, []int32{2, 1}, "1 2 1", false},
	} {
		t.Run(name, func(t *testing.T) {
			r, clk := newFakeReader(), clocktest.New(testEpoch)
			m := newTestManager(r, clk, Config{ReapInterval: 1000 * time.Hour, MaxBufferedSamplesPerItem: tc.perItem, MaxTotalBufferedSamples: tc.total})
			defer shutdownManager(t, m)
			ref := backend.ItemRef{ItemName: "a"}
			r.Set(ref, xmlda.NewInt32(1))
			res, err := m.Create(context.Background(), CreateRequest{ReturnValuesOnReply: true,
				Items: []CreateItemRequest{{Ref: ref, RequestedSamplingRate: time.Second, EnableBuffering: tc.buffered}}})
			if err != nil {
				t.Fatal(err)
			}
			for _, v := range tc.changes {
				r.Set(ref, xmlda.NewInt32(v))
				clk.Advance(time.Second)
			}
			if tc.terminated {
				m.Cancel(res.Handle)
				m.Owe(res.Items)
				if n := m.budget.count(); n != 0 {
					t.Errorf("%d budget slots are held for a subscription that is gone", n)
				}
				return
			}
			m.Owe(res.Items)
			size := func(int32) int64 { return 1 }
			for i, want := range []string{tc.want, ""} {
				if got := reducedRefresh(t, m, []Handle{res.Handle}, 0, 100, size); got != want {
					t.Errorf("refresh %d: %q, want %q", i, got, want)
				}
			}
			if n := m.budget.count(); n != 0 {
				t.Errorf("%d budget slots are held for empty buffers", n)
			}
		})
	}
}
