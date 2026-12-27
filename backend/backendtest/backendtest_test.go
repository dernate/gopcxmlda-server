package backendtest

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// A conformance suite that only ever passes is worthless. These tests
// drive it against backends that break each documented invariant on
// purpose, and assert that the corresponding check fails.

type okStatus struct{}

func (okStatus) GetStatus(context.Context) (backend.ServerStatus, error) {
	return backend.ServerStatus{
		State: xmlda.ServerStateRunning, StartTime: time.Unix(0, 0).UTC(),
		SupportedLocaleIDs: []string{"en-US"},
	}, nil
}

// goodReader is the baseline every broken variant below is a small
// deviation from.
type goodReader struct{}

func (goodReader) Read(_ context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	out := make([]backend.Result[backend.ItemSample], len(items))
	for i, it := range items {
		if it.Ref.ItemName == "missing" {
			out[i] = backend.Result[backend.ItemSample]{ResultID: xmlda.ErrUnknownItemName}
			continue
		}
		out[i] = backend.Result[backend.ItemSample]{
			Value: backend.ItemSample{Value: xmlda.NewFloat64(1.5), Timestamp: time.Unix(0, 0).UTC()},
		}
	}
	return out, nil
}

type shortReader struct{ goodReader }

func (s shortReader) Read(ctx context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	out, err := s.goodReader.Read(ctx, items)
	if len(out) > 0 {
		out = out[:len(out)-1]
	}
	return out, err
}

type wholeOpErrorReader struct{ goodReader }

func (w wholeOpErrorReader) Read(ctx context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	for _, it := range items {
		if it.Ref.ItemName == "missing" {
			return nil, errUnknown
		}
	}
	return w.goodReader.Read(ctx, items)
}

var errUnknown = &backend.BackendError{Code: xmlda.ErrNotSupported}

// No embedded goodReader: backend.Reader is a single-method interface
// and this type overrides that method, so the embedding was dead weight.
type valuelessReader struct{}

func (valuelessReader) Read(_ context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	// The Value is never constructed — the single most damaging backend
	// mistake, because a Value with no declared type cannot be encoded.
	return make([]backend.Result[backend.ItemSample], len(items)), nil
}

func fixtureFor(r backend.Reader) Fixture {
	return Fixture{
		Backend:      backend.Backend{Status: okStatus{}, Reader: r},
		ReadableItem: backend.ItemRef{ItemName: "ok"},
		UnknownItem:  backend.ItemRef{ItemName: "missing"},
	}
}

// runCapturing runs one check against a fixture and reports whether it
// failed, without failing the enclosing test.
func runCapturing(t *testing.T, name string, fn func(*testing.T, Fixture), f Fixture) bool {
	t.Helper()
	var failed bool
	inner := func(t *testing.T) { fn(t, f) }
	failed = !testing.RunTests(func(string, string) (bool, error) { return true, nil },
		[]testing.InternalTest{{Name: name, F: inner}})
	return failed
}

func TestSuite_CatchesAShortResultSlice(t *testing.T) {
	if !runCapturing(t, "shape", testReadResultShape, fixtureFor(shortReader{})) {
		t.Error("the suite accepted a backend returning fewer results than items")
	}
}

func TestSuite_CatchesAWholeOperationErrorForOneItem(t *testing.T) {
	if !runCapturing(t, "perItem", testReadUnknownItemIsPerItem, fixtureFor(wholeOpErrorReader{})) {
		t.Error("the suite accepted a backend that fails the whole operation for one unknown item")
	}
}

func TestSuite_CatchesAnUnconstructedValue(t *testing.T) {
	if !runCapturing(t, "encodable", testReadValuesAreEncodable, fixtureFor(valuelessReader{})) {
		t.Error("the suite accepted a sample whose Value has no declared type")
	}
}

func TestSuite_AcceptsAConformingBackend(t *testing.T) {
	f := fixtureFor(goodReader{})
	for name, fn := range map[string]func(*testing.T, Fixture){
		"shape":     testReadResultShape,
		"perItem":   testReadUnknownItemIsPerItem,
		"empty":     testReadEmptyRequest,
		"encodable": testReadValuesAreEncodable,
	} {
		if runCapturing(t, name, fn, f) {
			t.Errorf("check %q failed against a conforming backend", name)
		}
	}
}

