package backendtest

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// dev is a correct device backend, taken from a review of the suite:: "r" is a constant, "w" is what a case is about.
type dev struct {
	mu   sync.Mutex
	v    xmlda.Value // of w
	q    xmlda.OPCQuality
	ts   time.Time
	r    func() xmlda.Value // of r, nil: constant
	st   xmlda.ServerState
	dtW  xmlda.QName // property dataType of w, zero: that of the value
	call time.Duration
	// write returns the new value and the code
	write  func(old, new xmlda.Value) (xmlda.Value, xmlda.ErrorCode, bool)
	apply  time.Duration // what is written is in the device after this time
	reset  time.Duration // a command: back to false after this time
	scan   time.Duration // push: compares the values this often
	els    []backend.BrowseElement
	anyTyp bool
	// onChange: a value that the device shows already is not sent to it.
	onChange bool
	queued   chan struct{} // closed once the last write that is on its way is in
}

func newDev() *dev {
	return &dev{v: xmlda.NewFloat64(3), q: xmlda.NewGoodQuality(), ts: time.Now(), st: xmlda.ServerStateRunning, scan: 20 * time.Millisecond}
}
func (d *dev) wait(ctx context.Context) error {
	select {
	case <-time.After(d.call):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (d *dev) GetStatus(context.Context) (backend.ServerStatus, error) {
	return backend.ServerStatus{State: d.st, StartTime: time.Unix(1000, 0), SupportedLocaleIDs: []string{"en"}}, nil
}
func (d *dev) get(n string) (backend.ItemSample, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	switch n {
	case "r":
		if d.r != nil {
			return backend.ItemSample{Value: d.r(), Quality: xmlda.NewGoodQuality(), Timestamp: time.Now()}, true
		}
		return backend.ItemSample{Value: xmlda.NewFloat64(1.5), Quality: xmlda.NewGoodQuality(), Timestamp: time.Unix(2000, 0)}, true
	case "w":
		return backend.ItemSample{Value: d.v, Quality: d.q, Timestamp: d.ts}, true
	}
	return backend.ItemSample{}, false
}
func (d *dev) Read(ctx context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	if err := d.wait(ctx); err != nil {
		return nil, err
	}
	out := make([]backend.Result[backend.ItemSample], len(items))
	for i, it := range items {
		s, ok := d.get(it.Ref.ItemName)
		if !ok {
			out[i].ResultID = xmlda.ErrUnknownItemName
		}
		out[i].Value = s
	}
	return out, nil
}
func (d *dev) set(v xmlda.Value) {
	d.mu.Lock()
	d.v, d.q, d.ts = v, xmlda.NewGoodQuality(), time.Now()
	d.mu.Unlock()
}

// later puts v into the device after apply, after the writes before it.
func (d *dev) later(v xmlda.Value) {
	d.mu.Lock()
	before, done := d.queued, make(chan struct{})
	d.queued = done
	d.mu.Unlock()
	go func() {
		defer close(done)
		time.Sleep(d.apply)
		if before != nil {
			<-before
		}
		d.set(v)
	}()
}

func (d *dev) Write(ctx context.Context, items []backend.WriteRequestItem) ([]backend.Result[backend.WriteOutcome], error) {
	if err := d.wait(ctx); err != nil {
		return nil, err
	}
	out := make([]backend.Result[backend.WriteOutcome], len(items))
	for i, it := range items {
		if it.Ref.ItemName != "w" {
			out[i].ResultID = xmlda.ErrUnknownItemName
			if it.Ref.ItemName == "r" {
				out[i].ResultID = xmlda.ErrReadOnly
			}
			continue
		}
		if it.Quality != nil || it.Timestamp != nil {
			out[i].ResultID = xmlda.ErrNotSupported
			continue
		}
		d.mu.Lock()
		old := d.v
		d.mu.Unlock()
		v := it.Value
		if !d.anyTyp {
			var err error
			if v, err = it.Value.ConvertTo(old.Type()); err != nil {
				out[i].ResultID = xmlda.ErrBadType
				continue
			}
		}
		if d.write != nil {
			var code xmlda.ErrorCode
			v, code, out[i].Value.Clamped = d.write(old, v)
			if out[i].ResultID = code; code.IsError() {
				continue
			}
		}
		if d.apply > 0 && !(d.onChange && v.Equal(old)) {
			d.later(v)
		} else {
			d.set(v)
		}
		if d.reset > 0 {
			time.AfterFunc(d.reset, func() { d.set(xmlda.NewBool(false)) })
		}
	}
	return out, nil
}
func (d *dev) GetProperties(ctx context.Context, reqs []backend.PropertyRequest) ([]backend.Result[[]backend.Property], error) {
	if err := d.wait(ctx); err != nil {
		return nil, err
	}
	out := make([]backend.Result[[]backend.Property], len(reqs))
	for i, q := range reqs {
		s, ok := d.get(q.Ref.ItemName)
		if !ok {
			out[i].ResultID = xmlda.ErrUnknownItemName
			continue
		}
		t := s.Value.TypeName()
		if q.Ref.ItemName == "w" && !d.dtW.IsZero() {
			t = d.dtW
		}
		for _, p := range []backend.Property{{ID: xmlda.PropDataType, Value: xmlda.NewQNameValue(t)}, {ID: xmlda.PropDescription, Value: xmlda.NewString(q.Ref.ItemName)}} {
			if !q.All {
				found := false
				for _, n := range q.Names {
					found = found || n == p.QName()
				}
				if !found {
					continue
				}
			}
			if !q.IncludeValues {
				p.Value = xmlda.Value{}
			}
			out[i].Value = append(out[i].Value, p)
		}
	}
	return out, nil
}

// Browse follows the table of 3.8.1, p.71.
func (d *dev) Browse(_ context.Context, q backend.BrowseRequest) (backend.BrowseResult, error) {
	if q.Ref.ItemName == "empty" {
		return backend.BrowseResult{}, nil
	}
	if q.Ref.ItemName != "" {
		return backend.BrowseResult{}, &backend.Error{Code: xmlda.ErrUnknownItemName}
	}
	if q.ContinuationPoint != "" {
		return backend.BrowseResult{}, &backend.Error{Code: xmlda.ErrInvalidContinuationPoint}
	}
	var res backend.BrowseResult
	for _, e := range d.els {
		if q.Filter == xmlda.BrowseFilterItem && !e.IsItem || q.Filter == xmlda.BrowseFilterBranch && e.IsItem && !e.HasChildren {
			continue
		}
		if e.IsItem && e.Ref != nil && (q.ReturnAllProperties || len(q.PropertyNames) > 0) {
			ps, _ := d.GetProperties(context.Background(), []backend.PropertyRequest{{Ref: *e.Ref, All: q.ReturnAllProperties, Names: q.PropertyNames, IncludeValues: q.ReturnPropertyValues}})
			e.Properties = ps[0].Value
		}
		res.Elements = append(res.Elements, e)
	}
	if n := q.MaxElementsReturned; n > 0 && n < len(res.Elements) {
		res.Elements, res.MoreElements = res.Elements[:n], true
	}
	return res, nil
}

// pushing adds WatchItems: a scan that sends a value that differs from the last one sent.
type pushing struct{ *dev }

func (p pushing) WatchItems(ctx context.Context, items []backend.WatchRequest) (<-chan backend.ChangeEvent, error) {
	ch := make(chan backend.ChangeEvent, 16)
	last := make([]xmlda.Value, len(items))
	for i, it := range items {
		s, _ := p.get(it.Ref.ItemName)
		last[i] = s.Value
	}
	go func() {
		defer close(ch)
		tk := time.NewTicker(p.scan)
		defer tk.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tk.C:
				for i, it := range items {
					if s, _ := p.get(it.Ref.ItemName); !s.Value.Equal(last[i]) {
						last[i] = s.Value
						select {
						case ch <- backend.ChangeEvent{Ref: it.Ref, Sample: s}:
						case <-ctx.Done():
							return
						}
					}
				}
			}
		}
	}()
	return ch, nil
}

