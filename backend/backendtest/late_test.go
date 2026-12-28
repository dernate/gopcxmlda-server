package backendtest

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// childCase names what a test does in a process of its own, to see its log.
const childCase = "BACKENDTEST_CASE"

// output runs the test again in a process of its own, with childCase set to
// what, and returns what it logs.
func output(t *testing.T, what string) string {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v")
	cmd.Env = append(os.Environ(), childCase+"="+what)
	out, _ := cmd.CombinedOutput()
	return string(out)
}

// TestSuite_RestoresALateWrite: a device that applies writes some time after
// it accepted them still has the old value when the check ends.
func TestSuite_RestoresALateWrite(t *testing.T) {
	shortWaits(t)
	applyWait = 400 * time.Millisecond // twice what a write is late by
	d := newDev()
	d.apply = 60 * time.Millisecond
	accepts(t, "writes applied late", func() Fixture { return d.fix(xmlda.NewFloat64(2.5), false) })
	time.Sleep(4 * d.apply)
	if s, _ := d.get("w"); !s.Value.Equal(xmlda.NewFloat64(3)) {
		t.Errorf("after the suite the item is %s, it was 3", show(s.Value))
	}
}

// slowOnce is a device whose first Write takes longer than the suite waits,
// ignores its context and is then done.
type slowOnce struct {
	*dev
	writes *atomic.Int64
}

func (s slowOnce) Write(_ context.Context, items []backend.WriteRequestItem) ([]backend.Result[backend.WriteOutcome], error) {
	if s.writes.Add(1) == 1 {
		time.Sleep(3 * callWait / 2)
	}
	return s.dev.Write(context.Background(), items)
}

func TestSuite_SaysThatAnAbandonedWriteMayStillArrive(t *testing.T) {
	if _, ok := os.LookupEnv(childCase); ok {
		shortWaits(t)
		d, writes := newDev(), &atomic.Int64{}
		Run(t, func(*testing.T) Fixture {
			f := d.fix(xmlda.NewFloat64(2.5), false)
			f.Backend.Writer = slowOnce{d, writes}
			return f
		})
		return
	}
	out := output(t, "slow write")
	for _, want := range []string{
		`may still change {ItemPath: ItemName:w} to "2.5"`,
		"WARNING: a Write did not return",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the log does not say %q", want)
		}
	}
}

// count makes the writable item of d count by one every period, from whatever
// was written.
func count(t *testing.T, d *dev, period time.Duration) {
	tick := time.NewTicker(period)
	done := make(chan struct{})
	t.Cleanup(func() { tick.Stop(); close(done) })
	go func() {
		for {
			select {
			case <-done:
				return
			case <-tick.C:
				d.mu.Lock()
				x, _ := d.v.NumericAsFloat64()
				d.v = xmlda.NewFloat64(x + 1)
				d.mu.Unlock()
			}
		}
	}()
}

// TestSuite_AcceptsAnItemThatCounts: it cannot be seen whether such an item
// was restored, or left as it was.
func TestSuite_AcceptsAnItemThatCounts(t *testing.T) {
	shortWaits(t)
	applyWait = 100 * time.Millisecond // more than a few counts
	for _, push := range []bool{false, true} {
		d := newDev()
		d.call = 10 * time.Millisecond
		count(t, d, 30*time.Millisecond)
		accepts(t, "a writable item that counts", func() Fixture { return d.fix(xmlda.NewFloat64(50), push) })
	}
}

// TestSuite_AcceptsACommandThatResetsItself: between two scans of a push it may
// be written and back again, and there is nothing to send.
func TestSuite_AcceptsACommandThatResetsItself(t *testing.T) {
	shortWaits(t)
	d := newDev()
	d.v, d.reset, d.scan = xmlda.NewBool(false), 30*time.Millisecond, 200*time.Millisecond
	accepts(t, "a command that resets itself", func() Fixture { return d.fix(xmlda.NewBool(true), true) })
}

// TestSuite_AcceptsAnElementWithoutAName: the schema has Name as optional.
func TestSuite_AcceptsAnElementWithoutAName(t *testing.T) {
	shortWaits(t)
	d := newDev()
	nameless := devElement("w")
	nameless.Name = ""
	d.els = []backend.BrowseElement{devElement("r"), nameless}
	accepts(t, "an element without a Name", func() Fixture { return d.fix(xmlda.NewFloat64(2.5), false) })
}