// TestSuite_CatchesAWatchThatIgnoresItsContext covers the one contract a
// server cannot enforce for the backend: closing the channel.
func TestSuite_CatchesAWatchThatIgnoresItsContext(t *testing.T) {
	f := fixtureFor(neverClosingWatcher{})
	if !runCapturing(t, "watch", testWatchClosesOnDone, f) {
		t.Error("the suite accepted a WatchItems that never closes its channel")
	}
}

type neverClosingWatcher struct{ goodReader }

func (neverClosingWatcher) WatchItems(context.Context, []backend.WatchRequest) (<-chan backend.ChangeEvent, error) {
	return make(chan backend.ChangeEvent), nil // never closed
}

func TestFixture_SkipsWhatItDoesNotDescribe(t *testing.T) {
	// A fixture that names no unknown item, no writer and no browser must
	// skip those checks rather than fail them — a backend implementing
	// only Status+Reader is a supported shape.
	f := Fixture{
		Backend:      backend.Backend{Status: okStatus{}, Reader: goodReader{}},
		ReadableItem: backend.ItemRef{ItemName: "ok"},
	}
	for name, fn := range map[string]func(*testing.T, Fixture){
		"perItem": testReadUnknownItemIsPerItem,
		"write":   testWriteResultShape,
		"browse":  testBrowseCursorIsUntrusted,
		"props":   testGetPropertiesResultShape,
		"watch":   testWatchClosesOnDone,
	} {
		if runCapturing(t, name, fn, f) {
			t.Errorf("check %q failed on a fixture that does not describe it; it should skip", name)
		}
	}
}

var vendorCode = xmlda.ErrorCode{QName: xmlda.QName{Space: "urn:vendor", Local: "S_ESTIMATED"}}

// codeReader gives every sample the same result code.
type codeReader struct {
	goodReader
	code xmlda.ErrorCode
}

func (r codeReader) Read(ctx context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	out, err := r.goodReader.Read(ctx, items)
	for i := range out {
		out[i].ResultID = r.code
	}
	return out, err
}

func TestSuite_ChecksTheFormOfResultCodes(t *testing.T) {
	for name, tc := range map[string]struct {
		code  xmlda.ErrorCode
		fails bool
	}{
		"standard code":                  {xmlda.SuccessClamp, false},
		"vendor code":                    {vendorCode, false},
		"no namespace":                   {xmlda.ErrorCode{QName: xmlda.QName{Local: "S_ESTIMATED"}}, true},
		"not one of the OPC namespace's": {xmlda.ErrorCode{QName: xmlda.QName{Space: xmlda.Namespace, Local: "S_ESTIMATED"}}, true},
		"neither E_ nor S_":              {xmlda.ErrorCode{QName: xmlda.QName{Space: "urn:vendor", Local: "ESTIMATED"}}, true},
	} {
		if failed := runCapturing(t, "code", testReadResultShape, fixtureFor(codeReader{code: tc.code})); failed != tc.fails {
			t.Errorf("%s: the suite failed: %v, want %v", name, failed, tc.fails)
		}
	}
}

// browserFunc is a backend.Browser made of a function.
type browserFunc func(backend.BrowseRequest) (backend.BrowseResult, error)

func (f browserFunc) Browse(_ context.Context, req backend.BrowseRequest) (backend.BrowseResult, error) {
	return f(req)
}

// goodBrowse has two elements at the root and hands out the cursor "1".
func goodBrowse(req backend.BrowseRequest) (backend.BrowseResult, error) {
	all := []backend.BrowseElement{{Name: "ok", Ref: &backend.ItemRef{ItemName: "ok"}, IsItem: true}, {Name: "b", IsItem: true}}
	switch {
	case req.Ref.ItemName == "missing":
		return backend.BrowseResult{}, &backend.BackendError{Code: xmlda.ErrUnknownItemName}
	case req.ContinuationPoint == "1":
		return backend.BrowseResult{Elements: all[1:]}, nil
	case req.ContinuationPoint != "":
		return backend.BrowseResult{}, &backend.BackendError{Code: xmlda.ErrInvalidContinuationPoint}
	case req.MaxElementsReturned == 1:
		return backend.BrowseResult{Elements: all[:1], ContinuationPoint: "1", MoreElements: true}, nil
	}
	return backend.BrowseResult{Elements: all}, nil
}