func devElement(n string) backend.BrowseElement {
	r := backend.ItemRef{ItemName: n}
	return backend.BrowseElement{Name: n, Ref: &r, IsItem: true}
}
func (d *dev) fix(write xmlda.Value, push bool) Fixture {
	b := backend.Backend{Status: d, Reader: struct{ backend.Reader }{d}, Writer: d, Properties: d}
	if push {
		b.Reader = pushing{d}
	}
	if d.els != nil {
		b.Browser = d
	}
	return Fixture{Backend: b, ReadableItem: backend.ItemRef{ItemName: "r"}, UnknownItem: backend.ItemRef{ItemName: "no"},
		WritableItem: backend.ItemRef{ItemName: "w"}, WriteValue: write}
}

// accepts runs the whole suite over a correct backend, which it has to pass.
// make is called for every check.
func accepts(t *testing.T, name string, make func() Fixture) {
	t.Helper()
	if runSuite(t, make) {
		t.Errorf("%s: the suite failed for a correct backend", name)
	}
}

// devWithEmptyBranch has two items and a branch without children.
func devWithEmptyBranch() *dev {
	d := newDev()
	empty := backend.ItemRef{ItemName: "empty"}
	d.els = []backend.BrowseElement{devElement("r"), devElement("w"), {Name: "empty", Ref: &empty}}
	return d
}

// TestSuite_AcceptsAnEmptyBranch: the table of §3.8.1 (p.71) lists it under
// the filter "branch", too.
func TestSuite_AcceptsAnEmptyBranch(t *testing.T) {
	shortWaits(t)
	accepts(t, "empty branch", func() Fixture { return devWithEmptyBranch().fix(xmlda.NewFloat64(2.5), false) })
}

// unfiltered ignores the filter "item".
type unfiltered struct{ *dev }

func (u unfiltered) Browse(ctx context.Context, req backend.BrowseRequest) (backend.BrowseResult, error) {
	if req.Filter == xmlda.BrowseFilterItem {
		req.Filter = xmlda.BrowseFilterAll
	}
	return u.dev.Browse(ctx, req)
}

func TestSuite_CatchesAnIgnoredItemFilter(t *testing.T) {
	shortWaits(t)
	if !runSuite(t, func() Fixture {
		d := devWithEmptyBranch()
		f := d.fix(xmlda.NewFloat64(2.5), false)
		f.Backend.Browser = unfiltered{d}
		return f
	}) {
		t.Error("the suite accepted a backend that returns a branch to a request for items")
	}
}
