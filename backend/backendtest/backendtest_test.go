package backendtest

import (
	"context"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// A conformance suite that only ever passes is worthless. These tests
// drive it against backends that break each documented invariant on
// purpose, and assert that the corresponding check fails.

type okStatus struct{}

func (okStatus) GetStatus(context.Context, string) (backend.ServerStatus, error) {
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