func TestSuite_ChecksTheErrorsOfBrowse(t *testing.T) {
	// answer replaces what goodBrowse says about a cursor or level it
	// refuses.
	answer := func(res backend.BrowseResult, err error) browserFunc {
		return func(req backend.BrowseRequest) (backend.BrowseResult, error) {
			if _, refused := goodBrowse(req); refused != nil {
				return res, err
			}
			return goodBrowse(req)
		}
	}
	notPaging := func(req backend.BrowseRequest) (backend.BrowseResult, error) {
		req.MaxElementsReturned, req.ContinuationPoint = 0, ""
		return goodBrowse(req)
	}
	for name, tc := range map[string]struct {
		browse                  browserFunc
		cursorFails, levelFails bool
	}{
		"good":            {goodBrowse, false, false},
		"does not page":   {notPaging, false, false},
		"empty success":   {answer(backend.BrowseResult{}, nil), true, true},
		"plain error":     {answer(backend.BrowseResult{}, context.Canceled), true, true},
		"a success code":  {answer(backend.BrowseResult{}, &backend.BackendError{Code: xmlda.SuccessClamp}), true, true},
		"only a vendor's": {answer(backend.BrowseResult{}, &backend.BackendError{Code: xmlda.ErrorCode{QName: xmlda.QName{Space: "urn:v", Local: "E_GONE"}}}), true, true},
	} {
		f := fixtureFor(goodReader{})
		f.Backend.Browser = tc.browse
		if failed := runCapturing(t, "cursor", testBrowseCursorIsUntrusted, f); failed != tc.cursorFails {
			t.Errorf("%s: the check of cursors failed: %v, want %v", name, failed, tc.cursorFails)
		}
		if failed := runCapturing(t, "level", testBrowseUnknownLevel, f); failed != tc.levelFails {
			t.Errorf("%s: the check of levels failed: %v, want %v", name, failed, tc.levelFails)
		}
	}
}

// eventReader is a ChangeNotifier that sends one event.
type eventReader struct {
	goodReader
	ev backend.ChangeEvent
}

func (r eventReader) WatchItems(ctx context.Context, _ []backend.WatchRequest) (<-chan backend.ChangeEvent, error) {
	ch := make(chan backend.ChangeEvent, 1)
	ch <- r.ev
	go func() { <-ctx.Done(); close(ch) }()
	return ch, nil
}

func TestSuite_ChecksEvents(t *testing.T) {
	ok, value := backend.ItemRef{ItemName: "ok"}, backend.ItemSample{Value: xmlda.NewInt32(1)}
	for name, tc := range map[string]struct {
		ev    backend.ChangeEvent
		fails bool
	}{
		"value":                     {backend.ChangeEvent{Ref: ok, Sample: value}, false},
		"value with an S_ code":     {backend.ChangeEvent{Ref: ok, Sample: value, ResultID: vendorCode}, false},
		"E_ code":                   {backend.ChangeEvent{Ref: ok, ResultID: xmlda.ErrAccessDenied}, false},
		"Err":                       {backend.ChangeEvent{Ref: ok, Err: context.Canceled}, false},
		"nothing":                   {backend.ChangeEvent{Ref: ok}, true},
		"S_ code without a value":   {backend.ChangeEvent{Ref: ok, ResultID: vendorCode}, true},
		"S_ code with an Err":       {backend.ChangeEvent{Ref: ok, Sample: value, ResultID: vendorCode, Err: context.Canceled}, true},
		"Err without a usable code": {backend.ChangeEvent{Ref: ok, Err: &backend.BackendError{}}, true},
		"another item":              {backend.ChangeEvent{Ref: backend.ItemRef{ItemName: "other"}, Sample: value}, true},
	} {
		if failed := runCapturing(t, "event", testWatchEvents, fixtureFor(eventReader{ev: tc.ev})); failed != tc.fails {
			t.Errorf("%s: the suite failed: %v, want %v", name, failed, tc.fails)
		}
	}
}

