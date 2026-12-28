package backendtest

import (
	"context"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

type cell struct {
	v  xmlda.Value
	q  xmlda.OPCQuality
	ts time.Time
}

// lab is a conforming backend with four items, but for what flaw names.
// The flaws are backends that an earlier version of the suite accepted.
type lab struct {
	flaw  string
	mu    sync.Mutex
	items map[string]*cell
	w     map[chan backend.ChangeEvent]map[string]bool
	block chan struct{}
	n     int
}

var labNames = []string{"r", "s", "w", "x"}

func newLab(flaw string) *lab {
	b := &lab{flaw: flaw, items: map[string]*cell{}, w: map[chan backend.ChangeEvent]map[string]bool{}, block: make(chan struct{})}
	b.items["r"] = &cell{xmlda.NewFloat64(1.5), xmlda.NewGoodQuality(), time.Now()}
	b.items["s"] = &cell{xmlda.NewString("text"), xmlda.NewGoodQuality(), time.Now()}
	b.items["w"] = &cell{xmlda.NewFloat64(3), xmlda.NewGoodQuality(), time.Now()}
	b.items["x"] = &cell{xmlda.NewInt32(3), xmlda.NewGoodQuality(), time.Now()}
	return b
}

func (b *lab) is(f string) bool { return b.flaw == f }

func (b *lab) GetStatus(ctx context.Context) (backend.ServerStatus, error) {
	st := backend.ServerStatus{State: xmlda.ServerStateRunning, StartTime: time.Unix(1000, 0), SupportedLocaleIDs: []string{"en"}}
	switch b.flaw {
	case "status without StartTime":
		st.StartTime = time.Time{}
	case "StartTime moves":
		b.mu.Lock()
		b.n++
		st.StartTime = time.Unix(int64(1000+b.n), 0)
		b.mu.Unlock()
	case "status with an invalid State":
		st.State = "fine"
	}
	return st, nil
}

func (b *lab) sample(name string) backend.ItemSample {
	c := b.items[name]
	s := backend.ItemSample{Value: c.v, Quality: c.q, Timestamp: c.ts}
	switch b.flaw {
	case "timestamp zero with good quality":
		s.Timestamp = time.Time{}
	case "timestamp a year ahead":
		s.Timestamp = time.Now().AddDate(1, 0, 0)
	case "value of another type than dataType says":
		if name == "r" {
			s.Value = xmlda.NewString("1.5")
		}
	}
	return s
}

func (b *lab) Read(ctx context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	if b.is("Read never returns, live context") {
		<-b.block
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]backend.Result[backend.ItemSample], 0, len(items))
	for _, it := range items {
		if _, ok := b.items[it.Ref.ItemName]; !ok || it.Ref.ItemPath != "" {
			code := xmlda.ErrUnknownItemName
			if b.is("unknown item is E_BADTYPE") {
				code = xmlda.ErrBadType
			}
			out = append(out, backend.Result[backend.ItemSample]{ResultID: code})
			continue
		}
		out = append(out, backend.Result[backend.ItemSample]{Value: b.sample(it.Ref.ItemName)})
	}
	if b.is("results of two different known items swapped") && len(items) >= 2 && items[0].Ref != items[1].Ref &&
		!out[0].ResultID.IsError() && !out[1].ResultID.IsError() {
		out[0], out[1] = out[1], out[0]
	}
	if b.is("Read of more than 3 items returns only 3") && len(out) > 3 {
		out = out[:3]
	}
	return out, nil
}

