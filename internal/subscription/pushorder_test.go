package subscription

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/telemetry"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestPush_EventsArePutInOrderOfTime: "The server is required to return values
// for any particular item in chronological order" (§2.5.4, p.18). Pushed events
// are delivered in the order of their timestamps, and those older than what the
// client already has are dropped. The item was last read at t100.
func TestPush_EventsArePutInOrderOfTime(t *testing.T) {
	got := pushedAndRefreshed(t, time.Second, true,
		at(2, 50),  // older than the read: dropped
		at(3, 110), // in order
		at(4, 105), // late: put before the one at t110
		at(5, 60),  // older than the read: dropped
		at(6, 100), // as old as the read, which is not older
	)
	if want := "6, t100; 4, t105; 3, t110"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// orderRun is one subscription of a single pushed item, for the steps of a
// case of TestPush_Order.
type orderRun struct {
	t       *testing.T
	m       *Manager
	h       Handle
	r       *laggingReader
	clk     *clocktest.Fake
	log     *logCounter
	polled  bool
	drained func()
}

// outcome is what one refresh of an orderRun returns.
func (o *orderRun) outcome(res *RefreshResult) string {
	var cells []string
	marked := false
	for _, s := range res.Subscriptions {
		for _, it := range s.Items {
			mark := ""
			if it.ResultID == xmlda.SuccessDataQueueOverflow {
				mark, marked = "!", true
			}
			if !it.HaveSample {
				cells = append(cells, it.ResultID.Local)
				continue
			}
			v, _ := it.Sample.Value.Float64()
			when := renderSeconds(it.Sample.Timestamp)
			if it.Sample.Timestamp.IsZero() {
				when = "no time"
			}
			cells = append(cells, fmt.Sprintf("%s%v, %s", mark, v, when))
		}
	}
	if marked != res.DataBufferOverflow {
		o.t.Errorf("DataBufferOverflow = %v, items marked = %v", res.DataBufferOverflow, marked)
	}
	return strings.Join(cells, "; ")
}

type orderStep func(o *orderRun)

// send pushes events; they have been dealt with when it returns.
func send(events ...backend.ChangeEvent) orderStep {
	return func(o *orderRun) {
		for _, ev := range events {
			o.r.ch <- ev
		}
		o.drained()
	}
}

func values(samples ...backend.ItemSample) orderStep {
	events := make([]backend.ChangeEvent, len(samples))
	for i, s := range samples {
		events[i] = push(s)
	}
	return send(events...)
}

// failureAt is an event that reports the item's watch as broken, at second sec,
// or without a timestamp if negative.
func failureAt(sec int) backend.ChangeEvent {
	e := backend.ChangeEvent{Ref: tableRef, Err: errors.New("watch broke")}
	e.Sample.Timestamp = at(0, sec).Timestamp
	return e
}

func expect(want string) orderStep { return expectRefresh(false, want) }

func expectRefresh(all bool, want string) orderStep {
	return func(o *orderRun) {
		o.t.Helper()
		res, err := o.m.PolledRefresh(context.Background(), RefreshRequest{Handles: []Handle{o.h}, ReturnAllItems: all})
		if err != nil {
			o.t.Fatalf("PolledRefresh: %v", err)
		}
		if got := o.outcome(&res); got != want {
			o.t.Errorf("refresh: got %q, want %q", got, want)
		}
	}
}

// lostWhile refreshes, has during happen before the reply is lost, and expects
// nothing of the reply.
func lostWhile(during orderStep) orderStep {
	return func(o *orderRun) {
		err := o.m.PolledRefreshFunc(context.Background(), RefreshRequest{Handles: []Handle{o.h}}, func(*RefreshResult) error {
			during(o)
			return errLost
		})
		if err != nil {
			o.t.Fatalf("PolledRefreshFunc: %v", err)
		}
	}
}

// verify lets a sampling period go by and waits for the read it brings.
func verify(o *orderRun) {
	o.t.Helper()
	o.m.mu.RLock()
	s := o.m.subs[o.h]
	o.m.mu.RUnlock()
	n := s.rereads.Load()
	waitForPending(o.t, o.clk, 2) // the reaper's and the verification's
	o.clk.Advance(time.Second)
	eventually(o.t, patience, "the read after a late event", func() bool { return s.rereads.Load() > n })
}

// TestPush_Order has the rules by which pushed events are put in the order of
// their timestamps, case by case. Unless said otherwise the item is read as 1
// at t100 when it is subscribed to, that value is delivered, it has
// EnableBuffering and no Deadband, and the clock stands still.
func TestPush_Order(t *testing.T) {
	type setup struct {
		reads      []backend.ItemSample // Subscribe's, the one after the watch, verifications
		unbuffered bool
		noValues   bool // ReturnValuesOnReply false
		band       float64
		cfg        Config
		start      time.Duration // the clock at the start
		polled     bool
		steps      []orderStep
		dropped    int // events logged or counted as dropped
		setBack    int
	}
	read := func(values ...backend.ItemSample) []backend.ItemSample { return values }
	at100 := read(at(100, 100), at(100, 100))
	for _, tc := range []struct {
		name string
		setup
	}{
		{"1 out of order and too old", setup{dropped: 2, steps: []orderStep{
			values(at(2, 50), at(3, 110), at(4, 105), at(5, 60), at(6, 100)), expect("6, t100; 4, t105; 3, t110")}}},
		{"2 equal times keep the order of arrival", setup{steps: []orderStep{
			values(at(2, 110), at(3, 110)), expect("2, t110; 3, t110")}}},
		{"3 an event without a time takes its place", setup{steps: []orderStep{
			values(at(2, 110), at(3, -1), at(4, 105), at(5, 111)), expect("4, t105; 2, t110; 3, no time; 5, t111")}}},
		{"4 unbuffered, older than the pending one", setup{unbuffered: true, steps: []orderStep{
			values(at(3, 110), at(4, 105)), expect("3, t110")}}},
		{"5 older than what a refresh took", setup{dropped: 1, steps: []orderStep{
			values(at(3, 110)), expect("3, t110"), values(at(4, 105), at(5, 110)), expect("5, t110")}}},
		{"6 late and no change", setup{steps: []orderStep{
			values(at(2, 110), at(1, 105)), expect("2, t110")}}},
		{"7 late and earlier than the same value", setup{steps: []orderStep{
			values(at(2, 110), at(3, 120), at(3, 115)), expect("2, t110; 3, t115")}}},
		{"8 deadband, the present value follows", setup{reads: at100, band: 10, steps: []orderStep{
			values(at(105, 110), at(120, 105)), expect("120, t105; 105, t110")}}},
		{"8 deadband, unbuffered", setup{reads: at100, band: 10, unbuffered: true, steps: []orderStep{
			values(at(105, 110), at(120, 105)), expect("105, t110")}}},
		{"9 deadband, the successors go", setup{reads: at100, band: 10, steps: []orderStep{
			values(at(110, 110), at(120, 120), at(112, 105)), expect("112, t105")}}},
		{"10 buffer full", setup{cfg: Config{MaxBufferedSamplesPerItem: 2}, steps: []orderStep{
			values(at(2, 110), at(3, 120), at(4, 105)), expect("!2, t110; 3, t120")}}},
		{"11 shared budget used up", setup{cfg: Config{MaxTotalBufferedSamples: 1}, steps: []orderStep{
			values(at(3, 110), at(4, 105)), expect("!3, t110")}}},
		{"12 late event during a condition", setup{steps: []orderStep{
			send(push(at(2, 110)), failureAt(-1), push(at(3, 105))), expect("3, t105; 2, t110; E_FAIL; 2, t110")}}},
		{"13 late condition", setup{steps: []orderStep{
			send(push(at(2, 110)), failureAt(105)), expect("E_FAIL; 2, t110")}}},
		// The condition's time does not count: the next value ends it in order.
		{"14 condition with a later time", setup{steps: []orderStep{
			send(failureAt(120), push(at(3, 110))), expect("E_FAIL; 3, t110")}}},
		{"15 condition older than the client's value", setup{dropped: 1, steps: []orderStep{
			send(failureAt(50)), expect("")}}},
		{"16 time set back after a delivery", setup{reads: read(at(1, 100), at(1, 100), at(3, 102)), dropped: 1, setBack: 1, steps: []orderStep{
			values(at(2, 200)), expect("2, t200"), values(at(3, 101)), verify, expect("3, t102"),
			values(at(4, 103)), expect("4, t103")}}},
		{"17 time set back with changes pending", setup{reads: read(at(1, 100), at(1, 100), at(3, 102)), setBack: 1, steps: []orderStep{
			values(at(2, 200), at(3, 101)), verify, expect("3, t101; 2, t200; 3, t102")}}},
		{"18 older than the Subscribe, value not returned", setup{noValues: true, dropped: 1, steps: []orderStep{
			values(at(2, 95)), expect("1, t100")}}},
		{"19 reply lost", setup{dropped: 1, steps: []orderStep{
			values(at(2, 110)), lostWhile(values(at(3, 105), at(4, 120))), expect("2, t110; 4, t120")}}},
		{"20 the server's own stamp is no floor", setup{start: 200 * time.Second, steps: []orderStep{
			expectRefresh(true, "1, t200"), values(at(2, 199)), expect("2, t199")}}},
		// An event in order does not look at the floor, so the case before this
		// one does not tell where that is. A late one does.
		{"20 nor for a late event that follows", setup{start: 200 * time.Second, steps: []orderStep{
			expectRefresh(true, "1, t200"), values(at(3, 150), at(2, 120)), expect("2, t120; 3, t150")}}},
		// What is pending when the time is set back must not stay ordered by
		// the old time. The read says nothing new here.
		{"22 set back with a change pending, then late", setup{reads: read(at(1, 100), at(1, 100), at(2, 102)), setBack: 1, steps: []orderStep{
			values(at(2, 200), at(1, 101)), verify, values(at(4, 104), at(3, 103)), expect("2, t200; 3, t103; 4, t104")}}},
		{"23 set back while a reply is lost", setup{reads: read(at(1, 100), at(1, 100), at(2, 102)), dropped: 1, setBack: 1, steps: []orderStep{
			values(at(2, 200)), lostWhile(func(o *orderRun) { values(at(1, 101))(o); verify(o) }),
			values(at(4, 104), at(3, 103)), expect("2, t200; 3, t103; 4, t104")}}},
		// What a late event is compared with, if it comes before all pending
		// changes, is what was handed out before them.
		{"24 late before all that is pending", setup{steps: []orderStep{
			values(at(2, 110)), expect("2, t110"), values(at(2, 130), at(3, 120), at(2, 115)), expect("3, t120; 2, t130")}}},
		{"21 polled items are left alone", setup{polled: true, reads: read(at(1, 100), at(5, 110), at(6, 108))}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.reads == nil {
				tc.reads = read(at(1, 100))
			}
			o := &orderRun{t: t, r: &laggingReader{reads: tc.reads, ch: make(chan backend.ChangeEvent)},
				clk: clocktest.New(testEpoch.Add(tc.start)), log: newLogCounter()}
			var reader backend.Reader = o.r
			if tc.polled {
				reader = struct{ backend.Reader }{o.r}
			}
			tc.cfg.ReapInterval = time.Hour
			o.m = NewManager(backend.Backend{Reader: reader, Properties: euRange(100)}, o.clk, o.log, telemetry.NoopMetrics(), tc.cfg)
			shut := false
			defer func() {
				if !shut {
					shutdownManager(t, o.m)
				}
			}()
			res, err := o.m.Create(context.Background(), CreateRequest{ReturnValuesOnReply: !tc.noValues,
				Items: []CreateItemRequest{{Ref: tableRef, RequestedSamplingRate: time.Second, Deadband: tc.band, EnableBuffering: !tc.unbuffered}}})
			if err != nil {
				t.Fatalf("Create: %v", err)
			}
			o.h = res.Handle

			if tc.polled {
				for n := 2; n <= 3; n++ {
					waitForPending(t, o.clk, 2)
					o.clk.Advance(time.Second)
					eventually(t, patience, "the poll", func() bool { return o.r.count() >= n })
				}
				expect("5, t110; 6, t108")(o)
				return
			}
			o.drained = drainPoint(t, o.m, o.h, o.r)
			o.drained()
			for _, step := range tc.steps {
				step(o)
			}
			const dropped, setBack = "pushed event was dropped", "the item's time goes back"
			if got, want := o.log.count(dropped), min(tc.dropped, 1); got != want {
				t.Errorf("%d lines about dropped events, want %d", got, want)
			}
			if got := o.log.count(setBack); got != tc.setBack {
				t.Errorf("%d lines about a time set back, want %d", got, tc.setBack)
			}
			shutdownManager(t, o.m)
			shut = true
			if tc.dropped > 1 && o.log.count(fmt.Sprintf("count%d", tc.dropped-1)) != 1 {
				t.Errorf("want a line counting %d further drops: %q", tc.dropped-1, o.log.lines)
			}
		})
	}
}

// TestPush_TimesHaveNoMonotonicReading: a sample's time orders it as the client
// sees it. Two times with a monotonic reading, as time.Now gives them, would be
// compared by that, and after a step of the wall clock the visible ones could go
// back.
func TestPush_TimesHaveNoMonotonicReading(t *testing.T) {
	now := time.Now()
	if got := timeOf(backend.ItemSample{Timestamp: now}, time.Time{}); got != now.Round(0) {
		t.Errorf("got %v, want %v", got, now.Round(0))
	}
}
