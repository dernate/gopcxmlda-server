package backendtest

import (
	"context"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// flawed is a backend with every capability that keeps the contract, apart
// from the one rule that flaw names. "" breaks none.
type flawed struct {
	flaw string

	mu       sync.Mutex
	value    xmlda.Value
	quality  xmlda.OPCQuality
	ts       time.Time
	watchers map[chan backend.ChangeEvent]bool

	// What the flaws that change what was returned go on writing into.
	reads   []backend.Result[backend.ItemSample]
	props   []backend.Property
	locales []string
	rates   []time.Duration
	ref     backend.ItemRef
	stamp   time.Time
	// block is never closed while the checks run.
	block chan struct{}
}

func newFlawed(flaw string) *flawed {
	return &flawed{
		flaw: flaw, value: xmlda.NewFloat64(1.5), quality: xmlda.NewGoodQuality(), ts: time.Now(),
		watchers: map[chan backend.ChangeEvent]bool{}, block: make(chan struct{}),
		locales: []string{"en", "de"}, rates: make([]time.Duration, 8),
	}
}

func (b *flawed) fixture() Fixture {
	return Fixture{
		Backend:      backend.Backend{Status: b, Reader: b, Writer: b, Browser: b, Properties: b},
		ReadableItem: backend.ItemRef{ItemName: "ok"},
		UnknownItem:  backend.ItemRef{ItemName: "missing"},
		WritableItem: backend.ItemRef{ItemName: "ok"},
		WriteValue:   xmlda.NewFloat64(2.5),
	}
}

func (b *flawed) hang(ctx context.Context, method string) {
	if b.flaw == method+" hangs when the context is done" && ctx.Err() != nil {
		<-b.block
	}
}

func (b *flawed) GetStatus(ctx context.Context) (backend.ServerStatus, error) {
	b.hang(ctx, "GetStatus")
	b.mu.Lock()
	defer b.mu.Unlock()
	locales := slices.Clone(b.locales)
	if b.flaw == "reorders the locales it returned" {
		if id, ok := backend.LocaleFromContext(ctx); ok && id == "de" {
			b.locales[0], b.locales[1] = "de", "en"
		}
		locales = b.locales
	}
	return backend.ServerStatus{State: xmlda.ServerStateRunning, StartTime: time.Unix(0, 0).UTC(), SupportedLocaleIDs: locales}, nil
}

func (b *flawed) sample() backend.ItemSample {
	return backend.ItemSample{Value: b.value, Quality: b.quality, Timestamp: b.ts}
}

// readSample is sample with what is wrong in Read alone, so that the check of
// events cannot be the one that notices.
func (b *flawed) readSample() backend.ItemSample {
	s := b.sample()
	switch b.flaw {
	case "no value, good quality":
		s.Value = xmlda.NewNil(b.value.TypeName())
	case "a value that cannot be encoded":
		s.Value = xmlda.NewString("\x01")
	case "a quality that does not exist":
		// Only instead of good, so that writing a quality still works.
		if s.Quality.IsGood() {
			s.Quality = xmlda.NewQuality("good ", xmlda.LimitNone, 0)
		}
	}
	return s
}

func (b *flawed) Read(ctx context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	b.hang(ctx, "Read")
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []backend.Result[backend.ItemSample]
	if b.flaw == "reuses the result slice of Read" {
		b.reads = slices.Grow(b.reads[:0], len(items))
		out = b.reads[:0]
	}
	var unknown int
	for _, it := range items {
		if it.Ref.ItemName != "ok" {
			unknown++
			out = append(out, backend.Result[backend.ItemSample]{ResultID: xmlda.ErrUnknownItemName})
			continue
		}
		out = append(out, backend.Result[backend.ItemSample]{Value: b.readSample()})
	}
	if b.flaw == "puts unknown items last" && unknown > 0 {
		slices.SortStableFunc(out, func(x, y backend.Result[backend.ItemSample]) int {
			switch {
			case x.ResultID.IsError() == y.ResultID.IsError():
				return 0
			case x.ResultID.IsError():
				return 1
			}
			return -1
		})
	}
	return out, nil
}

func (b *flawed) Write(ctx context.Context, items []backend.WriteRequestItem) ([]backend.Result[backend.WriteOutcome], error) {
	b.hang(ctx, "Write")
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]backend.Result[backend.WriteOutcome], len(items))
	for i, it := range items {
		if it.Ref.ItemName != "ok" {
			if b.flaw == "Write fails as a whole for an unknown item" {
				return nil, errUnknown
			}
			out[i].ResultID = xmlda.ErrUnknownItemName
			continue
		}
		v, err := it.Value.ConvertTo(xmlda.TypeDouble)
		if err != nil {
			if b.flaw != "takes a value of any type" {
				out[i].ResultID = xmlda.ErrBadType
				continue
			}
			v = it.Value
		}
		// The value of a write whose quality is not good is ignored.
		if it.Quality != nil && !it.Quality.IsGood() {
			v = b.value
		}
		switch {
		case b.flaw == "drops the quality written" && it.Quality != nil && it.Timestamp != nil:
			b.value, b.ts = v, *it.Timestamp
		case b.flaw == "drops the timestamp written" && it.Quality != nil && it.Timestamp != nil:
			b.value, b.quality, b.ts = v, *it.Quality, time.Now()
		case b.flaw == "refuses quality and timestamp but writes the value" && it.Quality != nil:
			b.value = v
			out[i].ResultID = xmlda.ErrNotSupported
			continue
		default:
			b.value, b.quality, b.ts = v, xmlda.NewGoodQuality(), time.Now()
			if it.Quality != nil {
				b.quality = *it.Quality
			}
			if it.Timestamp != nil {
				b.ts = *it.Timestamp
			}
		}
		if b.flaw == "changes a time it returned" {
			b.stamp = b.ts.Add(time.Duration(len(b.watchers)) * time.Second)
			if it.Quality != nil {
				b.stamp = b.stamp.Add(time.Minute)
			}
			out[i].Value.Timestamp = &b.stamp
		}
		if b.flaw == "never sends a change" {
			continue
		}
		ev := backend.ChangeEvent{Ref: it.Ref, Sample: b.sample()}
		if b.flaw == "stamps events by a clock that is behind" {
			ev.Sample.Timestamp = ev.Sample.Timestamp.Add(-time.Minute)
		}
		if b.flaw == "sends no value with a good quality" {
			ev.Sample.Value = xmlda.NewNil(b.value.TypeName())
		}
		for ch := range b.watchers {
			select {
			case ch <- ev:
			default:
			}
		}
	}
	return out, nil
}

