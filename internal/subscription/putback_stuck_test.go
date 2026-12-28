package subscription

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// hangingReader does not answer while hang is set, until its context ends.
type hangingReader struct {
	*fakeReader
	hang atomic.Bool
}

func (r *hangingReader) Read(ctx context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	if r.hang.Load() {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return r.fakeReader.Read(ctx, items)
}

// TestPolledRefreshFunc_SuspectItems: an item becomes a suspect, or answers
// again, while a reply is being sent. The client learns of both, whether it
// gets that reply or not, even if the value afterwards is within the
// deadband of the one it had before: E_TIMEDOUT is what it saw last, or has
// yet to see.
func TestPolledRefreshFunc_SuspectItems(t *testing.T) {
	for _, tc := range []struct {
		hungBefore, buffered, delivered bool
		want                            string // of the next refresh
	}{
		{true, true, true, "101"},
		{true, true, false, "E_TIMEDOUT 101"},
		{true, false, true, "101"},
		{true, false, false, "101"},
		{false, true, true, "E_TIMEDOUT 101"},
		{false, true, false, "E_TIMEDOUT 101"},
		{false, false, true, "101"},
		{false, false, false, "101"},
	} {
		for _, all := range []bool{false, true} {
			t.Run(fmt.Sprintf("%+v all=%v", tc, all), func(t *testing.T) {
				r, fake := &hangingReader{fakeReader: newFakeReader()}, clocktest.New(testEpoch)
				m := newRangedManager(r, fake, Config{ReapInterval: time.Hour, PollTimeout: 50 * time.Millisecond})
				t.Cleanup(func() { shutdownManager(t, m) })
				ref := backend.ItemRef{ItemName: "it"}
				r.Set(ref, xmlda.NewInt32(100))
				h := subscribe(t, m, CreateItemRequest{Ref: ref, RequestedSamplingRate: time.Second, Deadband: 10, EnableBuffering: tc.buffered})
				it := m.subs[h].items[0]
				until := func(suspect bool) {
					t.Helper()
					r.hang.Store(suspect)
					eventually(t, 10*time.Second, fmt.Sprintf("suspect = %v", suspect), func() bool {
						fake.Advance(time.Second)
						it.mu.Lock()
						defer it.mu.Unlock()
						return it.lastResultID.IsError() == suspect
					})
				}
				refresh := func(all bool, deliver func() error) string {
					t.Helper()
					var got []string
					if err := m.PolledRefreshFunc(context.Background(), RefreshRequest{Handles: []Handle{h}, ReturnAllItems: all}, func(res *RefreshResult) error {
						for _, s := range res.Subscriptions {
							for _, e := range s.Items {
								if v, err := e.Sample.Value.Int32(); e.HaveSample && err == nil {
									got = append(got, fmt.Sprint(v))
								} else {
									got = append(got, e.ResultID.Local)
								}
							}
						}
						return deliver()
					}); err != nil {
						t.Fatal(err)
					}
					return strings.Join(got, " ")
				}
				deliver := func() error { return nil }

				refresh(true, deliver) // the client has 100
				if tc.hungBefore {
					until(true)
				}
				refresh(all, func() error {
					if !tc.hungBefore {
						until(true)
					}
					r.Set(ref, xmlda.NewInt32(101))
					until(false)
					if !tc.delivered {
						return errLost
					}
					return nil
				})
				if got := refresh(false, deliver); got != tc.want {
					t.Errorf("the next refresh returned %q, want %q", got, tc.want)
				}
				if got := refresh(false, deliver); got != "" {
					t.Errorf("the one after it returned %q, want nothing", got)
				}
			})
		}
	}
}
