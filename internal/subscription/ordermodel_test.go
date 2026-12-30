package subscription

import (
	"context"
	"fmt"
	"math"
	"math/rand"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/telemetry"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// The model of TestPush_OrderModel is written from the rules by which pushed
// events are ordered, not from the code that does it. Times are whole seconds
// after testEpoch, so that equal ones are frequent.

// orderState is a value or a condition of an item.
type orderState struct {
	val  int
	code xmlda.ErrorCode // zero or a failure
}

func (s orderState) String() string {
	if s.code.IsError() {
		return s.code.Local
	}
	return strconv.Itoa(s.val)
}

// orderEntry is a change: a state, the time it says (-1 for none, and for a
// condition, which says none) and its place in time.
type orderEntry struct {
	orderState
	ts, at int
}

func (e orderEntry) String() string {
	if e.ts < 0 {
		return e.orderState.String()
	}
	return fmt.Sprintf("%v@%d", e.orderState, e.ts)
}

// orderItem is what the rules say about one item.
type orderItem struct {
	name     string
	buffered bool
	band     int

	// T, floor and late are the newest time known, the newest handed out and
	// that of the last late event since the last one in order (0: none).
	T, floor, late int
	// present is the item's state: a failure in code, and the last good value
	// with its time.
	present orderEntry
	// before is the state that precedes the pending changes; none, if the
	// client has not had one.
	before   orderEntry
	none     bool
	pending  []orderEntry
	overflow bool

	// A refresh in progress has taken taken, which followed takenBefore.
	taken         []orderEntry
	takenBefore   orderEntry
	takenNone     bool
	takenOverflow bool

	// What the client has got: the last dated time, and how often it may
	// still go back for a time that has been set back.
	lastDated, setBacks int

	dropped int // events that are older than floor

	// When the item is read for late events (R7), in seconds of the server's
	// clock: wanted says that it is to be, at due; readAt is when it was last
	// read, verified how often since the last event in order. reading says
	// that a read is under way, asked that an event has come late since it
	// began, and began what was known then: the number of events in order,
	// and late.
	wanted, reading, asked bool
	due, readAt, verified  int
	events                 int
	began                  struct{ events, late int }
}

// ask is what a late event does at now to the reading of an item (R7): a read
// of it, one period (a second here) later. After reads that late events have
// followed, the next comes no sooner than 2, 4, 8 ... periods after the last,
// at most a minute.
func (it *orderItem) ask(now int) {
	if it.reading {
		it.asked = true
	}
	if !it.wanted || it.reading {
		it.due = max(now+1, it.readAt+min(60, 1<<min(it.verified, 10)))
	}
	it.wanted = true
}

// heard is what an event in order does: it takes such a read back and ends the
// growing of the waits.
func (it *orderItem) heard() {
	it.verified, it.asked = 0, false
	if !it.reading {
		it.wanted = false
	}
}

// differs reports whether b is a change after a (rule R5).
func (it *orderItem) differs(a, b orderEntry) bool {
	switch {
	case a.code != b.code:
		return true
	case b.code.IsError():
		return false
	}
	return a.val != b.val && (it.band == 0 || int(math.Abs(float64(a.val-b.val))) >= it.band)
}

// last returns the change recorded last, handed out or not.
func (it *orderItem) last() (orderEntry, bool) {
	switch {
	case len(it.pending) > 0:
		return it.pending[len(it.pending)-1], true
	case len(it.taken) > 0:
		return it.taken[len(it.taken)-1], true
	}
	return it.before, !it.none
}

// presentAt returns the present state as a change at its place.
func (it *orderItem) presentAt() orderEntry {
	p := it.present
	p.at = it.T
	if p.code.IsError() {
		p.ts = -1
	}
	return p
}

// orderModel is the model of a whole subscription.
type orderModel struct {
	items          []*orderItem
	maxPer, budget int
}

// used returns the budget slots taken.
func (m *orderModel) used() int {
	n := 0
	for _, it := range m.items {
		if it.buffered {
			n += len(it.pending) + len(it.taken)
		}
	}
	return n
}

// keep makes next the pending changes of it, within the limits (rule R9).
func (m *orderModel) keep(it *orderItem, next []orderEntry) {
	if len(next) == 0 {
		it.pending = next
		return
	}
	if !it.buffered {
		it.pending = []orderEntry{next[len(next)-1]}
		return
	}
	if grow := len(next) - len(it.pending); grow > 0 && m.budget > 0 && m.used()+grow > m.budget {
		if len(next) > 1 {
			it.overflow = true
			it.before, it.none = next[len(next)-2], false
		}
		next = next[len(next)-1:]
	}
	if over := len(next) - m.maxPer; over > 0 {
		it.before, it.none, it.overflow = next[over-1], false, true
		next = next[over:]
	}
	it.pending = next
}

// add records e after all changes, if it is one (a read, or an event in
// order).
func (m *orderModel) add(it *orderItem, e orderEntry) {
	last, ok := it.last()
	if ok && !it.differs(last, e) {
		return
	}
	if len(it.pending) == 0 {
		// What preceded it is what was recorded before.
		it.before, it.none = last, !ok
	}
	m.keep(it, append(slices.Clone(it.pending), e))
}

// event applies the rules to an event: s, with the time ts or, if that is -1,
// without one. It reports whether the event came late.
func (m *orderModel) event(it *orderItem, s orderState, ts int) (late bool) {
	at := ts
	if ts < 0 {
		at = it.T // R2
	}
	fails := s.code.IsError()
	recovers := !fails && it.present.code.IsError()
	if at >= it.T {
		// In order: R1, R6.
		if fails {
			it.present.code = s.code
		} else {
			it.T, it.present = at, orderEntry{orderState: s, ts: ts}
		}
		it.late = 0
		it.events++
		it.heard()
		m.add(it, it.presentAt())
		return false
	}

	it.late = at // R7
	if recovers {
		it.present.code = xmlda.ErrorCode{} // R6
	}
	u := orderEntry{orderState: s, ts: ts, at: at}
	if fails {
		u.ts = -1
	}
	if at < it.floor { // R3
		it.dropped++
		if recovers {
			m.add(it, it.presentAt())
		}
		return true
	}
	// R4: in its place in time, behind those of the same time.
	i := 0
	for i < len(it.pending) && it.pending[i].at <= at {
		i++
	}
	prev, ok := it.before, !it.none
	if i > 0 {
		prev, ok = it.pending[i-1], true
	}
	if !it.buffered && i < len(it.pending) || ok && !it.differs(prev, u) {
		if recovers {
			m.add(it, it.presentAt())
		}
		return true
	}
	// R5: those after it that are no change against it go.
	next := append(slices.Clone(it.pending[:i]), u)
	rest := it.pending[i:]
	for len(rest) > 0 && !it.differs(u, rest[0]) {
		rest = rest[1:]
	}
	next = append(next, rest...)
	if p := it.presentAt(); it.differs(next[len(next)-1], p) {
		next = append(next, p)
	}
	if len(it.pending) == 0 {
		it.before, it.none = prev, !ok
	}
	m.keep(it, next)
	return true
}

// begin is what a read of an item, made at now for a late event, starts with.
func (it *orderItem) begin(now int) {
	it.reading, it.asked = true, false
	it.readAt = now
	it.verified++
	it.began.events, it.began.late = it.events, it.late
}

// readFails is the end of a read of it that has failed at now (R7): it is made
// again, a period later, if an event that came late has not been followed up.
func (it *orderItem) readFails(now int) {
	needed := it.late != 0 && !it.present.code.IsError()
	it.reading = false
	it.wanted = needed || it.asked
	if !it.asked {
		it.due = now + 1
	}
}

// read applies R8 to a read of a watched item that has ended well. A read says
// nothing if an event in order has come since it began. A late event that has
// come meanwhile does not count against it, and stays to be followed up.
func (m *orderModel) read(it *orderItem, val, ts int) {
	it.reading = false
	it.wanted = it.asked
	if it.events != it.began.events || it.present.code.IsError() {
		return
	}
	at := ts
	if ts < 0 {
		at = it.T
	}
	followedUp := !it.asked
	if at < it.T {
		if it.began.late == 0 || at < it.began.late {
			return
		}
		// A step back.
		it.T, it.floor = at, at
		for _, l := range [][]orderEntry{it.pending, it.taken} {
			for i := range l {
				l[i].at = min(l[i].at, at)
			}
		}
		it.before.at = min(it.before.at, at)
		it.setBacks++
	}
	it.T = at
	if followedUp {
		it.late = 0
	}
	it.present = orderEntry{orderState: orderState{val: val}, ts: ts}
	m.add(it, it.presentAt())
}

// take returns what a refresh takes of it; stamp is the time of the server.
func (m *orderModel) take(it *orderItem, all bool, stamp int) (reply []orderEntry) {
	it.taken, it.takenBefore, it.takenNone, it.takenOverflow = it.pending, it.before, it.none, it.overflow
	if len(it.pending) > 0 {
		it.before, it.none = it.pending[len(it.pending)-1], false
	}
	it.pending, it.overflow = nil, false
	reply = it.taken
	if all {
		p := it.presentAt()
		switch {
		case !it.buffered:
			reply = []orderEntry{p}
			if len(it.taken) == 0 && !p.code.IsError() {
				reply[0].ts = stamp
			}
		case len(it.taken) == 0:
			if !p.code.IsError() {
				p.ts = stamp
			}
			reply = []orderEntry{p}
		default:
			if n := it.taken[len(it.taken)-1]; n.code != p.code || !p.code.IsError() && n.val != p.val {
				reply = append(slices.Clone(it.taken), p)
			}
		}
		it.floor = max(it.floor, it.T)
	} else if len(reply) > 0 {
		it.floor = max(it.floor, reply[len(reply)-1].at)
	}
	return reply
}

// settle ends a refresh of it; sent is the present value of a ReturnAllItems
// refresh.
func (m *orderModel) settle(it *orderItem, delivered bool, sent *orderEntry) {
	taken := it.taken
	if delivered {
		it.taken = nil
		if sent != nil && !sent.code.IsError() && len(it.pending) == 0 {
			it.before, it.none = *sent, false
			m.add(it, it.presentAt())
		}
		return
	}
	for i := range taken {
		taken[i].at = min(taken[i].at, it.floor)
	}
	switch {
	case !it.buffered:
		it.taken = nil
		if len(it.pending) == 0 {
			it.pending = taken
		}
	case len(taken) == 0:
		it.taken = nil
		it.overflow = it.overflow || it.takenOverflow
	default:
		it.overflow = it.overflow || it.takenOverflow
		it.before, it.none = it.takenBefore, it.takenNone
		it.before.at = min(it.before.at, it.floor)
		all := append(slices.Clone(taken), it.pending...)
		over := len(all) - m.maxPer
		// An item keeps no entry beyond the budget that it did not have.
		if over <= 0 && len(it.pending) > 0 && m.budget > 0 && m.used() > m.budget {
			over = 1
		}
		if over > 0 {
			it.before, it.none, it.overflow = all[over-1], false, true
			all = all[over:]
		}
		it.taken, it.pending = nil, all
	}
}

// orderReader is the backend of TestPush_OrderModel. The first two reads, of
// Subscribe and after the watch, say 0 at 100 s; the test sets what the
// others say.
type orderReader struct {
	mu    sync.Mutex
	items map[string]orderEntry // what a read says; a code: it fails
	ch    chan backend.ChangeEvent
	// With started set, a read says so once it has its values, and returns
	// when resume is closed.
	started, resume chan struct{}
	now             func() time.Time
	guard           spinGuard
}

func orderSample(val, ts int) backend.ItemSample { return at(float64(val), ts) }

func (r *orderReader) Read(_ context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	r.mu.Lock()
	started, resume := r.started, r.resume
	r.started = nil
	defer func() {
		if started != nil {
			close(started)
			<-resume
		}
	}()
	defer r.mu.Unlock()
	out := make([]backend.Result[backend.ItemSample], len(items))
	spins := r.guard.spins(r.now())
	for i, it := range items {
		e := r.items[it.Ref.ItemName]
		if spins {
			e.code = xmlda.ErrorCode{}
		}
		if out[i].ResultID = e.code; !e.code.IsError() {
			out[i].Value = orderSample(e.val, e.ts)
		}
	}
	return out, nil
}

func (r *orderReader) WatchItems(context.Context, []backend.WatchRequest) (<-chan backend.ChangeEvent, error) {
	return r.ch, nil
}

// lateCounter counts, per item, the dropped events that are logged, one by one
// or counted.
type lateCounter struct {
	telemetry.Logger
	mu    sync.Mutex
	count map[string]int
}

func (d *lateCounter) Warn(msg string, kv ...any) {
	if !strings.Contains(msg, "pushed event was dropped") {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	args := map[string]any{}
	for i := 0; i+1 < len(kv); i += 2 {
		args[fmt.Sprint(kv[i])] = kv[i+1]
	}
	if n, ok := args["count"]; ok {
		d.count[strings.Trim(fmt.Sprint(args["subject"]), `" `)] += n.(int)
		return
	}
	d.count[strings.TrimSpace(fmt.Sprint(args["itemName"]))]++
}

// TestPush_OrderModel drives a pushed subscription with events in and out of
// order and without timestamps, conditions, reads after late events that may
// fail, a clock that is set back, and refreshes that are delivered, lost,
// reduced or of all items, under buffer limits, and compares the pending
// changes and every reply with the model above.
//
// SUBSCRIPTION_MODEL_SEEDS sets another number of runs, of 300 steps each, and
// SUBSCRIPTION_MODEL_FIRST_SEED the seed of the first one.
func TestPush_OrderModel(t *testing.T) {
	seeds, first := 40, 0
	if s := os.Getenv("SUBSCRIPTION_MODEL_SEEDS"); s != "" {
		seeds, _ = strconv.Atoi(s)
	}
	if s := os.Getenv("SUBSCRIPTION_MODEL_FIRST_SEED"); s != "" {
		first, _ = strconv.Atoi(s)
	}
	stats := map[string]int{}
	for seed := first; seed < first+seeds; seed++ {
		if runOrderModel(t, int64(seed), 300, stats); t.Failed() {
			return
		}
	}
	t.Logf("%d runs: %v", seeds, stats)
	for _, k := range []string{"late", "dropped", "recovered", "read", "read failed", "stepped back", "delivered",
		"during a read", "taken back", "waited",
		"lost", "reduced", "all items", "overflow", "during a refresh"} {
		if stats[k] == 0 && seeds >= 40 {
			t.Errorf("the model never had: %s", k)
		}
	}
}

func runOrderModel(t *testing.T, seed int64, steps int, stats map[string]int) {
	rng := rand.New(rand.NewSource(seed))
	// The server's clock is far ahead of the device's, so that its stamps
	// (ReturnAllItems) can be told apart.
	const serverStart = 1_000_000
	clk := clocktest.New(testEpoch.Add(serverStart * time.Second))
	r := &orderReader{items: map[string]orderEntry{}, ch: make(chan backend.ChangeEvent), now: clk.Now}
	defer func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.guard.spun {
			t.Error(repeatRule)
		}
	}()
	log := &lateCounter{Logger: telemetry.NoopLogger(), count: map[string]int{}}
	model := &orderModel{maxPer: []int{1, 2, 3, 100}[rng.Intn(4)], budget: []int{0, 0, 3}[rng.Intn(3)]}
	cfg := Config{ReapInterval: 1000 * time.Hour, MaxBufferedSamplesPerItem: model.maxPer, MaxTotalBufferedSamples: model.budget}
	m := NewManager(backend.Backend{Reader: r, Properties: euRange(100)}, clk, log, telemetry.NoopMetrics(), cfg)
	shut := false
	defer func() {
		if !shut {
			shutdownManager(t, m)
		}
	}()

	returnValues := rng.Intn(4) > 0
	goesBack := rng.Intn(3) == 0
	var reqs []CreateItemRequest
	for _, name := range []string{"a", "b"} {
		it := &orderItem{name: name, buffered: rng.Intn(3) > 0, band: []int{0, 0, 10}[rng.Intn(3)], T: 100, floor: 100,
			present: orderEntry{ts: 100}, before: orderEntry{ts: 100, at: 100}, lastDated: -1}
		model.items = append(model.items, it)
		r.items[name] = orderEntry{ts: 100}
		reqs = append(reqs, CreateItemRequest{Ref: backend.ItemRef{ItemName: name}, ClientItemHandle: name,
			RequestedSamplingRate: time.Second, Deadband: float64(it.band), EnableBuffering: it.buffered})
	}

	step := 0
	var history []string
	fail := func(format string, args ...any) {
		t.Helper()
		t.Fatalf("seed %d step %d (max per item %d, budget %d, values returned %v): %s\n%s", seed, step, model.maxPer,
			model.budget, returnValues, fmt.Sprintf(format, args...), strings.Join(history[max(len(history)-80, 0):], "\n"))
	}
	note := func(format string, args ...any) { history = append(history, fmt.Sprintf(format, args...)) }

	res, err := m.Create(context.Background(), CreateRequest{Items: reqs, ReturnValuesOnReply: returnValues})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	for _, it := range model.items {
		note("%s: buffered %v, band %d", it.name, it.buffered, it.band)
		if !returnValues {
			it.none = true
			model.add(it, it.presentAt())
		} else {
			it.lastDated = 100
		}
	}
	m.mu.RLock()
	s := m.subs[res.Handle]
	m.mu.RUnlock()
	// Not eventually, whose pauses are long: there are thousands of these.
	rereads := func(n int32) {
		t.Helper()
		for deadline := time.Now().Add(patience); s.rereads.Load() < n; time.Sleep(50 * time.Microsecond) {
			if time.Now().After(deadline) {
				t.Fatal("the read did not come")
			}
		}
	}
	rereads(1)
	idle := clk.PendingCount()
	second := 0 // of the server's clock, which only verify moves
	armed := func() bool { return model.items[0].wanted || model.items[1].wanted }
	drained := func() { r.ch <- backend.ChangeEvent{Ref: backend.ItemRef{ItemName: "nobody"}} }
	now := 100 // of the device

	event := func() {
		it := model.items[rng.Intn(2)]
		now += rng.Intn(3)
		st := orderState{val: 5 * rng.Intn(7)}
		ev := backend.ChangeEvent{Ref: backend.ItemRef{ItemName: it.name}}
		if rng.Intn(100) < 15 {
			st = orderState{code: []xmlda.ErrorCode{xmlda.ErrFail, xmlda.ErrAccessDenied}[rng.Intn(2)]}
			ev.ResultID = st.code
		}
		ts := -1
		switch rng.Intn(3) {
		case 1:
			ts = now
		case 2:
			ts = now - rng.Intn(9)
		}
		ev.Sample = orderSample(st.val, ts)
		if st.code.IsError() {
			ev.Sample = backend.ItemSample{Timestamp: ev.Sample.Timestamp}
		}
		recovering, dropped, present := !st.code.IsError() && it.present.code.IsError(), it.dropped, it.T
		wanted := it.wanted
		late := model.event(it, st, ts)
		if wanted && !it.wanted {
			stats["taken back"]++
		}
		note("event %s %v ts %d (T was %d): late %v", it.name, st, ts, present, late)
		r.ch <- ev
		drained()
		if late {
			it.ask(second)
			if it.due > second+1 {
				stats["waited"]++
			}
			stats["late"]++
			if recovering {
				stats["recovered"]++
			}
		}
		stats["dropped"] += it.dropped - dropped
	}

	// verify lets a sampling period go by, after which the items that are due
	// are read (R7). Now and then events come while the read is under way.
	verify := func() {
		for _, it := range model.items {
			val, ts := 5*rng.Intn(7), now
			switch rng.Intn(5) {
			case 0:
				ts = -1
			case 1:
				ts = now - rng.Intn(9)
			}
			e := orderEntry{orderState: orderState{val: val}, ts: ts}
			if rng.Intn(10) == 0 {
				e.code = xmlda.ErrFail
			}
			r.mu.Lock()
			r.items[it.name] = e
			r.mu.Unlock()
		}
		second++
		var read []*orderItem
		var says []orderEntry
		for _, it := range model.items {
			if it.wanted && it.due <= second {
				it.begin(second)
				read, says = append(read, it), append(says, r.items[it.name])
			}
		}
		n := s.rereads.Load()
		if len(read) == 0 {
			clk.Advance(time.Second)
			if s.rereads.Load() != n {
				fail("a read, of no item that is due")
			}
			return
		}
		started, resume := make(chan struct{}), make(chan struct{})
		r.mu.Lock()
		r.started, r.resume = started, resume
		r.mu.Unlock()
		advanced := make(chan struct{})
		go func() {
			defer close(advanced)
			clk.Advance(time.Second)
		}()
		select {
		case <-started:
		case <-time.After(patience):
			fail("the read did not come")
		}
		if rng.Intn(3) == 0 {
			for range 1 + rng.Intn(4) {
				stats["during a read"]++
				event()
			}
		}
		close(resume)
		<-advanced
		rereads(n + 1)
		for k, it := range read {
			e := says[k]
			note("read %s %d ts %d %s (T %d, late %d)", it.name, e.val, e.ts, e.code.Local, it.T, it.late)
			if e.code.IsError() {
				stats["read failed"]++
				it.readFails(second)
				continue
			}
			sb := it.setBacks
			model.read(it, e.val, e.ts)
			stats["stepped back"] += it.setBacks - sb
		}
		stats["read"]++
	}

	// compare checks the engine's pending changes against the model and the
	// rules.
	compare := func() {
		t.Helper()
		used := 0
		for i, it := range model.items {
			st := s.items[i]
			st.mu.Lock()
			var got []orderEntry
			for _, u := range st.buffer {
				got = append(got, engineEntry(u.resultID, u.haveSample, u.sample))
			}
			overflow := st.overflowed
			st.mu.Unlock()
			if it.buffered {
				used += len(got)
			}
			if !slices.EqualFunc(got, it.pending, sameEntry) {
				fail("item %s: pending %v, want %v", it.name, got, it.pending)
			}
			if overflow != it.overflow {
				fail("item %s: overflow %v, want %v", it.name, overflow, it.overflow)
			}
			// R5. Where changes have been purged, the ones on both sides can
			// be alike.
			for k := 1; k < len(got) && !overflow; k++ {
				if !it.differs(got[k-1], got[k]) {
					fail("item %s: %v has no change between two entries", it.name, got)
				}
			}
			// R11: the client ends with the present value.
			if last, ok := it.last(); ok && len(it.taken) == 0 && it.differs(last, it.presentAt()) {
				fail("item %s: the last change is %v, but the present state %v", it.name, last, it.presentAt())
			}
		}
		if model.budget > 0 {
			sending := 0
			for _, it := range model.items {
				if it.buffered {
					sending += len(it.taken)
				}
			}
			if n := int(m.budget.count()); n != used+sending {
				fail("%d budget slots, want %d", n, used+sending)
			}
		}
		// A read that has been taken back may leave its timer behind.
		if n := clk.PendingCount(); n > idle+1 || armed() && n != idle+1 && !model.items[0].reading && !model.items[1].reading {
			fail("%d timers pending, want %d (a read due: %v)", n, idle+1, armed())
		}
	}

	refresh := func() {
		all := rng.Intn(4) == 0
		reduce := rng.Intn(6) == 0
		lose := rng.Intn(4) == 0
		note("refresh: all %v, reduced %v, lost %v", all, reduce, lose)
		var want [2][]orderEntry
		var sent [2]*orderEntry
		reduced := false
		err := m.PolledRefreshFunc(context.Background(), RefreshRequest{Handles: []Handle{res.Handle}, ReturnAllItems: all}, func(rr *RefreshResult) error {
			stamp := int(clk.Now().Sub(testEpoch) / time.Second)
			wantOverflow := false
			for i, it := range model.items {
				want[i] = model.take(it, all, stamp)
				wantOverflow = wantOverflow || it.takenOverflow
				if all {
					p := it.presentAt()
					sent[i] = &p
				}
			}
			if reduce {
				reduced = rr.Reduce(int64(2+rng.Intn(4)), func(RefreshItemResult) int64 { return 1 })
			}
			got := map[string][]orderEntry{}
			for _, sub := range rr.Subscriptions {
				for _, e := range sub.Items {
					got[e.Ref.ItemName] = append(got[e.Ref.ItemName], engineEntry(e.ResultID, e.HaveSample, e.Sample))
				}
			}
			if !reduced && rr.DataBufferOverflow != wantOverflow {
				fail("DataBufferOverflow %v, want %v", rr.DataBufferOverflow, wantOverflow)
			}
			if rr.DataBufferOverflow {
				stats["overflow"]++
			}
			for i, it := range model.items {
				note("  %s gets %v", it.name, got[it.name])
				switch {
				case !reduced:
					if !slices.EqualFunc(got[it.name], want[i], sameEntry) {
						fail("item %s: got %v, want %v", it.name, got[it.name], want[i])
					}
				default:
					// Some are left out, in order.
					k := 0
					for _, g := range got[it.name] {
						for k < len(want[i]) && !sameEntry(g, want[i][k]) {
							k++
						}
						if k == len(want[i]) {
							fail("item %s: got %v, want some of %v", it.name, got[it.name], want[i])
						}
					}
				}
				if lose {
					continue
				}
				// R10, over all replies that the client gets.
				for _, g := range got[it.name] {
					if g.ts < 0 || g.ts >= serverStart {
						continue
					}
					if g.ts < it.lastDated {
						if it.setBacks == 0 {
							fail("item %s: time goes back from %d to %d", it.name, it.lastDated, g.ts)
						}
						it.setBacks--
					}
					it.lastDated = g.ts
				}
			}
			for range rng.Intn(4) {
				stats["during a refresh"]++
				if armed() && rng.Intn(4) == 0 {
					verify()
				} else {
					event()
				}
				// R11 does not hold while entries are on their way.
				if !reduced {
					compare()
				}
			}
			if lose {
				return errLost
			}
			return nil
		})
		if err != nil {
			fail("%v", err)
		}
		switch {
		case lose:
			stats["lost"]++
		default:
			stats["delivered"]++
		}
		if all {
			stats["all items"]++
		}
		for i, it := range model.items {
			if !reduced {
				model.settle(it, !lose, sent[i])
				continue
			}
			// What Reduce leaves out or for later is for TestRefreshModel
			// to check; the model takes over what is there.
			stats["reduced"]++
			st := s.items[i]
			st.mu.Lock()
			it.pending, it.taken = nil, nil
			for _, u := range st.buffer {
				e := engineEntry(u.resultID, u.haveSample, u.sample)
				e.at = int(u.at.Sub(testEpoch) / time.Second)
				it.pending = append(it.pending, e)
			}
			it.before = engineEntry(st.base.resultID, st.base.haveSample, st.base.sample)
			it.before.at = int(st.base.at.Sub(testEpoch) / time.Second)
			if len(st.buffer) == 0 {
				it.before = engineEntry(st.lastResultID, st.haveLast && !isFailure(st.lastResultID), st.last)
			}
			it.none = it.none && len(st.buffer) > 0
			it.overflow = st.overflowed
			st.mu.Unlock()
		}
	}

	for ; step < steps; step++ {
		if goesBack && rng.Intn(100) == 0 {
			now = max(now-1000, 100)
			note("the device's clock is set back to %d", now)
		}
		switch k := rng.Intn(10); {
		case k < 2:
			refresh()
		case k < 4 && armed():
			verify()
		default:
			event()
		}
		compare()
	}
	refresh()

	shutdownManager(t, m)
	shut = true
	for _, it := range model.items {
		if log.count[it.name] != it.dropped {
			t.Errorf("seed %d: item %s: %d dropped events logged or counted, want %d", seed, it.name, log.count[it.name], it.dropped)
		}
	}
}

// engineEntry is an entry of the engine as the model writes it.
func engineEntry(resultID xmlda.ErrorCode, haveSample bool, sample backend.ItemSample) orderEntry {
	if !haveSample {
		return orderEntry{orderState: orderState{code: resultID}, ts: -1}
	}
	v, _ := sample.Value.Float64()
	e := orderEntry{orderState: orderState{val: int(v)}, ts: -1}
	if !sample.Timestamp.IsZero() {
		e.ts = int(sample.Timestamp.Sub(testEpoch) / time.Second)
	}
	return e
}

// sameEntry compares what a client sees of two entries. The mark of an
// overflow is left aside.
func sameEntry(a, b orderEntry) bool {
	if a.code == xmlda.SuccessDataQueueOverflow {
		a.code = xmlda.ErrorCode{}
	}
	if a.code.IsError() || b.code.IsError() {
		return a.code == b.code
	}
	return a.val == b.val && a.ts == b.ts
}