var (
	description = xmlda.StandardPropertyName(xmlda.PropDescription)
	calibrated  = xmlda.QName{Space: "urn:vendor", Local: "calibrated"}
)

// propertyBackend has one item with a standard property and one of its own,
// and answer decides which of them it returns.
type propertyBackend struct {
	answer func(all bool, names []xmlda.QName, values bool) []backend.Property
}

func answerWell(all bool, names []xmlda.QName, values bool) []backend.Property {
	var out []backend.Property
	for _, p := range []backend.Property{{ID: xmlda.PropDescription}, {Name: calibrated.Local, Namespace: calibrated.Space}} {
		if all || slices.Contains(names, p.QName()) {
			if values {
				p.Value = xmlda.NewString("x")
			}
			out = append(out, p)
		}
	}
	return out
}

func (b propertyBackend) GetProperties(_ context.Context, reqs []backend.PropertyRequest) ([]backend.Result[[]backend.Property], error) {
	out := make([]backend.Result[[]backend.Property], len(reqs))
	for i, r := range reqs {
		out[i].Value = b.answer(r.All, r.Names, r.IncludeValues)
	}
	return out, nil
}

func (b propertyBackend) Browse(_ context.Context, req backend.BrowseRequest) (backend.BrowseResult, error) {
	if req.Ref.ItemName == "" {
		return backend.BrowseResult{Elements: []backend.BrowseElement{{Name: "b", Ref: &backend.ItemRef{ItemName: "b"}, HasChildren: true}}}, nil
	}
	return backend.BrowseResult{Elements: []backend.BrowseElement{{Name: "ok", Ref: &backend.ItemRef{ItemName: "ok"}, IsItem: true,
		Properties: b.answer(req.ReturnAllProperties, req.PropertyNames, req.ReturnPropertyValues)}}}, nil
}

func TestSuite_ChecksPropertiesByName(t *testing.T) {
	for name, tc := range map[string]struct {
		answer             func(all bool, names []xmlda.QName, values bool) []backend.Property
		getFails, brsFails bool
	}{
		"good": {answerWell, false, false},
		"says what it does not have": {func(all bool, names []xmlda.QName, values bool) []backend.Property {
			out := answerWell(all, names, values)
			for _, n := range names {
				if n != description && n != calibrated {
					out = append(out, backend.Property{Name: n.Local, Namespace: n.Space, ResultID: xmlda.ErrInvalidPID})
				}
			}
			return out
		}, false, false},
		"ignores the names": {func(all bool, names []xmlda.QName, values bool) []backend.Property {
			return answerWell(all || len(names) > 0, nil, values)
		}, true, true},
		"knows no names of its own": {func(all bool, names []xmlda.QName, values bool) []backend.Property {
			return answerWell(all, slices.DeleteFunc(slices.Clone(names), func(n xmlda.QName) bool { return n == calibrated }), values)
		}, true, true},
		"says yes to everything": {func(all bool, names []xmlda.QName, values bool) []backend.Property {
			out := answerWell(all, names, values)
			for _, n := range names {
				if n != description && n != calibrated {
					out = append(out, backend.Property{Name: n.Local, Namespace: n.Space})
				}
			}
			return out
		}, true, true},
		// Browse asks for all properties with values here.
		"no property without a value": {func(all bool, names []xmlda.QName, values bool) []backend.Property {
			if !values {
				return nil
			}
			return answerWell(all, names, values)
		}, true, true},
		"properties nobody asked for": {func(all bool, names []xmlda.QName, values bool) []backend.Property {
			return answerWell(all || len(names) == 0, names, values)
		}, false, true},
	} {
		f := fixtureFor(goodReader{})
		b := propertyBackend{tc.answer}
		f.Backend.Properties, f.Backend.Browser = b, b
		if failed := runCapturing(t, "get", testGetPropertiesByName, f); failed != tc.getFails {
			t.Errorf("%s: the check of GetProperties failed: %v, want %v", name, failed, tc.getFails)
		}
		if failed := runCapturing(t, "browse", testBrowsePropertiesByName, f); failed != tc.brsFails {
			t.Errorf("%s: the check of Browse failed: %v, want %v", name, failed, tc.brsFails)
		}
	}
}

