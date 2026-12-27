package subscription

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestLog_HasNoWholeHandle: whoever can read the log could use each
// subscription named in it. TestMain checks what the other tests of this
// package log; here are the entries that name one, and what they are to say.
func TestLog_HasNoWholeHandle(t *testing.T) {
	ref := backend.ItemRef{ItemName: "a"}
	good := func() *fakeReader {
		r := newFakeReader()
		r.Set(ref, xmlda.NewInt32(1))
		return r
	}
	push := &pushReader{fakeReader: good()}
	unclean := &uncleanCloseReader{fakeReader: good()}
	poll := &failingPollReader{fakeReader: good()}
	for name, tc := range map[string]struct {
		reader backend.Reader
		after  func(fake *clocktest.Fake)
		want   []string
	}{
		"poll fails": {poll, func(fake *clocktest.Fake) {
			poll.failing = true
			fake.Advance(time.Second)
			fake.Advance(time.Second)
		}, []string{"poll failed", "poll failed"}},
		"no watch": {&failingWatchReader{good()}, nil, []string{"WatchItems failed"}},
		"watch breaks": {push, func(*clocktest.Fake) {
			push.Push(backend.ChangeEvent{Ref: ref, Err: errors.New("gone")})
		}, []string{"item watch broke"}},
		"watch ends":       {unclean, func(*clocktest.Fake) { unclean.CloseUnclean() }, []string{"channel closed unexpectedly"}},
		"abandoned by all": {good(), func(fake *clocktest.Fake) { fake.Advance(time.Hour) }, []string{"abandoned and reaped"}},
	} {
		t.Run(name, func(t *testing.T) {
			fake, log := clocktest.New(testEpoch), newLogCounter()
			m := NewManager(backend.Backend{Reader: tc.reader}, fake, everyLevel{log}, nil,
				Config{ReapInterval: 10 * time.Minute, DefaultSamplingRate: time.Second})
			defer shutdownManager(t, m)
			res, err := m.Create(context.Background(), CreateRequest{Items: []CreateItemRequest{{Ref: ref}}, SubscriptionPingRate: time.Minute})
			if err != nil {
				t.Fatal(err)
			}
			if tc.after != nil {
				tc.after(fake)
			}
			eventually(t, 5*time.Second, "the entries", func() bool { return log.count(string(res.Handle[:8])) >= len(tc.want) })
			for _, want := range tc.want {
				if log.count(want) != len(tc.want) {
					t.Errorf("no entry %q", want)
				}
			}
			if log.count(string(res.Handle)) != 0 {
				t.Errorf("the log has the whole handle %s:\n%s", res.Handle, strings.Join(log.lines, "\n"))
			}
		})
	}
}

// failingPollReader is a fakeReader that can stop working.
type failingPollReader struct {
	*fakeReader
	failing bool
}

func (r *failingPollReader) Read(ctx context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	if r.failing {
		return nil, errors.New("device unreachable")
	}
	return r.fakeReader.Read(ctx, items)
}
