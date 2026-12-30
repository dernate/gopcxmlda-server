package subscription

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// modelState is what an item reads as, and what an entry of a refresh says.
type modelState struct {
	val  int32
	bad  bool // the quality
	code xmlda.ErrorCode
}

func (s modelState) sample(now time.Time) backend.ItemSample {
	if s.code.IsError() {
		return backend.ItemSample{}
	}
	q := xmlda.NewGoodQuality()
	if s.bad {
		q = xmlda.NewQuality(xmlda.QualityBad, xmlda.LimitNone, 0)
	}
	return backend.ItemSample{Value: xmlda.NewInt32(s.val), Quality: q, Timestamp: now}
}

// visible is what a client sees of s: neither a value nor a quality with a
// critical code, and no value with a bad quality.
func (s modelState) visible() modelState {
	if s.code.IsError() {
		return modelState{code: s.code}
	}
	if s.bad {
		s.val = 0
	}
	return s
}

// modelItem is the reference: how the changes of an item follow from the
// samples, without any limit, buffer or lost reply. changes[:inFlight] are
// part of a refresh that is being delivered.
type modelItem struct {
	name     string
	deadband float64
	buffered bool
	state    modelState
	ref      modelState // the last change, or what a refresh reported since
	changes  []modelState
	inFlight int
}

func (it *modelItem) observe(s modelState) {
	prev := it.state
	it.state = s
	s = s.visible()
	if s.code.IsError() {
		if prev.code != s.code {
			it.changes = append(it.changes, s)
		}
		return
	}
	changed := prev.code != s.code || it.ref.bad != s.bad
	if !changed && it.ref.val != s.val {
		changed = math.Abs(float64(s.val-it.ref.val)) >= it.deadband // of a range of 100
	}
	if changed {
		it.ref = s
		it.changes = append(it.changes, s)
	}
}

// report is what a refresh returns if there are no limits.
func (it *modelItem) report(all bool) []modelState {
	out := it.changes
	current := it.state.visible()
	switch {
	case !it.buffered && all:
		return []modelState{current}
	case !it.buffered:
		return out[max(len(out)-1, 0):]
	case all && (len(out) == 0 || out[len(out)-1] != current):
		return append(out[:len(out):len(out)], current)
	}
	return out
}

func (it *modelItem) settle(delivered bool, sent *modelState) {
	if delivered {
		it.changes = append([]modelState(nil), it.changes[it.inFlight:]...)
		if sent != nil && !sent.code.IsError() && len(it.changes) == 0 {
			it.ref = *sent
			it.observe(it.state)
		}
	}
	it.inFlight = 0
}

// modelReader serves the model's items by polling, or, with events set, by
// pushing.
type modelReader struct {
	mu    sync.Mutex
	items map[string]modelState
	clk   *clocktest.Fake
}

func (r *modelReader) Read(_ context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]backend.Result[backend.ItemSample], len(items))
	for i, it := range items {
		s := r.items[it.Ref.ItemName]
		out[i] = backend.Result[backend.ItemSample]{ResultID: s.code, Value: s.sample(r.clk.Now())}
	}
	return out, nil
}

type modelPusher struct {
	*modelReader
	mu     sync.Mutex
	events []chan backend.ChangeEvent
}

func (r *modelPusher) WatchItems(context.Context, []backend.WatchRequest) (<-chan backend.ChangeEvent, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	ch := make(chan backend.ChangeEvent)
	r.events = append(r.events, ch)
	return ch, nil
}

var errModelPanic = errors.New("model: panic instead of a reply")

// TestRefreshModel compares refreshes with the reference in modelItem, with
// random changes, limits, deadbands, qualities and codes, buffered and
// unbuffered items, and with deliveries that succeed, are reduced, fail or
// panic, while further changes come in. Whatever a refresh leaves out must be
// covered by DataBufferOverflow, and nothing else may be.
//
// SUBSCRIPTION_MODEL_SEEDS sets another number of runs, of 1000 steps each.
func TestRefreshModel(t *testing.T) {
	seeds := 15
	if s := os.Getenv("SUBSCRIPTION_MODEL_SEEDS"); s != "" {
		seeds, _ = strconv.Atoi(s)
	}
	stats := map[string]int{}
	for seed := range seeds {
		for _, push := range []bool{false, true} {
			if runRefreshModel(t, int64(seed), push, 1000, stats); t.Failed() {
				return
			}
		}
	}
	t.Logf("%d runs: %v", 2*seeds, stats)
	for _, k := range []string{"delivered", "failed", "panicked", "gaps", "suppressed by a deadband"} {
		if stats[k] == 0 {
			t.Errorf("the model never had: %s", k)
		}
	}
}