// TestSuite_AcceptsAnItemThatCannotBeGivenItsFirstValue, such as -1 for "not
// set yet" of an item that takes no negative numbers. The log says so.
func TestSuite_AcceptsAnItemThatCannotBeGivenItsFirstValue(t *testing.T) {
	fixture := func() func() Fixture {
		d := newDev()
		d.v = xmlda.NewFloat64(-1)
		d.write = func(old, v xmlda.Value) (xmlda.Value, xmlda.ErrorCode, bool) {
			if x, _ := v.NumericAsFloat64(); x < 0 {
				return old, xmlda.ErrRange, false
			}
			return v, xmlda.ErrorCode{}, false
		}
		return func() Fixture { return d.fix(xmlda.NewFloat64(2.5), false) }
	}
	shortWaits(t)
	if _, ok := os.LookupEnv(childCase); ok {
		f := fixture()
		Run(t, func(*testing.T) Fixture { return f() })
		return
	}
	accepts(t, "a first value that cannot be written", fixture())
	if out := output(t, "first value"); !strings.Contains(out, "could not be restored") {
		t.Error("the log does not say that the item could not be restored")
	}
}

// TestSuite_WaitsForASlowScan of a backend that has no SamplingRateReviser to
// say how slow it is.
func TestSuite_WaitsForASlowScan(t *testing.T) {
	shortWaits(t)
	d := newDev()
	d.scan = 700 * time.Millisecond
	accepts(t, "a push that scans slowly", func() Fixture { return d.fix(xmlda.NewFloat64(2.5), true) })
}

// TestSuite_CatchesAnItemWhoseTypeFollowsWhatIsWritten: a backend that stores
// what comes, and takes dataType from what it stored. An item that rightly takes
// any type has the dataType xsd:anyType.
func TestSuite_CatchesAnItemWhoseTypeFollowsWhatIsWritten(t *testing.T) {
	shortWaits(t)
	if !runSuite(t, func() Fixture {
		d := newDev()
		d.anyTyp = true
		return d.fix(xmlda.NewFloat64(2.5), true)
	}) {
		t.Error("the suite accepted a backend whose item changes its type with what is written")
	}
}

// slowFirst is a backend whose first Read takes longer than the suite waits.
type slowFirst struct {
	*dev
	reads *atomic.Int64
}

func (s slowFirst) Read(ctx context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	if s.reads.Add(1) == 1 {
		time.Sleep(3 * callWait / 2)
	}
	return s.dev.Read(ctx, items)
}

// TestSuite_NamesTheOneCallThatDidNotReturn: what follows from it has one
// cause, and says so.
func TestSuite_NamesTheOneCallThatDidNotReturn(t *testing.T) {
	if _, ok := os.LookupEnv(childCase); ok {
		shortWaits(t)
		d, reads := newDev(), &atomic.Int64{}
		Run(t, func(*testing.T) Fixture {
			f := d.fix(xmlda.NewFloat64(2.5), false)
			f.Backend.Reader = slowFirst{d, reads}
			return f
		})
		return
	}
	out := output(t, "slow read")
	if n := strings.Count(out, "Read did not return within 1s. The check ends here"); n != 1 {
		t.Errorf("%d calls of Read are said not to have returned, want one", n)
	}
	// The log of one check that needs Read: it has to fail, and say why.
	_, check, _ := strings.Cut(out, "=== RUN   TestSuite_NamesTheOneCallThatDidNotReturn/ReadResultShape\n")
	check, _, _ = strings.Cut(check, "=== RUN")
	if !strings.Contains(check, "not checked: Read did not return within 1s in LocalesAreAccepted") {
		t.Errorf("ReadResultShape does not say why it checks nothing: %q", check)
	}
	for _, want := range []string{
		"--- FAIL: TestSuite_NamesTheOneCallThatDidNotReturn/ReadResultShape",
		"--- PASS: TestSuite_NamesTheOneCallThatDidNotReturn/GetPropertiesResultShape",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the log does not say %q", want)
		}
	}
}