func TestSuite_ChecksTheNamesOfProperties(t *testing.T) {
	for name, tc := range map[string]struct {
		p     backend.Property
		fails bool
	}{
		"standard":                {backend.Property{ID: xmlda.PropDescription}, false},
		"vendor's own":            {backend.Property{Name: "a", Namespace: "urn:v"}, false},
		"no name":                 {backend.Property{}, true},
		"no name for an error":    {backend.Property{ResultID: xmlda.ErrWriteOnly}, true},
		"unknown ID without name": {backend.Property{ID: 5000}, true},
		"no namespace":            {backend.Property{Name: "a"}, true},
		"not an OPC property":     {backend.Property{Name: "a", Namespace: xmlda.Namespace}, true},
	} {
		f := fixtureFor(goodReader{})
		f.Backend.Properties = propertyBackend{func(bool, []xmlda.QName, bool) []backend.Property { return []backend.Property{tc.p} }}
		if failed := runCapturing(t, "names", testGetPropertiesResultShape, f); failed != tc.fails {
			t.Errorf("%s: the suite failed: %v, want %v", name, failed, tc.fails)
		}
	}
}

// rateReader is a SamplingRateReviser made of a function.
type rateReader struct {
	goodReader
	revise func(backend.RateRequest) time.Duration
	short  int // how many results are missing
}

func (r rateReader) ReviseSamplingRates(_ context.Context, reqs []backend.RateRequest) ([]time.Duration, error) {
	out := make([]time.Duration, len(reqs))
	for i, req := range reqs {
		out[i] = r.revise(req)
	}
	return out[r.short:], nil
}

func TestSuite_ChecksSamplingRates(t *testing.T) {
	cycle := func(r backend.RateRequest) time.Duration { return max(r.RequestedSamplingRate, 100*time.Millisecond) }
	for name, tc := range map[string]struct {
		r     rateReader
		fails bool
	}{
		"scan cycle":      {rateReader{revise: cycle}, false},
		"no opinion":      {rateReader{revise: func(backend.RateRequest) time.Duration { return 0 }}, false},
		"always the same": {rateReader{revise: func(backend.RateRequest) time.Duration { return time.Second }}, false},
		"any rate, and its own idea of fast": {rateReader{revise: func(r backend.RateRequest) time.Duration {
			return max(r.RequestedSamplingRate, time.Millisecond)
		}}, false},
		"a result too few": {rateReader{revise: cycle, short: 1}, true},
		"0 taken for a missing rate": {rateReader{revise: func(r backend.RateRequest) time.Duration {
			if r.RequestedSamplingRate == 0 {
				return time.Second
			}
			return cycle(r)
		}}, true},
		"no opinion on 0 only": {rateReader{revise: func(r backend.RateRequest) time.Duration {
			if r.RequestedSamplingRate == 0 {
				return 0
			}
			return cycle(r)
		}}, true},
		"an opinion on 0 only": {rateReader{revise: func(r backend.RateRequest) time.Duration {
			if r.RequestedSamplingRate == 0 {
				return time.Second
			}
			return 0
		}}, true},
	} {
		if failed := runCapturing(t, "rates", testReviseSamplingRates, fixtureFor(tc.r)); failed != tc.fails {
			t.Errorf("%s: the suite failed: %v, want %v", name, failed, tc.fails)
		}
	}
}

// localeBackend answers GetStatus and Read by functions of the locale.
type localeBackend struct {
	status func(id string, ok bool) (backend.ServerStatus, error)
	read   func(id string, ok bool) error
}

func (b localeBackend) GetStatus(ctx context.Context) (backend.ServerStatus, error) {
	return b.status(backend.LocaleFromContext(ctx))
}

func (b localeBackend) Read(ctx context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	if err := b.read(backend.LocaleFromContext(ctx)); err != nil {
		return nil, err
	}
	return goodReader{}.Read(ctx, items)
}

type writerFunc func(ctx context.Context, items []backend.WriteRequestItem) ([]backend.Result[backend.WriteOutcome], error)