func (b *flawed) WatchItems(ctx context.Context, _ []backend.WatchRequest) (<-chan backend.ChangeEvent, error) {
	b.hang(ctx, "WatchItems")
	ch := make(chan backend.ChangeEvent, 8)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.watchers[ch] = true
	go func() {
		<-ctx.Done()
		b.mu.Lock()
		defer b.mu.Unlock()
		delete(b.watchers, ch)
		close(ch)
	}()
	return ch, nil
}

func (b *flawed) ReviseSamplingRates(ctx context.Context, reqs []backend.RateRequest) ([]time.Duration, error) {
	b.hang(ctx, "ReviseSamplingRates")
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]time.Duration, len(reqs))
	if b.flaw == "reuses the slice of rates" {
		out = b.rates[:len(reqs)]
	}
	for i, r := range reqs {
		out[i] = max(r.RequestedSamplingRate, 100*time.Millisecond)
	}
	return out, nil
}

func (b *flawed) properties(all bool, names []xmlda.QName, values bool) []backend.Property {
	props := []backend.Property{
		{ID: xmlda.PropDescription, Value: xmlda.NewString("d"), Ref: &backend.ItemRef{ItemName: "ok.description"}},
		{ID: xmlda.PropValue, Value: b.value},
	}
	switch b.flaw {
	case "a property value with an E_ code":
		props[1].ResultID = xmlda.ErrWriteOnly
	case "a property value that cannot be encoded":
		props[1].Value = xmlda.NewString("\x01")
	case "reuses the Ref of a property":
		b.ref = backend.ItemRef{ItemName: "p" + strconv.Itoa(len(names))}
		if values {
			b.ref.ItemPath = "v"
		}
		props[0].Ref = &b.ref
	}
	if b.flaw == "strips the values from the properties it returned" {
		if b.props == nil {
			b.props = props
		}
		for i := range b.props {
			b.props[i].Value = props[i].Value
			if !values {
				b.props[i].Value = xmlda.Value{}
			}
		}
		props = b.props
	}
	if all {
		return props
	}
	var named []backend.Property
	for _, p := range props {
		if slices.Contains(names, p.QName()) {
			if !values {
				p.Value = xmlda.Value{}
			}
			named = append(named, p)
		}
	}
	return named
}