// TestSuite_RestoresTheQuality of a backend that keeps it when a value alone
// is written.
func TestSuite_RestoresTheQuality(t *testing.T) {
	shortWaits(t)
	b := newLab("a Write of a value alone keeps the quality")
	accepts(t, "a quality that is kept", b.fixture)
	got, err := b.Read(context.Background(), []backend.ReadRequestItem{{Ref: backend.ItemRef{ItemName: "w"}}})
	if err != nil || !got[0].Value.Quality.IsGood() {
		t.Errorf("after the suite the quality is %q, it was good (%v)", got[0].Value.Quality.QualityField(), err)
	}
}

// placeKeeper pages with one continuation point and keeps its place itself.
type placeKeeper struct {
	*dev
	next *int
}

func (p placeKeeper) Browse(ctx context.Context, req backend.BrowseRequest) (backend.BrowseResult, error) {
	start := 0
	switch req.ContinuationPoint {
	case "":
	case "more":
		start = *p.next
	default:
		return backend.BrowseResult{}, &backend.Error{Code: xmlda.ErrInvalidContinuationPoint}
	}
	limit := req.MaxElementsReturned
	req.ContinuationPoint, req.MaxElementsReturned = "", 0
	res, err := p.dev.Browse(ctx, req)
	if err != nil {
		return res, err
	}
	res.Elements = res.Elements[min(start, len(res.Elements)):]
	if limit > 0 && limit < len(res.Elements) {
		res.Elements, res.MoreElements, res.ContinuationPoint = res.Elements[:limit], true, "more"
		*p.next = start + limit
	}
	return res, nil
}

// TestSuite_AcceptsOneContinuationPointForAllPages: it is the page that must
// not come again.
func TestSuite_AcceptsOneContinuationPointForAllPages(t *testing.T) {
	shortWaits(t)
	d := newDev()
	for _, n := range []string{"r", "w", "a", "b", "c"} {
		d.els = append(d.els, devElement(n))
	}
	next := 0
	accepts(t, "one continuation point for all pages", func() Fixture {
		f := d.fix(xmlda.NewFloat64(2.5), false)
		f.Backend.Properties, f.Backend.Browser = nil, placeKeeper{d, &next}
		return f
	})
}

// TestSuite_WaitsForALateWriteBeforeRestoring of a backend that sends a value
// to its device only if it is not there yet, and the device takes it late:
// written back at once, the old value would be swallowed.
func TestSuite_WaitsForALateWriteBeforeRestoring(t *testing.T) {
	shortWaits(t)
	applyWait = 400 * time.Millisecond
	d := newDev()
	d.apply, d.onChange = 300*time.Millisecond, true
	accepts(t, "writes on change, applied late", func() Fixture { return d.fix(xmlda.NewFloat64(2.5), false) })
	time.Sleep(3 * d.apply)
	if s, _ := d.get("w"); !s.Value.Equal(xmlda.NewFloat64(3)) {
		t.Errorf("after the suite the item is %s, it was 3", show(s.Value))
	}
}

// slowPerItem is a backend whose Read takes time for every item. With hang,
// one of many items does not return in its time either.
type slowPerItem struct {
	*dev
	hang bool
}

func (s slowPerItem) Read(ctx context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	each := callWait / 40
	if s.hang && len(items) > 10 {
		each = callWait / 10
	}
	time.Sleep(time.Duration(len(items)) * each)
	return s.dev.Read(ctx, items)
}

// TestSuite_GivesAReadOfManyItemsMoreTime: fifty items may take longer than one
// call is given, and if it is too long, the number is said.
func TestSuite_GivesAReadOfManyItemsMoreTime(t *testing.T) {
	shortWaits(t)
	d := newDev()
	fixture := func(hang bool) Fixture {
		f := d.fix(xmlda.NewFloat64(2.5), false)
		f.Backend.Reader = slowPerItem{d, hang}
		return f
	}
	if _, ok := os.LookupEnv(childCase); ok {
		Run(t, func(*testing.T) Fixture { return fixture(true) })
		return
	}
	if runCapturing(t, "shape", func(t *testing.T, f Fixture) {
		g := &guard{t: t, state: &runState{hung: map[string]string{}}}
		f.Backend = g.backend(f.Backend)
		testReadResultShape(t, f)
	}, fixture(false)) {
		t.Error("a Read of fifty items was not given more time than one call")
	}
	out := output(t, "too slow")
	for _, want := range []string{
		"Read of 50 items did not return within 2.633",
		"not checked: Read of 50 items did not return within 2.633",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the log does not say %q", want)
		}
	}
}