func (f writerFunc) Write(ctx context.Context, items []backend.WriteRequestItem) ([]backend.Result[backend.WriteOutcome], error) {
	return f(ctx, items)
}

// TestSuite_ChecksWritesInAnyLocale: only a string depends on the locale of
// the client that writes it (§3.4.1, p.53).
func TestSuite_ChecksWritesInAnyLocale(t *testing.T) {
	known := func(ctx context.Context) bool {
		id, ok := backend.RequestedLocaleFromContext(ctx)
		return !ok || id == "en"
	}
	for name, tc := range map[string]struct {
		value xmlda.Value
		code  func(ctx context.Context, v xmlda.Value) (xmlda.ErrorCode, error)
		fails bool
	}{
		"refuses strings only": {xmlda.NewFloat64(1.5), func(ctx context.Context, v xmlda.Value) (xmlda.ErrorCode, error) {
			if v.Type() == xmlda.TypeString && !known(ctx) {
				return xmlda.ErrBadType, nil
			}
			return xmlda.ErrorCode{}, nil
		}, false},
		"refuses a string": {xmlda.NewString("1,5"), func(ctx context.Context, _ xmlda.Value) (xmlda.ErrorCode, error) {
			if !known(ctx) {
				return xmlda.ErrBadType, nil
			}
			return xmlda.ErrorCode{}, nil
		}, false},
		"refuses everything": {xmlda.NewFloat64(1.5), func(ctx context.Context, _ xmlda.Value) (xmlda.ErrorCode, error) {
			if !known(ctx) {
				return xmlda.ErrBadType, nil
			}
			return xmlda.ErrorCode{}, nil
		}, true},
		"fails the operation": {xmlda.NewFloat64(1.5), func(ctx context.Context, _ xmlda.Value) (xmlda.ErrorCode, error) {
			if !known(ctx) {
				return xmlda.ErrorCode{}, errors.New("unknown locale")
			}
			return xmlda.ErrorCode{}, nil
		}, true},
	} {
		f := fixtureFor(goodReader{})
		f.WritableItem, f.WriteValue = f.ReadableItem, tc.value
		f.Backend.Writer = writerFunc(func(ctx context.Context, items []backend.WriteRequestItem) ([]backend.Result[backend.WriteOutcome], error) {
			out := make([]backend.Result[backend.WriteOutcome], len(items))
			for i, it := range items {
				var err error
				if out[i].ResultID, err = tc.code(ctx, it.Value); err != nil {
					return nil, err
				}
			}
			return out, nil
		})
		if failed := runCapturing(t, name, testWriteInAnyLocale, f); failed != tc.fails {
			t.Errorf("%s: failed = %v, want %v", name, failed, tc.fails)
		}
	}
}

func TestSuite_ChecksLocales(t *testing.T) {
	start := time.Unix(1, 0)
	listed := func(ids ...string) (backend.ServerStatus, error) {
		return backend.ServerStatus{State: xmlda.ServerStateRunning, StartTime: start, SupportedLocaleIDs: ids}, nil
	}
	good := localeBackend{
		status: func(string, bool) (backend.ServerStatus, error) { return listed("en", "de", "") },
		read:   func(string, bool) error { return nil },
	}
	for name, tc := range map[string]struct {
		change func(*localeBackend)
		fails  bool
	}{
		"good": {func(*localeBackend) {}, false},
		"none": {func(b *localeBackend) {
			b.status = func(string, bool) (backend.ServerStatus, error) { return listed() }
		}, true},
		"needs a locale": {func(b *localeBackend) {
			b.status = func(_ string, ok bool) (backend.ServerStatus, error) {
				if !ok {
					return backend.ServerStatus{}, errUnknown
				}
				return listed("en")
			}
		}, true},
		"lists only the current one": {func(b *localeBackend) {
			b.status = func(id string, ok bool) (backend.ServerStatus, error) {
				if ok {
					return listed(id)
				}
				return listed("en", "de")
			}
		}, true},
		"cannot read in one of them": {func(b *localeBackend) {
			b.read = func(id string, _ bool) error {
				if id == "de" {
					return errUnknown
				}
				return nil
			}
		}, true},
		"takes the invariant one for none": {func(b *localeBackend) {
			b.read = func(id string, ok bool) error {
				if ok && id == "" {
					return errUnknown
				}
				return nil
			}
		}, true},
	} {
		b := good
		tc.change(&b)
		f := Fixture{Backend: backend.Backend{Status: b, Reader: b}, ReadableItem: backend.ItemRef{ItemName: "ok"}}
		if failed := runCapturing(t, "locales", testLocales, f); failed != tc.fails {
			t.Errorf("%s: the suite failed: %v, want %v", name, failed, tc.fails)
		}
	}
}

