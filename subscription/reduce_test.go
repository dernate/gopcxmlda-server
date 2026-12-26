package subscription

import (
	"fmt"
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/backend"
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