func (b *lab) Write(ctx context.Context, items []backend.WriteRequestItem) ([]backend.Result[backend.WriteOutcome], error) {
	if b.is("Write never returns, live context") {
		<-b.block
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]backend.Result[backend.WriteOutcome], len(items))
	for i, it := range items {
		c, ok := b.items[it.Ref.ItemName]
		if !ok {
			out[i].ResultID = xmlda.ErrUnknownItemName
			continue
		}
		if b.is("Write reports success and writes nothing") {
			if _, err := it.Value.ConvertTo(c.v.Type()); err != nil {
				out[i].ResultID = xmlda.ErrBadType
			}
			continue
		}
		if b.is("a wrong-typed write resets the item to 0 and reports E_BADTYPE") {
			if _, err := it.Value.ConvertTo(c.v.Type()); err != nil {
				c.v = xmlda.NewFloat64(0)
			}
		}
		if b.is("a wrong-typed write is reported as success and ignored") {
			if _, err := it.Value.ConvertTo(c.v.Type()); err != nil {
				continue
			}
		}
		v, err := it.Value.ConvertTo(c.v.Type())
		if err != nil {
			out[i].ResultID = xmlda.ErrBadType
			continue
		}
		if b.is("refuses the value the item had") && v.Equal(xmlda.NewFloat64(3)) {
			out[i].ResultID = xmlda.ErrRange
			continue
		}
		if b.is("keeps another value when the item gets back what it had") && v.Equal(xmlda.NewFloat64(3)) {
			v = xmlda.NewFloat64(99)
		}
		if b.is("stores something else than was written") {
			v = xmlda.NewFloat64(99)
		}
		// The value of a write whose quality is not good is ignored.
		if it.Quality != nil && !it.Quality.IsGood() {
			v = c.v
		}
		c.v, c.q, c.ts = v, xmlda.NewGoodQuality(), time.Now()
		if it.Quality != nil {
			c.q = *it.Quality
		}
		if it.Timestamp != nil {
			c.ts = *it.Timestamp
		}
		if b.is("write outcome carries an unencodable value") {
			x := xmlda.NewString("\x01")
			out[i].Value.Value = &x
		}
		if b.is("write outcome with a value of nothing") {
			out[i].Value.Value = new(xmlda.Value)
		}
		if b.is("pushes only the current value at the start, never a change") {
			continue
		}
		s := b.sample(it.Ref.ItemName)
		if b.is("pushes the old value after a write") {
			s.Value = xmlda.NewFloat64(-1)
		}
		for ch, refs := range b.w {
			if refs[it.Ref.ItemName] || b.is("sends for items not asked") {
				ref := it.Ref
				select {
				case ch <- backend.ChangeEvent{Ref: ref, Sample: s}:
				default:
				}
			}
		}
	}
	if b.is("results of writes to known items reversed") &&
		!slices.ContainsFunc(out, func(r backend.Result[backend.WriteOutcome]) bool { return r.ResultID == xmlda.ErrUnknownItemName }) {
		slices.Reverse(out)
	}
	return out, nil
}

func (b *lab) WatchItems(ctx context.Context, items []backend.WatchRequest) (<-chan backend.ChangeEvent, error) {
	if b.is("WatchItems never returns, live context") {
		<-b.block
	}
	ch := make(chan backend.ChangeEvent, 64)
	refs := map[string]bool{}
	for _, it := range items {
		if b.is("watches only the first item") && len(refs) > 0 {
			break
		}
		refs[it.Ref.ItemName] = true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.is("pushes only the current value at the start, never a change") {
		for _, it := range items {
			ch <- backend.ChangeEvent{Ref: it.Ref, Sample: b.sample(it.Ref.ItemName)}
		}
	}
	if b.is("sends for items not asked") {
		ch <- backend.ChangeEvent{Ref: backend.ItemRef{ItemName: "x"}, Sample: b.sample("x")}
	}
	if b.is("only the first watch gets events") && b.n > 0 {
		refs = nil
	}
	b.n++
	b.w[ch] = refs
	go func() {
		<-ctx.Done()
		b.mu.Lock()
		delete(b.w, ch)
		b.mu.Unlock()
		switch b.flaw {
		case "never closes the watch":
		default:
			close(ch)
		}
	}()
	return ch, nil
}

func (b *lab) props(name string, all bool, ask []xmlda.QName, values bool) []backend.Property {
	c := b.items[name]
	ps := []backend.Property{
		{ID: xmlda.PropDataType, Value: xmlda.NewQNameValue(c.v.TypeName())},
		{ID: xmlda.PropValue, Value: c.v},
		{ID: xmlda.PropDescription, Value: xmlda.NewString(name)},
	}
	switch b.flaw {
	case "property value of an impossible type":
		ps[0].Value = xmlda.NewFloat64(7)
	case "the same property twice":
		ps = append(ps, ps[2])
	case "property with S_ code and no value":
		ps[1].ResultID, ps[1].Value = xmlda.SuccessClamp, xmlda.Value{}
	}
	var out []backend.Property
	for _, p := range ps {
		if !all && !slices.Contains(ask, p.QName()) {
			continue
		}
		if !values {
			p.Value = xmlda.Value{}
		}
		out = append(out, p)
	}
	return out
}

func (b *lab) GetProperties(ctx context.Context, reqs []backend.PropertyRequest) ([]backend.Result[[]backend.Property], error) {
	if b.is("GetProperties never returns, live context") {
		<-b.block
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]backend.Result[[]backend.Property], len(reqs))
	for i, r := range reqs {
		if b.items[r.Ref.ItemName] == nil {
			out[i].ResultID = xmlda.ErrUnknownItemName
			continue
		}
		name := r.Ref.ItemName
		if b.is("properties of every request are those of the first") && b.items[reqs[0].Ref.ItemName] != nil {
			name = reqs[0].Ref.ItemName
		}
		out[i].Value = b.props(name, r.All, r.Names, r.IncludeValues)
	}
	return out, nil
}