// TestSuite_NotesAboutAnArray: the value that was written is there.
func TestSuite_NotesAboutAnArray(t *testing.T) {
	d := newDev()
	d.v, d.anyTyp = xmlda.NewArrayValue(xmlda.NewFloat64Array([]float64{1, 2})), true
	f := d.fix(xmlda.NewArrayValue(xmlda.NewFloat64Array([]float64{3})), false)
	if _, ok := os.LookupEnv(childCase); ok {
		shortWaits(t)
		testWriteResultShape(t, f)
		return
	}
	if out := output(t, "array"); strings.Contains(out, "does not have the value written") {
		t.Errorf("the log says of an array that was written that it was not:\n%s", out)
	}
}

// TestSuite_NotesALateWrite: that it has not arrived is no matter of which
// value was chosen.
func TestSuite_NotesALateWrite(t *testing.T) {
	d := newDev()
	d.apply = 300 * time.Millisecond
	f := d.fix(xmlda.NewFloat64(2.5), true)
	if _, ok := os.LookupEnv(childCase); ok {
		shortWaits(t)
		testWatchEvents(t, f)
		return
	}
	out := output(t, "late")
	if strings.Contains(out, "choose another") || !strings.Contains(out, "applies a write late") {
		t.Errorf("the NOTE about a write that has not arrived:\n%s", out)
	}
}

// stuckRestoring is a device whose Write of the value it had does not return.
type stuckRestoring struct {
	*dev
	block chan struct{}
}

func (s stuckRestoring) Write(ctx context.Context, items []backend.WriteRequestItem) ([]backend.Result[backend.WriteOutcome], error) {
	if items[0].Value.Equal(xmlda.NewFloat64(3)) {
		<-s.block
	}
	return s.dev.Write(ctx, items)
}

func TestSuite_SaysThatItCouldNotRestore(t *testing.T) {
	if _, ok := os.LookupEnv(childCase); ok {
		shortWaits(t)
		d, block := newDev(), make(chan struct{})
		Run(t, func(*testing.T) Fixture {
			f := d.fix(xmlda.NewFloat64(2.5), false)
			f.Backend.Writer = stuckRestoring{d, block}
			return f
		})
		return
	}
	if out := output(t, "stuck restoring"); !strings.Contains(out, "was NOT restored") {
		t.Error("the log does not say that the item was not restored")
	}
}

// TestSuite_KnowsOfAWriteWithADoneContext: a backend may do it all the same,
// and late, which the restoring has to know.
func TestSuite_KnowsOfAWriteWithADoneContext(t *testing.T) {
	state := &runState{hung: map[string]string{}}
	f := newLab("").fixture()
	if runCapturing(t, "done", testCallsReturnWhenContextIsDone(state), f) {
		t.Fatal("the check failed for a correct backend")
	}
	if len(state.acceptedRaw) != 1 || state.acceptedRaw[0].Ref != f.WritableItem {
		t.Errorf("the accepted Writes are %+v, want the one of %+v", state.acceptedRaw, f.WritableItem)
	}
}

// TestSuite_CatchesAnItemThatOnlyBrieflyHasItsValueAgain: restored is what
// stays.
func TestSuite_CatchesAnItemThatOnlyBrieflyHasItsValueAgain(t *testing.T) {
	shortWaits(t)
	applyWait = 400 * time.Millisecond
	d := newDev()
	d.write = func(_, v xmlda.Value) (xmlda.Value, xmlda.ErrorCode, bool) {
		if v.Equal(xmlda.NewFloat64(3)) {
			time.AfterFunc(applyWait/10, func() { d.set(xmlda.NewFloat64(99)) })
		}
		return v, xmlda.ErrorCode{}, false
	}
	// The restoring alone, so that no later check can be the one that notices.
	if !runCapturing(t, "restore", func(t *testing.T, f Fixture) { restoreAfter(t, f)(nil) },
		d.fix(xmlda.NewFloat64(2.5), false)) {
		t.Error("the suite passed a backend that does not keep the value it is given back")
	}
}
