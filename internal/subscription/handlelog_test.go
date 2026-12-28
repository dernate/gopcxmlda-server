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
	left := &hangUpReader{fakeReader: good()}
	for name, tc := range map[string]struct {
		reader backend.Reader
		before func(m *Manager)
		after  func(fake *clocktest.Fake)
		want   []string
	}{
		"poll fails": {poll, nil, func(fake *clocktest.Fake) {
			poll.failing = true
			fake.Advance(time.Second)
			fake.Advance(time.Second)
		}, []string{"poll failed", "poll failed"}},
		"no watch": {&failingWatchReader{good()}, nil, nil, []string{"WatchItems failed"}},
		"no call left for the watch": {&failingWatchReader{good()}, func(m *Manager) {
			m.optionalGate = newCallGate("full", 0, 0, 0, 0)
		}, nil, []string{"WatchItems not attempted"}},
		"client hangs up": {left, nil, nil, []string{"request ended while awaiting WatchItems"}},
		"watch breaks": {push, nil, func(*clocktest.Fake) {
			push.Push(backend.ChangeEvent{Ref: ref, Err: errors.New("gone")})
		}, []string{"item watch broke"}},
		"watch ends":       {unclean, nil, func(*clocktest.Fake) { unclean.CloseUnclean() }, []string{"channel closed unexpectedly"}},
		"abandoned by all": {good(), nil, func(fake *clocktest.Fake) { fake.Advance(time.Hour) }, []string{"abandoned and reaped"}},
	} {
		t.Run(name, func(t *testing.T) {
			fake, log := clocktest.New(testEpoch), newLogCounter()
			m := NewManager(backend.Backend{Reader: tc.reader}, fake, everyLevel{log}, nil,
				Config{ReapInterval: 10 * time.Minute, DefaultSamplingRate: time.Second})
			defer shutdownManager(t, m)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			left.hangUp = cancel
			if tc.before != nil {
				tc.before(m)
			}
			res, err := m.Create(ctx, CreateRequest{ReturnValuesOnReply: true, Items: []CreateItemRequest{{Ref: ref}}, SubscriptionPingRate: time.Minute})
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

// hangUpReader has the client of the Subscribe hang up during WatchItems, which
// goes on until nobody wants the watch any more.
type hangUpReader struct {
	*fakeReader
	hangUp func()
}

func (r *hangUpReader) WatchItems(ctx context.Context, _ []backend.WatchRequest) (<-chan backend.ChangeEvent, error) {
	r.hangUp()
	<-ctx.Done()
	return nil, ctx.Err()
}

// TestWait_ReportsCountedEvents: what goes wrong while the background
// goroutines end is logged as well, after the last of them.
func TestWait_ReportsCountedEvents(t *testing.T) {
	log, release := newLogCounter(), make(chan struct{})
	m := NewManager(backend.Backend{Reader: newFakeReader()}, clocktest.New(testEpoch), log, nil, Config{ReapInterval: time.Hour})
	m.goTracked(func() {
		<-release
		for range 3 {
			m.problems.Log(m.clock.Now(), m.log.Warn, "watch", "A", "it broke")
		}
	})
	m.BeginShutdown()
	done := make(chan error)
	go func() { done <- m.Wait(context.Background()) }()
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if log.count("only counted") != 2 || log.count("count2") != 1 { // the first says that more will be
		t.Errorf("want one entry, and one about the other two events:\n%s", strings.Join(log.lines, "\n"))
	}
}