func (b *lab) Browse(ctx context.Context, req backend.BrowseRequest) (backend.BrowseResult, error) {
	if b.is("Browse never returns, live context") {
		<-b.block
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if n := req.Ref.ItemName; n != "" {
		if b.items[n] == nil {
			return backend.BrowseResult{}, &backend.Error{Code: xmlda.ErrUnknownItemName}
		}
		return backend.BrowseResult{}, nil
	}
	var els []backend.BrowseElement
	if !(req.Filter == xmlda.BrowseFilterBranch && !b.is("ignores the browse filter")) {
		for _, n := range labNames {
			ref := backend.ItemRef{ItemName: n}
			if b.is("browse gives refs that cannot be read") && n == "x" {
				ref.ItemName = "nowhere"
			}
			el := backend.BrowseElement{Name: n, Ref: &ref, IsItem: true}
			if b.is("element without a name") && n == "x" {
				el.Name = ""
			}
			if req.ReturnAllProperties || len(req.PropertyNames) > 0 {
				el.Properties = b.props(n, req.ReturnAllProperties, req.PropertyNames, req.ReturnPropertyValues)
			}
			els = append(els, el)
		}
	}
	start := 0
	if req.ContinuationPoint != "" {
		n, err := strconv.Atoi(req.ContinuationPoint)
		if err != nil || n < 0 || n > len(els) {
			return backend.BrowseResult{}, &backend.Error{Code: xmlda.ErrInvalidContinuationPoint}
		}
		start = n
	}
	res := backend.BrowseResult{Elements: els[start:]}
	if n := req.MaxElementsReturned; n > 0 && n < len(res.Elements) {
		res.Elements, res.MoreElements = res.Elements[:n], true
		res.ContinuationPoint = strconv.Itoa(start + n)
		if b.is("paging repeats an element") && start == 0 && n > 0 {
			res.ContinuationPoint = "0"
			if b.n++; b.n%2 == 0 {
				res.ContinuationPoint = strconv.Itoa(n)
			}
		}
		if b.is("the same page for ever") {
			res.ContinuationPoint = "0"
		}
		if b.is("cuts the page and says nothing") {
			res.MoreElements, res.ContinuationPoint = false, ""
		}
		if b.is("loses an element in pages of two") && n == 2 {
			res.ContinuationPoint = strconv.Itoa(start + n + 1)
		}
		if b.is("MoreElements without a continuation point") {
			res.ContinuationPoint = ""
		}
	}
	return res, nil
}

func ref(n string) backend.ItemRef { return backend.ItemRef{ItemName: n} }

func (b *lab) fixture() Fixture {
	return Fixture{Backend: backend.Backend{Status: b, Reader: b, Writer: b, Browser: b, Properties: b},
		ReadableItem: ref("r"), UnknownItem: ref("no"), WritableItem: ref("w"), WriteValue: xmlda.NewFloat64(2.5)}
}

// catches runs the whole suite over a lab for each flaw, which it has to
// fail. TestSuite_AcceptsTheLab runs it over one without a flaw.
func catches(t *testing.T, flaws ...string) {
	shortWaits(t)
	for _, flaw := range flaws {
		var all []*lab
		failed := runSuite(t, func() Fixture {
			all = append(all, newLab(flaw))
			return all[len(all)-1].fixture()
		})
		if failed != (flaw != "") {
			t.Errorf("%q: the suite failed: %v", flaw, failed)
		}
		for _, b := range all {
			close(b.block)
		}
	}
}

func TestSuite_AcceptsTheLab(t *testing.T) {
	catches(t, "")
}

// TestSuite_EndsWhenACallDoesNotReturn: no call into the backend is waited
// for without end.
func TestSuite_EndsWhenACallDoesNotReturn(t *testing.T) {
	catches(t,
		"Read never returns, live context",
		"Write never returns, live context",
		"Browse never returns, live context",
		"GetProperties never returns, live context",
		"WatchItems never returns, live context",
	)
}

// TestSuite_CatchesResultsInTheWrongOrder: of known items, too.
func TestSuite_CatchesResultsInTheWrongOrder(t *testing.T) {
	catches(t,
		"results of two different known items swapped",
		"properties of every request are those of the first",
		"results of writes to known items reversed",
	)
}

// TestSuite_CatchesAPushWithoutTheChange: an event for the item is not enough,
// it has to carry what was written.
func TestSuite_CatchesAPushWithoutTheChange(t *testing.T) {
	catches(t,
		"pushes only the current value at the start, never a change",
		"pushes the old value after a write",
	)
}

// TestSuite_CatchesARefusedWriteThatChanges - not only the type has to stay.
func TestSuite_CatchesARefusedWriteThatChanges(t *testing.T) {
	catches(t,
		"a wrong-typed write resets the item to 0 and reports E_BADTYPE",
	)
}

// TestSuite_CatchesAnIncompleteStatus - the server has to make these up.
func TestSuite_CatchesAnIncompleteStatus(t *testing.T) {
	catches(t,
		"status without StartTime",
		"status with an invalid State",
	)
}

// TestSuite_CatchesAnOutcomeThatCannotBeSent - the value of a Write is part of the reply.
func TestSuite_CatchesAnOutcomeThatCannotBeSent(t *testing.T) {
	catches(t,
		"write outcome carries an unencodable value",
		"write outcome with a value of nothing",
	)
}

// TestSuite_CatchesWrongBrowseElements - the server passes them on as they are.
func TestSuite_CatchesWrongBrowseElements(t *testing.T) {
	catches(t,
		"ignores the browse filter",
	)
}

// TestSuite_CatchesAWrongDataType - clients convert by what dataType says.
func TestSuite_CatchesAWrongDataType(t *testing.T) {
	catches(t,
		"value of another type than dataType says",
		"property value of an impossible type",
	)
}

// TestSuite_CatchesASuccessWithoutAValue - an S_ code comes with the value.
func TestSuite_CatchesASuccessWithoutAValue(t *testing.T) {
	catches(t,
		"property with S_ code and no value",
	)
}

// TestSuite_CatchesAPageWithoutEnd - a client would ask for ever.
func TestSuite_CatchesAPageWithoutEnd(t *testing.T) {
	catches(t,
		"the same page for ever",
	)
}

// TestSuite_Notes: what cannot be a failure, because a correct backend may do
// it, is said in the log.
func TestSuite_Notes(t *testing.T) {
	if flaw, ok := os.LookupEnv(noteFlaw); ok {
		shortWaits(t)
		Run(t, func(*testing.T) Fixture {
			f := newLab(flaw).fixture()
			if flaw == "timestamp zero with good quality" {
				f.Backend.Writer = nil
			}
			return f
		})
		return
	}
	for flaw, note := range map[string]string{
		"Write reports success and writes nothing":               "does not have the value written",
		"stores something else than was written":                 "does not have the value written",
		"a wrong-typed write is reported as success and ignored": "reports success and changes nothing",
		"timestamp zero with good quality":                       "has no Timestamp",
		"refuses the value the item had":                         "could not be restored",
		"element without a name":                                 "nothing to show for",
	} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestSuite_Notes$", "-test.v")
		cmd.Env = append(os.Environ(), noteFlaw+"="+flaw)
		out, _ := cmd.CombinedOutput()
		if !strings.Contains(string(out), note) {
			t.Errorf("%q: no NOTE that says %q", flaw, note)
		}
	}
}

// noteFlaw names the flaw for the process that TestSuite_Notes starts.
const noteFlaw = "BACKENDTEST_NOTE_FLAW"

// TestSuite_CatchesAReadOfFewerThanAsked when there are many: the server pairs by position.
func TestSuite_CatchesAReadOfFewerThanAsked(t *testing.T) {
	catches(t,
		"Read of more than 3 items returns only 3",
	)
}

// TestSuite_CatchesAnElementLostBetweenLargerPages than of one element.
func TestSuite_CatchesAnElementLostBetweenLargerPages(t *testing.T) {
	catches(t,
		"loses an element in pages of two",
	)
}