// fixedProperties answers every request with the same properties.
type fixedProperties []backend.Property

func (p fixedProperties) GetProperties(_ context.Context, reqs []backend.PropertyRequest) ([]backend.Result[[]backend.Property], error) {
	out := make([]backend.Result[[]backend.Property], len(reqs))
	for i := range out {
		out[i].Value = p
	}
	return out, nil
}

func TestSuite_ChecksTheEngineeringUnitRange(t *testing.T) {
	high := func(v xmlda.Value) backend.Property { return backend.Property{ID: xmlda.PropHighEU, Value: v} }
	low := func(v xmlda.Value) backend.Property { return backend.Property{ID: xmlda.PropLowEU, Value: v} }
	for name, tc := range map[string]struct {
		props fixedProperties
		fails bool
	}{
		"none":     {nil, false},
		"invalid":  {fixedProperties{{ID: xmlda.PropHighEU, ResultID: xmlda.ErrInvalidPID}, {ID: xmlda.PropLowEU, ResultID: xmlda.ErrInvalidPID}}, false},
		"a range":  {fixedProperties{high(xmlda.NewFloat64(5)), low(xmlda.NewFloat64(-5))}, false},
		"integers": {fixedProperties{high(xmlda.NewInt32(5)), low(xmlda.NewInt32(-5))}, false},
		"one only": {fixedProperties{high(xmlda.NewFloat64(5))}, true},
		"swapped":  {fixedProperties{high(xmlda.NewFloat64(-5)), low(xmlda.NewFloat64(5))}, true},
		"empty":    {fixedProperties{high(xmlda.NewFloat64(5)), low(xmlda.NewFloat64(5))}, true},
		"strings":  {fixedProperties{high(xmlda.NewString("5")), low(xmlda.NewString("0"))}, true},
	} {
		f := fixtureFor(goodReader{})
		f.Backend.Properties = tc.props
		if failed := runCapturing(t, "range", testEURange, f); failed != tc.fails {
			t.Errorf("%s: the suite failed: %v, want %v", name, failed, tc.fails)
		}
	}
}

// TestSuite_ChecksTheAnswersOfGetProperties: an item that does not exist is
// reported as such and costs the others nothing, and values that were asked
// for are there.
func TestSuite_ChecksTheAnswersOfGetProperties(t *testing.T) {
	unknown := func(answer func(*backend.Result[[]backend.Property]) error) propertyFunc {
		return func(ctx context.Context, reqs []backend.PropertyRequest) ([]backend.Result[[]backend.Property], error) {
			out, _ := propertyBackend{answerWell}.GetProperties(ctx, reqs)
			for i, r := range reqs {
				if r.Ref.ItemName == "missing" {
					out[i].Value = nil
					if err := answer(&out[i]); err != nil {
						return nil, err
					}
				}
			}
			return out, nil
		}
	}
	for name, tc := range map[string]struct {
		check func(*testing.T, Fixture)
		p     backend.PropertyReader
		fails bool
	}{
		"good": {testGetPropertiesUnknownItem, unknown(func(r *backend.Result[[]backend.Property]) error {
			r.ResultID = xmlda.ErrUnknownItemName
			return nil
		}), false},
		"unknown item fails the call":   {testGetPropertiesUnknownItem, unknown(func(*backend.Result[[]backend.Property]) error { return errUnknown }), true},
		"unknown item is a success":     {testGetPropertiesUnknownItem, unknown(func(*backend.Result[[]backend.Property]) error { return nil }), true},
		"the same properties for every": {testGetPropertiesUnknownItem, propertyBackend{answerWell}, true},
		"values":                        {testGetPropertiesValues, propertyBackend{answerWell}, false},
		"never a value": {testGetPropertiesValues, propertyBackend{func(all bool, names []xmlda.QName, _ bool) []backend.Property {
			return answerWell(all, names, false)
		}}, true},
		"one without a value": {testGetPropertiesValues, propertyBackend{func(all bool, names []xmlda.QName, values bool) []backend.Property {
			return append(answerWell(all, names, values), backend.Property{Name: "a", Namespace: "urn:v"})
		}}, false},
		"no properties": {testGetPropertiesValues, propertyBackend{func(bool, []xmlda.QName, bool) []backend.Property { return nil }}, false},
	} {
		f := fixtureFor(goodReader{})
		f.Backend.Properties = tc.p
		if failed := runCapturing(t, name, tc.check, f); failed != tc.fails {
			t.Errorf("%s: failed = %v, want %v", name, failed, tc.fails)
		}
	}
}