func runRefreshModel(t *testing.T, seed int64, push bool, steps int, stats map[string]int) {
	rng, clk := rand.New(rand.NewSource(seed)), clocktest.New(testEpoch)
	r := &modelReader{items: map[string]modelState{}, clk: clk}
	pusher := &modelPusher{modelReader: r}
	be := backend.Backend{Reader: r, Properties: euRange(100)}
	if push {
		be.Reader = pusher
	}
	cfg := Config{ReapInterval: 1000 * time.Hour, MaxBufferedSamplesPerItem: 1 + rng.Intn(8), MaxTotalBufferedSamples: []int{0, 3, 10, 25}[rng.Intn(4)]}
	m := NewManager(be, clk, nil, nil, cfg)
	defer shutdownManager(t, m)
	step := 0
	fail := func(format string, args ...any) {
		t.Helper()
		t.Fatalf("seed %d push %v step %d: %s", seed, push, step, fmt.Sprintf(format, args...))
	}

	var items []*modelItem
	var handles []Handle
	for s := range 3 {
		var reqs []CreateItemRequest
		for k := range 2 {
			it := &modelItem{name: fmt.Sprintf("%d%d", s, k), buffered: rng.Intn(3) > 0, deadband: []float64{0, 10, 30}[rng.Intn(3)],
				state: modelState{val: 100}, ref: modelState{val: 100}}
			items = append(items, it)
			r.mu.Lock() // the subscriptions before this one are polling
			r.items[it.name] = it.state
			r.mu.Unlock()
			reqs = append(reqs, CreateItemRequest{Ref: backend.ItemRef{ItemName: it.name}, RequestedSamplingRate: time.Second,
				Deadband: it.deadband, EnableBuffering: it.buffered})
		}
		h := subscribe(t, m, reqs...)
		handles = append(handles, h)
		if push { // one after the other, so that pusher.events has their order
			s := m.subs[h]
			eventually(t, 10*time.Second, "the re-read after the watch began", func() bool { return s.rereads.Load() == 1 })
		}
	}

	// change moves some items and has the engine see it. Values walk by up
	// to 12, so that deadbands suppress some of the steps.
	change := func() {
		var moved []*modelItem
		r.mu.Lock()
		for _, it := range items {
			if rng.Intn(2) == 0 {
				continue
			}
			s := it.state
			s.val += int32(rng.Intn(25) - 12)
			s.bad = rng.Intn(10) == 0
			s.code = xmlda.ErrorCode{}
			switch rng.Intn(10) {
			case 0:
				s.code = xmlda.ErrAccessDenied
			case 1:
				s.code = xmlda.ErrorCode{QName: xmlda.QName{Space: "urn:v", Local: "S_V"}}
			}
			n := len(it.changes)
			if it.observe(s); len(it.changes) == n && !s.code.IsError() && s.val != it.ref.val {
				stats["suppressed by a deadband"]++
			}
			r.items[it.name] = s
			moved = append(moved, it)
		}
		r.mu.Unlock()
		clk.Advance(time.Second)
		if !push {
			return
		}
		for _, it := range moved {
			ev := backend.ChangeEvent{Ref: backend.ItemRef{ItemName: it.name}, Sample: it.state.sample(clk.Now())}
			if ev.ResultID = it.state.code; ev.ResultID.IsError() && it.state.val%2 == 0 {
				ev.ResultID, ev.Err = xmlda.ErrorCode{}, &backend.Error{Code: it.state.code}
			}
			ch := pusher.events[it.name[0]-'0']
			ch <- ev
			ch <- backend.ChangeEvent{Ref: backend.ItemRef{ItemName: "nobody's"}} // taken once ev has been dealt with
		}
	}

	// Beyond the budget there may be one entry per item, the latest, and
	// while others of the item are being sent, one more.
	checkLimits := func(sending, floors int64) {
		var used, buffering int64
		for _, s := range m.subs {
			for _, it := range s.items {
				it.mu.Lock()
				if it.enableBuffering {
					used += int64(len(it.buffer))
					buffering++
				}
				for i, u := range it.buffer {
					if u.at.After(it.newest) || i > 0 && u.at.Before(it.buffer[i-1].at) {
						fail("item %s: entries out of order, or newer than the item's newest time: %+v", it.ref.ItemName, it.buffer)
					}
				}
				if it.floor.After(it.newest) || it.enableBuffering && len(it.buffer) > 0 && it.base.at.After(it.buffer[0].at) {
					fail("item %s: floor %v, newest %v, base %v, buffer %+v", it.ref.ItemName, it.floor, it.newest, it.base.at, it.buffer)
				}
				if len(it.buffer) > cfg.MaxBufferedSamplesPerItem {
					fail("%d entries buffered for one item", len(it.buffer))
				}
				it.mu.Unlock()
			}
		}
		if cfg.MaxTotalBufferedSamples > 0 {
			if n := m.budget.count(); n != used+sending {
				fail("%d budget slots taken, but %d entries buffered and %d being sent", n, used, sending)
			}
			if limit := int64(cfg.MaxTotalBufferedSamples) + floors*buffering; used+sending > limit {
				fail("%d entries held, more than %d", used+sending, limit)
			}
		}
	}

	check := func(res *RefreshResult, all bool, polled map[Handle]bool) {
		got := map[string][]modelState{}
		marked := map[string]bool{}
		for _, s := range res.Subscriptions {
			for _, e := range s.Items {
				st := modelState{code: e.ResultID}
				if e.ResultID == xmlda.SuccessDataQueueOverflow {
					if marked[e.Ref.ItemName] {
						fail("item %s is marked twice", e.Ref.ItemName)
					}
					marked[e.Ref.ItemName] = true
				}
				if e.HaveSample {
					st.val, _ = e.Sample.Value.Int32()
					st.bad = e.Sample.Quality.QualityField() != xmlda.QualityGood
				}
				st = st.visible()
				got[e.Ref.ItemName] = append(got[e.Ref.ItemName], st)
			}
		}
		// The mark is on an entry in place of its own success code, if it has one.
		same := func(have, want modelState) bool {
			if have.code == xmlda.SuccessDataQueueOverflow && !want.code.IsError() {
				have.code = want.code
			}
			return have == want
		}
		lost := false
		for i, it := range items {
			want := []modelState(nil)
			if polled[handles[i/2]] {
				want = it.report(all)
			}
			have := got[it.name]
			if (len(want) == 0) != (len(have) == 0) || len(want) > 0 && !same(have[len(have)-1], want[len(want)-1]) {
				fail("item %+v: got %v, want %v", it, have, want)
			}
			k := 0
			markable := false
			for _, s := range have { // a subsequence, in order
				for k < len(want) && !same(s, want[k]) {
					k++
				}
				if k == len(want) {
					fail("item %+v: got %v, want %v", it, have, want)
				}
				k++
				if !markable && !s.code.IsError() {
					markable = true
					if marked[it.name] && s.code != xmlda.SuccessDataQueueOverflow {
						fail("item %+v: got %v, want the mark on the oldest entry without an error", it, have)
					}
				}
			}
			gap := len(have) < len(want)
			lost = lost || gap
			if gap {
				stats["gaps"]++
			}
			if marked[it.name] != (gap && markable) {
				fail("item %+v: got %v, want %v, but marked = %v", it, have, want, marked[it.name])
			}
		}
		if res.DataBufferOverflow != lost {
			fail("DataBufferOverflow = %v, but changes missing = %v", res.DataBufferOverflow, lost)
		}
	}

	refresh := func(outcome int) {
		polled := map[Handle]bool{}
		var hs []Handle
		for _, h := range handles {
			if rng.Intn(2) == 0 {
				hs, polled[h] = append(hs, h), true
			}
		}
		if len(hs) == 0 {
			hs, polled[handles[0]] = handles[:1], true
		}
		all := rng.Intn(3) == 0
		sent := map[*modelItem]*modelState{}
		defer func() {
			if p := recover(); p != nil && p != any(errModelPanic) {
				panic(p)
			}
			for i, it := range items {
				if polled[handles[i/2]] {
					it.settle(outcome <= 1, sent[it])
				}
			}
			checkLimits(0, 1)
		}()
		err := m.PolledRefreshFunc(context.Background(), RefreshRequest{Handles: hs, ReturnAllItems: all}, func(res *RefreshResult) error {
			if outcome == 1 || outcome == 2 {
				// With less, items wait for a later refresh, which the model
				// does not know; see TestReduce_EveryLossIsReportedOnce.
				room := len(items) + rng.Intn(8)
				if !all && rng.Intn(8) == 0 {
					room = 0 // the latest of each
				}
				res.Reduce(int64(room), func(RefreshItemResult) int64 { return 1 })
			}
			check(res, all, polled)
			var sending int64
			for i, it := range items {
				if polled[handles[i/2]] {
					it.inFlight = len(it.changes)
					if all {
						s := it.state.visible()
						sent[it] = &s
					}
				}
			}
			for _, si := range res.sending {
				if si.it.enableBuffering {
					sending += int64(len(si.updates))
				}
			}
			for range rng.Intn(4) {
				change()
				checkLimits(sending, 2)
			}
			switch outcome {
			case 0, 1:
				stats["delivered"]++
				return nil
			case 2, 3:
				stats["failed"]++
				return errLost
			}
			stats["panicked"]++
			panic(errModelPanic)
		})
		if err != nil {
			fail("%v", err)
		}
	}
	for ; step < steps; step++ {
		change()
		checkLimits(0, 1)
		if rng.Intn(3) == 0 {
			refresh(rng.Intn(5))
		}
	}
	refresh(0)
}