func (b *flawed) GetProperties(ctx context.Context, reqs []backend.PropertyRequest) ([]backend.Result[[]backend.Property], error) {
	b.hang(ctx, "GetProperties")
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]backend.Result[[]backend.Property], len(reqs))
	for i, r := range reqs {
		if r.Ref.ItemName != "ok" {
			out[i].ResultID = xmlda.ErrUnknownItemName
			continue
		}
		out[i].Value = b.properties(r.All, r.Names, r.IncludeValues)
	}
	return out, nil
}

func (b *flawed) Browse(ctx context.Context, req backend.BrowseRequest) (backend.BrowseResult, error) {
	b.hang(ctx, "Browse")
	b.mu.Lock()
	defer b.mu.Unlock()
	switch req.Ref.ItemName {
	case "":
	case "missing":
		return backend.BrowseResult{}, &backend.Error{Code: xmlda.ErrUnknownItemName}
	default:
		return backend.BrowseResult{}, nil
	}
	if req.Filter == xmlda.BrowseFilterBranch {
		return backend.BrowseResult{}, nil // there are only items
	}
	var all []backend.BrowseElement
	for _, name := range []string{"ok", "b", "c"} {
		el := backend.BrowseElement{Name: name, Ref: &backend.ItemRef{ItemName: name}, IsItem: true}
		if req.ReturnAllProperties || len(req.PropertyNames) > 0 {
			el.Properties = b.properties(req.ReturnAllProperties, req.PropertyNames, req.ReturnPropertyValues)
		}
		all = append(all, el)
	}
	start := 0
	if req.ContinuationPoint != "" {
		n, err := strconv.Atoi(req.ContinuationPoint)
		if err != nil || n < 0 || n > len(all) {
			return backend.BrowseResult{}, &backend.Error{Code: xmlda.ErrInvalidContinuationPoint}
		}
		start = n
	}
	res := backend.BrowseResult{Elements: all[start:]}
	if n := req.MaxElementsReturned; n > 0 && n < len(res.Elements) && b.flaw != "ignores MaxElementsReturned" {
		res.Elements, res.MoreElements = res.Elements[:n], true
		next := start + n
		if b.flaw == "skips an element between two pages" {
			next++
		}
		res.ContinuationPoint = strconv.Itoa(next)
	}
	return res, nil
}

// runSuite reports whether Run fails. As with a real backend, every check
// gets a fixture of its own.
func runSuite(t *testing.T, fixture func() Fixture) bool {
	t.Helper()
	return runCapturing(t, "suite", func(t *testing.T, _ Fixture) {
		Run(t, func(*testing.T) Fixture { return fixture() })
	}, Fixture{})
}

// TestSuite_CatchesEachBrokenRule runs the whole suite over backends that
// each break one rule, and over the one that breaks none.
func TestSuite_CatchesEachBrokenRule(t *testing.T) {
	shortWaits(t)
	for _, flaw := range []string{
		"",
		"no value, good quality",
		"sends no value with a good quality",
		"a value that cannot be encoded",
		"a quality that does not exist",
		"puts unknown items last",
		"Write fails as a whole for an unknown item",
		"takes a value of any type",
		"drops the quality written",
		"drops the timestamp written",
		"refuses quality and timestamp but writes the value",
		"never sends a change",
		"stamps events by a clock that is behind",
		"a property value with an E_ code",
		"a property value that cannot be encoded",
		"ignores MaxElementsReturned",
		"skips an element between two pages",
		"GetStatus hangs when the context is done",
		"Read hangs when the context is done",
		"Write hangs when the context is done",
		"Browse hangs when the context is done",
		"GetProperties hangs when the context is done",
		"ReviseSamplingRates hangs when the context is done",
		"WatchItems hangs when the context is done",
		"reuses the result slice of Read",
		"strips the values from the properties it returned",
		"reuses the Ref of a property",
		"reorders the locales it returned",
		"reuses the slice of rates",
		"changes a time it returned",
	} {
		var all []*flawed
		failed := runSuite(t, func() Fixture {
			all = append(all, newFlawed(flaw))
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

// TestSuite_AcceptsAReadOnlyBackend: Status and Reader alone are a backend.
func TestSuite_AcceptsAReadOnlyBackend(t *testing.T) {
	if runSuite(t, func() Fixture { return fixtureFor(goodReader{}) }) {
		t.Error("the suite failed for a conforming read-only backend")
	}
}