type propertyFunc func(context.Context, []backend.PropertyRequest) ([]backend.Result[[]backend.Property], error)

func (f propertyFunc) GetProperties(ctx context.Context, reqs []backend.PropertyRequest) ([]backend.Result[[]backend.Property], error) {
	return f(ctx, reqs)
}

// TestSuite_ChecksTheCodesOfWrite: like those of the other operations.
func TestSuite_ChecksTheCodesOfWrite(t *testing.T) {
	for _, tc := range []struct {
		code  xmlda.ErrorCode
		fails bool
	}{
		{xmlda.ErrorCode{}, false},
		{xmlda.ErrNotSupported, false},
		{codeIn("urn:v", "E_JAMMED"), false},
		{codeIn("", "E_READONLY"), true},
		{codeIn("urn:v", "JAMMED"), true},
		{codeIn(xmlda.Namespace, "E_JAMMED"), true},
	} {
		f := fixtureFor(goodReader{})
		f.WritableItem, f.WriteValue = f.ReadableItem, xmlda.NewInt32(1)
		f.Backend.Writer = writerFunc(func(_ context.Context, items []backend.WriteRequestItem) ([]backend.Result[backend.WriteOutcome], error) {
			out := make([]backend.Result[backend.WriteOutcome], len(items))
			for i := range out {
				out[i].ResultID = tc.code
			}
			return out, nil
		})
		for name, check := range map[string]func(*testing.T, Fixture){"shape": testWriteResultShape, "atomicity": testWriteAtomicity} {
			if failed := runCapturing(t, name, check, f); failed != tc.fails {
				t.Errorf("%s with %v: failed = %v, want %v", name, tc.code, failed, tc.fails)
			}
		}
	}
}

func codeIn(space, local string) xmlda.ErrorCode {
	return xmlda.ErrorCode{QName: xmlda.QName{Space: space, Local: local}}
}

// TestLocaleMatters: any one text that differs is enough.
func TestLocaleMatters(t *testing.T) {
	german := func(ctx context.Context) bool { id, _ := backend.LocaleFromContext(ctx); return id == "de" }
	status := func(info string) backend.StatusProvider {
		return localeBackend{status: func(id string, _ bool) (backend.ServerStatus, error) {
			if id != "de" {
				return backend.ServerStatus{StatusInfo: "running"}, nil
			}
			return backend.ServerStatus{StatusInfo: info}, nil
		}}
	}
	props := func(translate bool) propertyFunc {
		return func(ctx context.Context, _ []backend.PropertyRequest) ([]backend.Result[[]backend.Property], error) {
			p := backend.Property{ID: xmlda.PropDescription, Value: xmlda.NewString("boiler")}
			if translate && german(ctx) {
				p.Value = xmlda.NewString("Kessel")
			}
			return []backend.Result[[]backend.Property]{{Value: []backend.Property{p}}}, nil
		}
	}
	for _, tc := range []struct {
		status string
		props  bool
		want   bool
	}{{"running", false, false}, {"läuft", false, true}, {"running", true, true}} {
		f := Fixture{Backend: backend.Backend{Status: status(tc.status), Reader: goodReader{}, Properties: props(tc.props)}}
		if got := localeMatters(context.Background(), f, []string{"en", "de"}); got != tc.want {
			t.Errorf("%+v: %v", tc, got)
		}
	}
}
