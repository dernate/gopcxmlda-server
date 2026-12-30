// Package backendtest is a conformance suite for implementations of the
// interfaces in package backend.
//
// # The suite writes to your backend
//
// WARNING: the suite WRITES to the item that Fixture.WritableItem names: the
// value of Fixture.WriteValue, also with a quality and a timestamp, and a
// value of the WRONG TYPE. After a check that wrote, it writes back the value
// that the item had before, and the quality and the timestamp as far as the
// backend lets it, and reads the item until the value stays. It fails if the
// Write of that value succeeds and the item does not get it. A NOTE, not a
// failure, says that the quality or the timestamp is another one, as of a
// backend that stamps writes itself, or that the item was not restored, if it
// refuses the value, could not be read or had none. It
// cannot be verified for an item whose value changes by itself, nor for a
// device that applies a write more than four seconds after it accepted it, and
// nothing is restored if the test process is killed. Run it against a test
// instance, or against items reserved for it, NEVER against the setpoints of a
// live plant. Give WritableItem a value that can be written before the suite
// runs.
//
// A backend has to keep rules that the interfaces cannot express: results of
// the same length and order as the request; a whole-operation error only for
// what concerns the whole operation, and a per-item ResultID otherwise; a
// ServerState that exists and a StartTime; values that can be encoded, of the
// type that the property dataType names, and a bad quality for a value that is
// missing; property values only next to no code or an S_ code, and a value
// next to every S_ code; Value, Quality and Timestamp written all or not at
// all, by an item that takes any of them; the value left as it is by a write
// whose quality is not good; an item's type unchanged by a write, and nothing
// changed by a write that is refused; Browse elements as the filter asks for them, no more than
// asked for, and a continuation cursor treated as untrusted input;
// every call returning, also once its context is done; changes of watched
// items sent with the new value, stamped by the clock that stamps Read, and the
// channel closed when the context is done; and nothing that was returned modified afterwards. This package checks
// them, so a backend author finds out from a test rather than from a server
// that answers E_FAIL.
//
// Usage, from the backend's own package:
//
//	func TestConformance(t *testing.T) {
//	    backendtest.Run(t, func(t *testing.T) backendtest.Fixture {
//	        be := newMyBackend(t)
//	        return backendtest.Fixture{
//	            Backend:      backend.Backend{Status: be, Reader: be},
//	            ReadableItem: backend.ItemRef{ItemName: "Plant.Line1.Temp"},
//	            UnknownItem:  backend.ItemRef{ItemName: "no.such.item"},
//	        }
//	    })
//	}
//
// No call into the backend, Fixture.Cleanup included, is waited for longer
// than 30 seconds, and a Read of several items one second longer for each item
// after the first (79 seconds for 50): the check that made it fails with the
// name of the method. The backend is not judged by that method any further:
// each later check that needs it fails at once with "not checked" and the name
// of the first check. What else is wrong that only those checks would find
// stays hidden until the method returns; the run has failed all the same. A
// backend whose calls rightly take longer than these bounds cannot be tested
// with this version of the suite, in which they are fixed. A call
// that is made with a context that is done has 5 seconds. The goroutine of a
// call that does not return is left behind.
//
// Run skips whatever the fixture does not describe: a backend with no
// Writer, or one that cannot name an unknown item, simply has those checks
// reported as skipped rather than failed.
//
// # How long it waits
//
// A change of a watched item that a Write made has 5 seconds to come as an
// event, or twice the rate that a SamplingRateReviser gives, up to 30 seconds.
// A backend that looks for changes less often says so with that interface.
//
// A run takes a while, which is no sign that it hangs. About eleven checks write
// to WritableItem, and each then takes about a second to see that the item
// keeps the value it is given back; 5 to 6 seconds if its value changes by
// itself. With many calls of Run, one for each writable item, or a slow device,
// the tests can exceed the 10 minutes that go test allows by default: give a
// longer -timeout then.
//
// # What the suite cannot detect
//
// A passing result says that none of the above was seen to be broken, for the
// few items of the fixture and the calls the suite makes. It does not say that
// the backend is right. Read the NOTE lines of go test -v, and among others do
// not rely on the suite for:
//
//   - whether a value is that of the right device, and texts are in the locale
//     that was asked for;
//   - a Write that reports success and writes nothing, stores another value, or
//     ignores a value of the wrong type: a NOTE only, because a command resets
//     itself and a device rounds;
//   - a write whose quality is not good and that changes nothing at all: a
//     NOTE only, nor what a backend does with the value if it refuses to write
//     a quality, or if it stores another value than the one written without
//     saying Clamped;
//   - a missing Timestamp: a NOTE, for ReadableItem only;
//   - whether Read honours MaxAge: nothing about how old a value is, is
//     checked;
//   - the ElementNameFilter and VendorFilter of Browse, which the suite never
//     sends;
//   - anything about other items than those of the fixture, such as a bad
//     quality for a missing value;
//   - the order of results beyond two items, ReadableItem and WritableItem, and
//     not at all if they are the same, or cannot be told apart;
//   - requests of more than 50 items in a Read, or more than a few in the
//     other methods;
//   - an item that takes a value of any type although it should not, in a
//     backend without a PropertyReader, or if it applies a write more than
//     2 seconds late;
//   - which E_ code an unknown item gets in Read, Write and GetProperties;
//   - Browse: a Ref that cannot be read, elements lost only between pages of
//     other sizes than one and two, a level of more than 1000 pages, anything beyond
//     the first page of a level where an item is looked for, and MoreElements
//     without a continuation point, which a backend that does not page may
//     report;
//   - push: of the clock of the events only that the one that brings a written
//     value is not older than what Read said before the Write, which a clock
//     that is behind by less than the time since the item last changed passes,
//     and not that Read is never behind events already sent; a second watch
//     of the same items, and changes the suite does not cause; no change is
//     looked for if WriteValue is the value the item has, or the item's value
//     moves by itself or is gone again, as that of a command that resets itself;
//   - a context that is cancelled while a call is running;
//   - a device that applies writes in another order than they were made: to
//     restore WritableItem the suite relies on the order, and such a device can
//     be left changed without the suite noticing;
//   - what the backend's own goroutines change later in what they returned,
//     and data races: run the tests with -race.
package backendtest

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// Fixture describes one backend under test, plus the few concrete item
// references the suite needs to exercise it. Anything left zero disables
// the checks that need it.
type Fixture struct {
	// Backend is the implementation under test.
	Backend backend.Backend

	// ReadableItem must exist and be readable. Required.
	ReadableItem backend.ItemRef
	// UnknownItem must NOT exist. Optional: without it the suite cannot
	// check that an unknown item is a per-item ResultID rather than a
	// whole-operation error, which is the single most common backend
	// mistake.
	UnknownItem backend.ItemRef
	// WritableItem and WriteValue are used to check Writer. Optional; both
	// are needed together, and the value must be one the item accepts.
	//
	// The suite WRITES to this item, also values of the wrong type. Name an
	// item that is reserved for tests, never a setpoint of a live plant.
	WritableItem backend.ItemRef
	WriteValue   xmlda.Value

	// BrowseRoot is the reference a root-level Browse uses. The zero
	// value (blank ItemName) means "the address space root", which is what
	// the specification defines it as.
	BrowseRoot backend.ItemRef

	// Cleanup, if set, runs after the suite finishes.
	Cleanup func()
}

// Run executes the conformance suite. newFixture is called once per
// subtest, so a backend that cannot be shared across parallel tests can
// build a fresh one each time.
func Run(t *testing.T, newFixture func(t *testing.T) Fixture) {
	t.Helper()
	state := &runState{hung: map[string]string{}}
	for _, tc := range []struct {
		name string
		fn   func(*testing.T, Fixture)
		// own says that the check bounds its calls itself, being about a
		// context that is done.
		own bool
	}{
		{"Validate", testValidate, false},
		{"LocalesAreAccepted", testLocales, false},
		{"StatusIsComplete", testStatus, false},
		{"ReadResultShape", testReadResultShape, false},
		{"ReadUnknownItemIsPerItem", testReadUnknownItemIsPerItem, false},
		{"ResultsFollowTheRequests", testResultsFollowRequests, false},
		{"ReadEmptyRequest", testReadEmptyRequest, false},
		{"ReadValuesAreEncodable", testReadValuesAreEncodable, false},
		{"ReadHonorsContext", testReadHonorsContext, true},
		{"CallsReturnWhenContextIsDone", testCallsReturnWhenContextIsDone(state), true},
		{"ReviseSamplingRates", testReviseSamplingRates, false},
		{"WriteResultShape", testWriteResultShape, false},
		{"WriteQualityAndTimestampAreAtomic", testWriteAtomicity, false},
		{"WriteBadQualityKeepsTheValue", testWriteBadQuality, false},
		{"WriteQualityAndTimestampAlike", testWriteQualifiers, false},
		{"WriteInAnyLocale", testWriteInAnyLocale, false},
		{"WriteUnknownItemIsPerItem", testWriteUnknownItem, false},
		{"WriteKeepsTheItemsType", testWriteKeepsType, false},
		{"BrowseCursorIsValidatedAsInput", testBrowseCursorIsUntrusted, false},
		{"BrowseUnknownLevelIsAnError", testBrowseUnknownLevel, false},
		{"BrowseElementsAreAsAsked", testBrowseElements, false},
		{"BrowseHonorsMaxElementsReturned", testBrowseLimit, false},
		{"GetPropertiesResultShape", testGetPropertiesResultShape, false},
		{"GetPropertiesUnknownItemIsPerItem", testGetPropertiesUnknownItem, false},
		{"GetPropertiesReturnsValues", testGetPropertiesValues, false},
		{"GetPropertiesByName", testGetPropertiesByName, false},
		{"BrowsePropertiesByName", testBrowsePropertiesByName, false},
		{"EngineeringUnitRange", testEURange, false},
		{"PropertyValuesAreUsable", testPropertyValues, false},
		{"ResultsAreNotModifiedLater", testResultsAreNotModified, false},
		{"WatchItemsClosesOnContextDone", testWatchClosesOnDone, false},
		{"WatchEventsStandForThemselves", testWatchEvents, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			g := &guard{t: t, state: state}
			if cleanup := f.Cleanup; cleanup != nil {
				t.Cleanup(func() {
					t.Helper()
					_, _ = within(g, context.Background(), "Fixture.Cleanup", false, func(context.Context) (struct{}, error) {
						cleanup()
						return struct{}{}, nil
					})
				})
			}
			guarded := f
			guarded.Backend = g.backend(f.Backend)
			// What the check writes to is read before its first Write, and put
			// back after it: registered after Fixture.Cleanup, so run before.
			var restore func([]backend.WriteRequestItem)
			remember := func() {
				if restore == nil {
					restore = func([]backend.WriteRequestItem) {} // for the Writes of restoreAfter's own
					restore = restoreAfter(t, guarded)
				}
			}
			g.wrote = remember
			state.acceptedRaw = nil
			t.Cleanup(func() {
				t.Helper()
				if restore != nil {
					g.restoring = true
					restore(slices.Concat(g.accepted, state.acceptedRaw))
				}
			})
			// The one check that writes past the guard.
			if tc.name == "CallsReturnWhenContextIsDone" {
				remember()
			}
			if !tc.own {
				f = guarded
			}
			tc.fn(t, f)
		})
	}
	if len(state.abandoned) > 0 {
		t.Errorf("WARNING: a Write did not return, and the suite cannot know what became of it. It may have changed, "+
			"or may still change: %s. Check the item, and set it back by hand.", strings.Join(state.abandoned, "; "))
	}
}

func testValidate(t *testing.T, f Fixture) {
	if err := f.Backend.Validate(); err != nil {
		t.Fatalf("Backend.Validate: %v — Status and Reader are both required", err)
	}
}

// checkCode checks the form of a result code (§3.1.9, p.38): "Vendors may
// choose to create their own custom result codes, but these must be qualified
// with a vendor-specific namespace", and "critical errors are prefixed with
// 'E_' and none critical errors are prefixed with 'S_'". The server acts on
// the prefix: it sends no value with an E_ code.
func checkCode(t *testing.T, what string, code xmlda.ErrorCode) {
	t.Helper()
	switch {
	case code.IsZero():
	case !code.IsError() && !code.IsSuccess():
		t.Errorf("%s is %q; a result code begins with E_ or S_", what, code.Local)
	case code.Space == "":
		t.Errorf("%s is %s without a namespace; a vendor's own code needs the vendor's, and the "+
			"standard ones are variables of package xmlda", what, code.Local)
	case code.Space == xmlda.Namespace && xmlda.StandardErrorText(code) == "":
		t.Errorf("%s is %s in the OPC XML-DA namespace, which defines no such code; a vendor's own "+
			"code needs the vendor's namespace", what, code.Local)
	}
}

// checkFailure checks the code of a whole-operation error.
func checkFailure(t *testing.T, what string, err error) {
	t.Helper()
	var be *backend.Error
	if !errors.As(err, &be) {
		return
	}
	checkCode(t, what+"'s backend.Error.Code", be.Code)
	if !be.Code.IsError() {
		t.Errorf("%s returned a backend.Error with the code %q. An error needs an E_ code; the client "+
			"gets E_FAIL instead.", what, be.Code.Local)
	}
}

// testLocales checks that the backend works in every locale it lists. A
// client is told that this locale was used, so what the server is and what an
// item is must not depend on it.
//
// Whether the backend follows the locale is not checked, because a backend may
// have nothing that depends on it: only what differs between two locales would
// show that. If nothing does, the log says so.
func testLocales(t *testing.T, f Fixture) {
	ctx := context.Background()
	st, err := f.Backend.Status.GetStatus(ctx)
	if err != nil {
		t.Fatalf("GetStatus without a locale: %v — the server asks like that on its own account", err)
	}
	if len(st.SupportedLocaleIDs) == 0 {
		t.Error("SupportedLocaleIDs is empty. It takes at least one, the first of which is the default.")
	}
	item := []backend.ReadRequestItem{{Ref: f.ReadableItem}}
	plain, err := f.Backend.Reader.Read(ctx, item)
	if err != nil || len(plain) != 1 {
		return // the other checks are about that
	}
	if len(st.SupportedLocaleIDs) > 1 && !localeMatters(ctx, f, st.SupportedLocaleIDs) {
		t.Logf("NOTE: the backend lists the locales %q, but VendorInfo, StatusInfo, and the value and the properties "+
			"of Fixture.ReadableItem are the same in each. If any of its texts is translated, it does not look at "+
			"backend.LocaleFromContext.", st.SupportedLocaleIDs)
	}
	for _, id := range st.SupportedLocaleIDs {
		ctx := backend.ContextWithLocale(ctx, id)
		got, err := f.Backend.Status.GetStatus(ctx)
		if err != nil {
			t.Errorf("GetStatus in the locale %q, which is a supported one: %v", id, err)
		} else if !slices.Equal(got.SupportedLocaleIDs, st.SupportedLocaleIDs) || !got.StartTime.Equal(st.StartTime) {
			t.Errorf("GetStatus in the locale %q reports other locales or another StartTime (%q, %v) than without one (%q, %v). "+
				"Only VendorInfo and StatusInfo depend on the locale.", id, got.SupportedLocaleIDs, got.StartTime, st.SupportedLocaleIDs, st.StartTime)
		}
		if res, err := f.Backend.Reader.Read(ctx, item); err != nil {
			t.Errorf("Read in the locale %q, which is a supported one: %v", id, err)
		} else if len(res) == 1 && res[0].ResultID.IsError() != plain[0].ResultID.IsError() {
			t.Errorf("Read in the locale %q reports %v for an item that reports %v without a locale", id, res[0].ResultID, plain[0].ResultID)
		}
	}
}

// localeMatters reports whether any of the texts it looks at differ between
// the locales ids.
func localeMatters(ctx context.Context, f Fixture, ids []string) bool {
	texts := func(id string) []string {
		ctx := backend.ContextWithLocale(ctx, id)
		var out []string
		add := func(v xmlda.Value) {
			if s, err := v.StringValue(); err == nil {
				out = append(out, s)
			}
		}
		if st, err := f.Backend.Status.GetStatus(ctx); err == nil {
			out = append(out, st.VendorInfo, st.StatusInfo)
		}
		if res, err := f.Backend.Reader.Read(ctx, []backend.ReadRequestItem{{Ref: f.ReadableItem}}); err == nil && len(res) == 1 {
			add(res[0].Value.Value)
		}
		if f.Backend.Properties != nil {
			res, err := f.Backend.Properties.GetProperties(ctx, []backend.PropertyRequest{{Ref: f.ReadableItem, All: true, IncludeValues: true}})
			if err == nil && len(res) == 1 {
				for _, p := range res[0].Value {
					out = append(out, p.Description)
					add(p.Value)
				}
			}
		}
		return out
	}
	first := texts(ids[0])
	return slices.ContainsFunc(ids[1:], func(id string) bool { return !slices.Equal(texts(id), first) })
}

// testReadResultShape checks the contract every per-item method shares:
// one Result per requested item, in the same order. The server does not
// reorder or re-pair them, so a backend that returns a different number
// silently mislabels every item after the discrepancy.
func testReadResultShape(t *testing.T, f Fixture) {
	// Many, as a subscription asks for them: a backend that answers only so
	// many must be noticed.
	items := make([]backend.ReadRequestItem, 50)
	for i := range items {
		items[i].Ref = f.ReadableItem
	}
	items[1].MaxAge = time.Second
	got, err := f.Backend.Reader.Read(context.Background(), items)
	if err != nil {
		t.Fatalf("Read of %d readable items returned a whole-operation error: %v", len(items), err)
	}
	if len(got) != len(items) {
		t.Fatalf("Read returned %d results for %d items; the server pairs them by index, "+
			"so a shorter or longer slice mislabels every item after the discrepancy", len(got), len(items))
	}
	for i, r := range got {
		checkCode(t, "Read's ResultID", r.ResultID)
		if r.ResultID.IsError() {
			t.Errorf("result %d for a readable item reports %v", i, r.ResultID)
		}
	}
}

// testReadUnknownItemIsPerItem checks the separation docs/architecture/
// decisions/013-backend-error-mapping.md defines: an unknown item is that
// item's ResultID, never a whole-operation error, because the latter
// discards every other item in the request.
func testReadUnknownItemIsPerItem(t *testing.T, f Fixture) {
	if f.UnknownItem == (backend.ItemRef{}) {
		t.Skip("Fixture.UnknownItem not set")
	}
	items := []backend.ReadRequestItem{{Ref: f.ReadableItem}, {Ref: f.UnknownItem}}
	got, err := f.Backend.Reader.Read(context.Background(), items)
	if err != nil {
		t.Fatalf("Read returned a whole-operation error because one item was unknown: %v\n"+
			"That discards the other items' data. Report it as that item's Result.ResultID "+
			"(E_UNKNOWNITEMNAME) and return a nil error.", err)
	}
	if len(got) != 2 {
		t.Fatalf("Read returned %d results for 2 items", len(got))
	}
	checkCode(t, "Read's ResultID for the unknown item", got[1].ResultID)
	if !got[1].ResultID.IsError() {
		t.Errorf("the unknown item reports ResultID %v, want an E_ code (E_UNKNOWNITEMNAME)", got[1].ResultID)
	}
	if got[0].ResultID.IsError() {
		t.Errorf("the readable item was damaged by the unknown one next to it: %v", got[0].ResultID)
	}
	// The other way round: the server pairs results and items by index.
	slices.Reverse(items)
	got, err = f.Backend.Reader.Read(context.Background(), items)
	if err != nil || len(got) != 2 {
		t.Fatalf("Read with the unknown item first returned %d results for 2 items and the error %v", len(got), err)
	}
	if !got[0].ResultID.IsError() || got[1].ResultID.IsError() {
		t.Errorf("Read of an unknown item and a readable one reports %v and %v; results are in the order of the items",
			got[0].ResultID, got[1].ResultID)
	}
}

func testReadEmptyRequest(t *testing.T, f Fixture) {
	got, err := f.Backend.Reader.Read(context.Background(), nil)
	if err != nil {
		t.Fatalf("Read of an empty item list returned an error: %v — the contract is one result per "+
			"item, so no items must yield an empty result", err)
	}
	if len(got) != 0 {
		t.Errorf("Read of an empty item list returned %d results, want 0", len(got))
	}
}

// testReadValuesAreEncodable is the check that would have caught the
// single most damaging backend mistake: an ItemSample whose Value was
// never constructed. Such a Value has no declared type, so the server
// cannot put it on the wire — and because a response is encoded as one
// document, one such item used to cost the entire operation.
func testReadValuesAreEncodable(t *testing.T, f Fixture) {
	got, err := f.Backend.Reader.Read(context.Background(), []backend.ReadRequestItem{{Ref: f.ReadableItem}})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("Read returned %d results for 1 item", len(got))
	}
	r := got[0]
	if r.ResultID.IsError() {
		t.Skipf("the readable item reports %v; nothing to check", r.ResultID)
	}
	if !r.Value.Value.IsValid() {
		t.Fatalf("the sample's Value has no declared type — it was never constructed.\n" +
			"Use one of xmlda's constructors (NewFloat64, NewInt32, ...) for a real value, and " +
			"xmlda.NewNil(theItemsDeclaredType) for \"Bad quality, no last-known value\". " +
			"A zero xmlda.Value cannot be encoded.")
	}
	checkSample(t, "Fixture.ReadableItem", r.Value)
	if r.Value.Quality.IsGood() && r.Value.Timestamp.IsZero() {
		t.Log("NOTE: Fixture.ReadableItem has no Timestamp; set it to when the value was taken (backend.ItemSample)")
	}
	if f.WritableItem != (backend.ItemRef{}) && f.WritableItem != f.ReadableItem {
		if s, ok := readOne(f, f.WritableItem); ok {
			checkSample(t, "Fixture.WritableItem", s)
		}
	}
}

// testReadHonorsContext checks that a backend notices a cancelled
// context. The server bounds every call with Config.BackendTimeout, so a
// backend that never checks ctx does not hang the server any more — but it
// does keep a goroutine and whatever it holds (a connection, a
// transaction) alive with nobody waiting for the result.
func testReadHonorsContext(t *testing.T, f Fixture) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var err error
	if !callReturns(t, "Read", func() {
		_, err = f.Backend.Reader.Read(ctx, []backend.ReadRequestItem{{Ref: f.ReadableItem}})
	}) {
		return
	}
	if err == nil {
		t.Log("NOTE: Read with an already-cancelled context returned successfully. That is " +
			"allowed — the server bounds the call itself — but a backend that checks ctx frees " +
			"its connection or transaction when the client has already gone.")
		return
	}
	if !errors.Is(err, context.Canceled) {
		t.Logf("NOTE: Read with a cancelled context failed with %v rather than context.Canceled; "+
			"backend.ErrorCodeFor maps context.DeadlineExceeded to E_TIMEDOUT and everything "+
			"else to E_FAIL", err)
	}
}

// testReviseSamplingRates checks that there is a rate for each request, and
// that 0 is understood: as the request for the fastest rate the item has, and
// not as a missing one. So no other request may get a faster one, and a
// backend that knows what is too fast knows what is fastest.
func testReviseSamplingRates(t *testing.T, f Fixture) {
	reviser, ok := f.Backend.Reader.(backend.SamplingRateReviser)
	if !ok {
		t.Skip("Reader does not implement SamplingRateReviser")
	}
	const short = time.Millisecond
	reqs := []backend.RateRequest{
		{Ref: f.ReadableItem},
		{Ref: f.ReadableItem, RequestedSamplingRate: short},
		{Ref: f.ReadableItem, RequestedSamplingRate: time.Minute},
		{Ref: f.ReadableItem, RequestedSamplingRate: time.Second, Default: true},
	}
	got, err := reviser.ReviseSamplingRates(context.Background(), reqs)
	if err != nil {
		t.Fatalf("ReviseSamplingRates: %v — every item keeps its requested rate then", err)
	}
	if len(got) != len(reqs) {
		t.Fatalf("ReviseSamplingRates returned %d rates for %d requests; the server ignores all of them then", len(got), len(reqs))
	}
	fastest, forShort := got[0], got[1]
	switch {
	case fastest <= 0 && forShort > short:
		t.Errorf("a request for %v is revised to %v, but there is no opinion on one for 0. That asks for the fastest "+
			"practical rate, so it is the same question; return the item's shortest interval.", short, forShort)
	case fastest > 0 && forShort <= 0:
		t.Errorf("a request for 0, the fastest practical rate, gets %v, but there is no opinion on one for %v, which "+
			"would be faster", fastest, short)
	case fastest > max(forShort, short) && forShort > 0:
		t.Errorf("a request for 0, the fastest practical rate, gets %v, and one for %v gets %v, which is faster", fastest, short, forShort)
	}
}

func testWriteResultShape(t *testing.T, f Fixture) {
	if f.Backend.Writer == nil {
		t.Skip("Backend has no Writer")
	}
	if f.WritableItem == (backend.ItemRef{}) || !f.WriteValue.IsValid() {
		t.Skip("Fixture.WritableItem/WriteValue not set")
	}
	items := []backend.WriteRequestItem{
		{Ref: f.WritableItem, Value: f.WriteValue},
		{Ref: f.WritableItem, Value: f.WriteValue},
	}
	got, err := f.Backend.Writer.Write(context.Background(), items)
	if err != nil {
		t.Fatalf("Write of %d writable items returned a whole-operation error: %v", len(items), err)
	}
	if len(got) != len(items) {
		t.Fatalf("Write returned %d results for %d items", len(got), len(items))
	}
	for _, r := range got {
		checkCode(t, "Write's ResultID", r.ResultID)
		checkOutcome(t, r)
	}
	// Not a failure: a command resets itself, a device may round.
	if r := got[len(got)-1]; usable(r.ResultID) && !r.Value.Clamped {
		var last backend.ItemSample
		var readable bool
		written := func() bool {
			if last, readable = readOne(f, f.WritableItem); !readable {
				return false
			}
			want, err := f.WriteValue.ConvertTo(last.Value.Type())
			if err != nil {
				want = f.WriteValue // an array converts to nothing
			}
			return last.Value.Equal(want)
		}
		for end := time.Now().Add(applyWait); !written() && readable && time.Now().Before(end); {
			time.Sleep(applyWait / 100)
		}
		if readable && !last.Value.IsNil() && !written() {
			t.Logf("NOTE: after a successful Write of %s, Fixture.WritableItem does not have the value written but %s. "+
				"That is right for a command that resets itself or a device that rounds; otherwise the client is "+
				"told of a write that did not happen.", show(f.WriteValue), show(last.Value))
		}
	}
}

// testWriteAtomicity checks REQ-WRITE-003: a backend that cannot apply
// Value, Quality and Timestamp together must reject the whole item with
// xmlda.ErrNotSupported rather than applying part of it. Partial
// application is invisible to the client and to the server alike.
func testWriteAtomicity(t *testing.T, f Fixture) {
	if f.Backend.Writer == nil {
		t.Skip("Backend has no Writer")
	}
	if f.WritableItem == (backend.ItemRef{}) || !f.WriteValue.IsValid() {
		t.Skip("Fixture.WritableItem/WriteValue not set")
	}
	before, readable := readOne(f, f.WritableItem)
	// Good, so that the value is to be written too (see testWriteBadQuality),
	// and not the quality a backend gives by itself.
	q := xmlda.NewQuality(xmlda.QualityGoodLocalOverride, xmlda.LimitNone, 0)
	// An hour ago, to tell it from a time of the backend's own.
	ts := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	got, err := f.Backend.Writer.Write(context.Background(), []backend.WriteRequestItem{
		{Ref: f.WritableItem, Value: f.WriteValue, Quality: &q, Timestamp: &ts},
	})
	if err != nil {
		t.Fatalf("Write with Quality+Timestamp returned a whole-operation error: %v — "+
			"a backend that cannot apply them rejects the ITEM with xmlda.ErrNotSupported", err)
	}
	if len(got) != 1 {
		t.Fatalf("Write returned %d results for 1 item", len(got))
	}
	checkCode(t, "Write's ResultID", got[0].ResultID)
	if got[0].ResultID.IsError() && got[0].ResultID != xmlda.ErrNotSupported {
		t.Logf("NOTE: Write with Quality+Timestamp reports %v. If the backend cannot apply all "+
			"three atomically, xmlda.ErrNotSupported is the code REQ-WRITE-003 asks for.", got[0].ResultID)
	}
	if !readable {
		t.Log("NOTE: Fixture.WritableItem cannot be read, so what was applied cannot be checked")
		return
	}
	// What the item has now of what was written.
	applied := func() (value, quality, timestamp, ok bool) {
		now, ok := readOne(f, f.WritableItem)
		if !ok {
			return false, false, false, false
		}
		want, err := f.WriteValue.ConvertTo(now.Value.Type())
		if err != nil {
			want = f.WriteValue
		}
		return now.Value.Equal(want), now.Quality.QualityField() == q.QualityField(),
			now.Timestamp.Sub(ts).Abs() < time.Second, true
	}
	value, quality, timestamp, ok := applied()
	changesAgain := func() bool {
		now, ok := readOne(f, f.WritableItem)
		return ok && movesByItself(t, f, f.WritableItem, now.Value, "that a refused write leaves it as it was")
	}
	if got[0].ResultID.IsError() {
		had, err := f.WriteValue.ConvertTo(before.Value.Type())
		if err != nil {
			had = f.WriteValue
		}
		if ok && value && !before.Value.Equal(had) && !changesAgain() {
			t.Errorf("Write with Quality+Timestamp reports %v, but the value was written; an item that is refused "+
				"is left as it was (REQ-WRITE-003)", got[0].ResultID)
		}
		return
	}
	// A device may take a moment.
	for end := time.Now().Add(applyWait); ok && !(quality && timestamp) && time.Now().Before(end); {
		time.Sleep(applyWait / 100)
		value, quality, timestamp, ok = applied()
	}
	// Only with the value written is it known that the write was not just
	// ignored or changed, which is another matter.
	if ok && (value || got[0].Value.Clamped) && !(quality && timestamp) {
		t.Errorf("Write with Quality+Timestamp succeeded and the value was written, but the quality was applied: %v, "+
			"the timestamp: %v. Apply all three, or refuse the item with xmlda.ErrNotSupported (REQ-WRITE-003).",
			quality, timestamp)
	}
}

// testWriteInAnyLocale checks that a client whose locale the backend does not
// know can still write what does not depend on one. "A server will return
// E_BADTYPE errors ... if it does not support the locale specified" (§3.4.1,
// p.53) is about "a floating-point value as a string formatted with the
// client's default locale". Whether the backend reads such a string by the
// right rules is not checked: the suite cannot know what it is to give.
func testWriteInAnyLocale(t *testing.T, f Fixture) {
	if f.Backend.Writer == nil {
		t.Skip("Backend has no Writer")
	}
	if f.WritableItem == (backend.ItemRef{}) || !f.WriteValue.IsValid() {
		t.Skip("Fixture.WritableItem/WriteValue not set")
	}
	st, err := f.Backend.Status.GetStatus(context.Background())
	if err != nil {
		t.Fatalf("GetStatus: %v", err)
	}
	// As the server does it for a locale that no backend has.
	const unknown = "x-none"
	ctx := backend.ContextWithRequestedLocale(context.Background(), unknown)
	if len(st.SupportedLocaleIDs) > 0 {
		ctx = backend.ContextWithLocale(ctx, st.SupportedLocaleIDs[0])
	}
	got, err := f.Backend.Writer.Write(ctx, []backend.WriteRequestItem{{Ref: f.WritableItem, Value: f.WriteValue}})
	switch {
	case err != nil:
		t.Errorf("Write for a client that requested the locale %q returned a whole-operation error: %v. "+
			"A string that cannot be read is that item's xmlda.ErrBadType.", unknown, err)
	case len(got) != 1:
		t.Errorf("Write returned %d results for 1 item", len(got))
	case got[0].ResultID.IsError() && f.WriteValue.Type() != xmlda.TypeString:
		t.Errorf("Write of a value that is no string gives %v for a client that requested the locale %q. "+
			"Only strings depend on the locale.", got[0].ResultID, unknown)
	}
}

// testBrowseCursorIsUntrusted checks the warning on
// backend.BrowseRequest.ContinuationPoint: the framework authenticates the
// token, which proves the server issued it — not that it is still
// meaningful. A backend must range-check and existence-check it like any
// other client-supplied value, and say so if it cannot use it
// (E_INVALIDCONTINUATIONPOINT, §3.8.2 p.74): an empty page tells the client
// that it has seen everything, and the first page sends it round in circles.
//
// A backend that returns no cursor for a page of one element is taken not to
// page. It never gets a cursor, so what it does with one does not matter.
func testBrowseCursorIsUntrusted(t *testing.T, f Fixture) {
	if f.Backend.Browser == nil {
		t.Skip("Backend has no Browser")
	}
	first, err := f.Backend.Browser.Browse(context.Background(), backend.BrowseRequest{
		Ref: f.BrowseRoot, MaxElementsReturned: 1, Filter: xmlda.BrowseFilterAll})
	if err != nil {
		t.Fatalf("Browse of Fixture.BrowseRoot: %v", err)
	}
	pages := first.ContinuationPoint != ""
	for _, cursor := range []string{"../../etc/passwd", "999999999999999999", "\x00\xff", "not a cursor"} {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("Browse panicked on continuation point %q: %v\n"+
						"A cursor is untrusted input: the MAC proves this server issued it, not that "+
						"the address space it pointed into still looks the same.", cursor, r)
				}
			}()
			_, err := f.Backend.Browser.Browse(context.Background(), backend.BrowseRequest{
				Ref:               f.BrowseRoot,
				ContinuationPoint: cursor,
				Filter:            xmlda.BrowseFilterAll,
			})
			if code := backend.ErrorCodeFor(err); pages && (err == nil || code != xmlda.ErrInvalidContinuationPoint) {
				t.Errorf("Browse with the continuation point %q, which the backend never issued, returned the error %v; "+
					"want a backend.Error with xmlda.ErrInvalidContinuationPoint", cursor, err)
			}
		}()
	}
}

// testBrowseUnknownLevel checks that a level that does not exist is told from
// one that is empty: §3.8.2 (p.73) has only a valid one succeed.
func testBrowseUnknownLevel(t *testing.T, f Fixture) {
	if f.Backend.Browser == nil {
		t.Skip("Backend has no Browser")
	}
	if f.UnknownItem == (backend.ItemRef{}) {
		t.Skip("Fixture.UnknownItem not set")
	}
	_, err := f.Backend.Browser.Browse(context.Background(), backend.BrowseRequest{Ref: f.UnknownItem, Filter: xmlda.BrowseFilterAll})
	if err == nil {
		t.Fatal("Browse of a level that does not exist succeeded. The client takes that for a level without " +
			"children; return a backend.Error with xmlda.ErrUnknownItemName.")
	}
	checkFailure(t, "Browse", err)
	switch code := backend.ErrorCodeFor(err); code {
	case xmlda.ErrUnknownItemName, xmlda.ErrUnknownItemPath, xmlda.ErrInvalidItemName, xmlda.ErrInvalidItemPath:
	default:
		t.Errorf("Browse of a level that does not exist fails with %s (%v); the client has to get the code that "+
			"says so, for example a backend.Error with xmlda.ErrUnknownItemName", code.Local, err)
	}
}

func testGetPropertiesResultShape(t *testing.T, f Fixture) {
	if f.Backend.Properties == nil {
		t.Skip("Backend has no PropertyReader")
	}
	reqs := []backend.PropertyRequest{
		{Ref: f.ReadableItem, All: true, IncludeValues: true},
		{Ref: f.ReadableItem, All: true},
	}
	got, err := f.Backend.Properties.GetProperties(context.Background(), reqs)
	if err != nil {
		t.Fatalf("GetProperties returned a whole-operation error: %v", err)
	}
	if len(got) != len(reqs) {
		t.Fatalf("GetProperties returned %d results for %d requests", len(got), len(reqs))
	}
	for i, r := range got {
		checkCode(t, "GetProperties' ResultID", r.ResultID)
		for j, p := range r.Value {
			checkCode(t, "a property's ResultID", p.ResultID)
			switch name := p.QName(); {
			case name.Local == "":
				t.Errorf("result %d property %d has neither the ID of a standard property (it is %d) nor a Name; "+
					"the wire format needs one to build the required Name attribute", i, j, p.ID)
			case name.Space == "":
				t.Errorf("result %d property %d is a vendor property (%q) with no Namespace. "+
					"§3.1.10 requires a vendor-specific namespace; without one the server cannot "+
					"emit a qualified name for it.", i, j, p.Name)
			case name.Space == xmlda.Namespace && !isStandardProperty(name):
				t.Errorf("result %d property %d has the name %q in the OPC XML-DA namespace, which defines no such "+
					"property; one of the vendor's own needs the vendor's namespace", i, j, p.Name)
			}
		}
	}
}

// testGetPropertiesValues checks that IncludeValues has an effect.
func testGetPropertiesValues(t *testing.T, f Fixture) {
	if f.Backend.Properties == nil {
		t.Skip("Backend has no PropertyReader")
	}
	got, err := f.Backend.Properties.GetProperties(context.Background(),
		[]backend.PropertyRequest{{Ref: f.ReadableItem, All: true, IncludeValues: true}})
	if err != nil {
		t.Fatalf("GetProperties returned a whole-operation error: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("GetProperties returned %d results for 1 request", len(got))
	}
	checkValuesReturned(t, "GetProperties", got[0].Value)
}

// checkValuesReturned checks that a backend returns values if asked for them.
// props are the properties of an item, with values. A single one may have none
// at present; if that is so for all, it is the request that was not read.
func checkValuesReturned(t *testing.T, what string, props []backend.Property) {
	t.Helper()
	without := 0
	for _, p := range props {
		if p.ResultID.IsError() || p.Value.IsValid() {
			return
		}
		without++
	}
	if without > 0 {
		t.Errorf("%s was asked for values, too, and returned none for any of the %d properties; a property that "+
			"has none needs an E_ code or xmlda.NewNil", what, without)
	}
}

// testGetPropertiesUnknownItem is testReadUnknownItemIsPerItem for
// GetProperties. The client must be able to tell an item that does not exist
// (E_UNKNOWNITEMNAME, §3.9.2, p.79) from one without properties.
func testGetPropertiesUnknownItem(t *testing.T, f Fixture) {
	if f.Backend.Properties == nil {
		t.Skip("Backend has no PropertyReader")
	}
	if f.UnknownItem == (backend.ItemRef{}) {
		t.Skip("Fixture.UnknownItem not set")
	}
	got, err := f.Backend.Properties.GetProperties(context.Background(),
		[]backend.PropertyRequest{{Ref: f.ReadableItem, All: true}, {Ref: f.UnknownItem, All: true}})
	if err != nil {
		t.Fatalf("GetProperties returned a whole-operation error because one item was unknown: %v\n"+
			"That discards the other items' properties. Report it as that item's Result.ResultID.", err)
	}
	if len(got) != 2 {
		t.Fatalf("GetProperties returned %d results for 2 requests", len(got))
	}
	if got[0].ResultID.IsError() {
		t.Errorf("the readable item reports %v next to an unknown one", got[0].ResultID)
	}
	checkCode(t, "GetProperties' ResultID", got[1].ResultID)
	if !got[1].ResultID.IsError() {
		t.Errorf("the unknown item is reported as a success with %d properties; its Result.ResultID has to be an "+
			"E_ code such as xmlda.ErrUnknownItemName", len(got[1].Value))
		return
	}
	got, err = f.Backend.Properties.GetProperties(context.Background(),
		[]backend.PropertyRequest{{Ref: f.UnknownItem, All: true}, {Ref: f.ReadableItem, All: true}})
	if err != nil || len(got) != 2 {
		t.Fatalf("GetProperties with the unknown item first returned %d results for 2 requests and the error %v", len(got), err)
	}
	if !got[0].ResultID.IsError() || got[1].ResultID.IsError() {
		t.Errorf("GetProperties of an unknown item and a readable one reports %v and %v; results are in the order "+
			"of the requests", got[0].ResultID, got[1].ResultID)
	}
}

// testWatchClosesOnDone checks ChangeNotifier's exit contract: the backend
// closes the channel when its context is done. The subscription engine
// selects on the context too, so a backend that never closes does not hang
// the server — but it does leak whatever the watch holds.
func testWatchClosesOnDone(t *testing.T, f Fixture) {
	cn, ok := f.Backend.Reader.(backend.ChangeNotifier)
	if !ok {
		t.Skip("Reader does not implement ChangeNotifier")
	}
	ctx, cancel := context.WithCancel(context.Background())
	ch, err := cn.WatchItems(ctx, []backend.WatchRequest{{Ref: f.ReadableItem, RequestedSamplingRate: time.Second}})
	if err != nil {
		cancel()
		t.Fatalf("WatchItems: %v", err)
	}
	if ch == nil {
		cancel()
		t.Fatal("WatchItems returned a nil channel and a nil error; the subscription would have " +
			"no update source at all. Return an error instead.")
	}
	cancel()

	deadline := time.After(2 * time.Second)
	for {
		select {
		case _, open := <-ch:
			if !open {
				return // closed, as the contract requires
			}
		case <-deadline:
			t.Error("WatchItems' channel was not closed within 2s of its context being cancelled. " +
				"backend.ChangeNotifier requires the backend to close it when ctx is done.")
			return
		}
	}
}

// testWatchEvents checks the events a backend sends of its own accord, or
// because WritableItem is written: each is about a watched item and says what
// its state is, either with a value or with an E_ code or an Err. And what the
// write changed must come as an event with the new value: the server does not
// poll a watched item.
func testWatchEvents(t *testing.T, f Fixture) {
	cn, ok := f.Backend.Reader.(backend.ChangeNotifier)
	if !ok {
		t.Skip("Reader does not implement ChangeNotifier")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	const rate = 100 * time.Millisecond
	watched := []backend.WatchRequest{{Ref: f.ReadableItem, RequestedSamplingRate: rate}}
	write := f.Backend.Writer != nil && f.WritableItem != (backend.ItemRef{}) && f.WriteValue.IsValid()
	if write && f.WritableItem != f.ReadableItem {
		watched = append(watched, backend.WatchRequest{Ref: f.WritableItem, RequestedSamplingRate: rate})
	}
	wait, revised := watchEventWait, false
	if r, ok := f.Backend.Reader.(backend.SamplingRateReviser); ok && write {
		got, err := r.ReviseSamplingRates(ctx, []backend.RateRequest{{Ref: f.WritableItem, RequestedSamplingRate: rate}})
		if err == nil && len(got) == 1 {
			wait, revised = max(wait, min(2*got[0], 30*time.Second)), got[0] > 0
		}
	}
	var before backend.ItemSample
	var readable bool
	if write {
		before, readable = readOne(f, f.WritableItem)
	}
	ch, err := cn.WatchItems(ctx, watched)
	if err != nil {
		t.Fatalf("WatchItems: %v", err)
	}
	// changed says that there must be an event for WritableItem with the value
	// now.
	changed := false
	var now xmlda.Value
	if write {
		got, err := f.Backend.Writer.Write(ctx, []backend.WriteRequestItem{{Ref: f.WritableItem, Value: f.WriteValue}})
		if err != nil {
			t.Fatalf("Write: %v", err)
		}
		if after, ok := readOne(f, f.WritableItem); ok && readable && len(got) == 1 && usable(got[0].ResultID) {
			changed, now = !after.Value.Equal(before.Value), after.Value
			if !changed {
				want, err := f.WriteValue.ConvertTo(before.Value.Type())
				if err != nil {
					want = f.WriteValue
				}
				why := "the write has not arrived yet, as with a device that applies a write late, or it changed nothing"
				if want.Equal(before.Value) {
					why = "that is the value written; choose another Fixture.WriteValue"
				}
				t.Logf("NOTE: after the Write, Fixture.WritableItem has the value it had before, so it cannot be "+
					"checked that a change is sent: %s", why)
			}
		}
	}
	if changed && !revised {
		wait = max(wait, unrevisedWait)
	}
	events, others, draining := 0, 0, false
	deadline := time.After(wait)
	for {
		select {
		case ev, open := <-ch:
			if !open {
				t.Fatal("WatchItems' channel was closed although its context is not done; the subscription would " +
					"be polled from then on")
			}
			checkEvent(t, ev, watched)
			events++
			if changed && ev.Ref == f.WritableItem && ev.Err == nil && usable(ev.ResultID) {
				if ev.Sample.Value.Equal(now) {
					changed = false
					checkEventClock(t, before.Timestamp, ev.Sample.Timestamp)
				} else {
					others++
				}
			}
			if !changed {
				// Look at what follows for a moment, then stop: there
				// may be no end to it.
				if !draining {
					draining, deadline = true, time.After(watchDrain)
				}
				if events >= 100 {
					return
				}
			}
		case <-deadline:
			switch {
			case changed:
				// A value that moves by itself need not be in any event.
				if later, ok := readOne(f, f.WritableItem); ok && !later.Value.Equal(now) {
					t.Log("NOTE: Fixture.WritableItem changes by itself, so it cannot be checked that what is written is sent")
					return
				}
				t.Errorf("Fixture.WritableItem was written and has another value now, but no event with that value came "+
					"within %v (%d events for the item with another one). The server does not poll an item that is "+
					"watched, so clients would keep the old value. A backend that looks for changes less often than that says "+
					"so with a SamplingRateReviser.", wait, others)
			case events == 0:
				t.Skipf("no event within %v; nothing to check", wait)
			}
			return
		}
	}
}

// checkEventClock checks the timestamp of the event that has brought what was
// written against that of the Read made before the Write: with events and Read
// stamped by one clock, the event is not the older one. The server drops events
// that are older than what a client already has (backend.ChangeEvent).
//
// It does not find every clock that is behind. A Read that stamps a value with
// the time of its change returns, before the Write, the time of the change
// before, so that events that lag by less than the time since then pass: for an
// item that last changed long ago, by almost that much. Nor does it look for a
// Read that is behind events already sent.
func checkEventClock(t *testing.T, read, event time.Time) {
	t.Helper()
	dated := func(ts time.Time) bool { return ts.UTC().Year() > 1 }
	if dated(read) && dated(event) && event.Before(read) {
		t.Errorf("the event with the value written to Fixture.WritableItem has the Timestamp %s, which is %v before that "+
			"of the Read made before the Write (%s). Read and the events of an item must take their timestamps from the "+
			"same clock, with the same resolution: the server drops events that are older than what a client already has (backend.ChangeEvent).",
			event.Format(time.RFC3339Nano), read.Sub(event), read.Format(time.RFC3339Nano))
	}
}

func checkEvent(t *testing.T, ev backend.ChangeEvent, watched []backend.WatchRequest) {
	t.Helper()
	if !slices.ContainsFunc(watched, func(w backend.WatchRequest) bool { return w.Ref == ev.Ref }) {
		t.Errorf("the event is about %+v, which is not watched; Ref must be the one of the WatchRequest", ev.Ref)
	}
	checkCode(t, "ChangeEvent.ResultID", ev.ResultID)
	if ev.Err != nil {
		checkFailure(t, "ChangeEvent.Err", ev.Err)
		if ev.ResultID.IsSuccess() {
			t.Errorf("the event has an Err and the success code %s; the client gets it as a failure", ev.ResultID.Local)
		}
		return
	}
	if ev.ResultID.IsError() {
		return
	}
	if !ev.Sample.Value.IsValid() {
		t.Error("the event has neither an error nor a value that was constructed. An S_ code comes with a value " +
			"too; use an E_ code if there is none, or xmlda.NewNil and a bad quality.")
		return
	}
	checkSample(t, "the event", ev.Sample)
}

func isStandardProperty(name xmlda.QName) bool {
	for id := xmlda.PropDataType; id <= xmlda.PropTimeZone; id++ {
		if xmlda.StandardPropertyName(id) == name {
			return true
		}
	}
	return false
}

// noSuchProperty is a name no backend has.
var noSuchProperty = xmlda.QName{Space: "urn:gopcxmlda-server:backendtest", Local: "noSuchProperty"}

// propertyNames are the names of props, without those that have no property of
// that name.
func propertyNames(props []backend.Property) []xmlda.QName {
	var names []xmlda.QName
	for _, p := range props {
		if p.ResultID != xmlda.ErrInvalidPID {
			names = append(names, p.QName())
		}
	}
	return names
}

// checkNamed checks that got is what asked was for, given what the item has.
func checkNamed(t *testing.T, what string, got []backend.Property, asked, has []xmlda.QName) {
	t.Helper()
	names := propertyNames(got)
	for _, p := range got {
		if !slices.Contains(asked, p.QName()) {
			t.Errorf("%s: asked for %v, the backend returned %v, too; without All it returns the properties "+
				"asked for and no others", what, asked, p.QName())
		}
	}
	for _, name := range asked {
		n := 0
		for _, other := range names {
			if other == name {
				n++
			}
		}
		switch want := slices.Contains(has, name); {
		case want && n != 1:
			t.Errorf("%s: asked for %v, which is one of the item's properties, the backend returned it %d times; "+
				"clients ask by the name that Property.QName returns, a vendor's own properties included", what, name, n)
		case !want && n != 0:
			t.Errorf("%s: asked for %v, which the item does not have, the backend returned it; leave it out, or "+
				"return it with xmlda.ErrInvalidPID", what, name)
		}
	}
}

// testGetPropertiesByName checks that every property a backend advertises can
// be asked for by its name, alone and with others, and that whether values
// are wanted does not change which properties there are.
func testGetPropertiesByName(t *testing.T, f Fixture) {
	if f.Backend.Properties == nil {
		t.Skip("Backend has no PropertyReader")
	}
	get := func(reqs ...backend.PropertyRequest) []backend.Result[[]backend.Property] {
		t.Helper()
		got, err := f.Backend.Properties.GetProperties(context.Background(), reqs)
		if err != nil {
			t.Fatalf("GetProperties: %v", err)
		}
		if len(got) != len(reqs) {
			t.Fatalf("GetProperties returned %d results for %d requests", len(got), len(reqs))
		}
		return got
	}
	all := get(backend.PropertyRequest{Ref: f.ReadableItem, All: true, IncludeValues: true}, backend.PropertyRequest{Ref: f.ReadableItem, All: true})
	has := propertyNames(all[0].Value)
	for _, name := range has {
		if !slices.Contains(propertyNames(all[1].Value), name) {
			t.Errorf("without IncludeValues the property %v is missing; clients get values \"in addition to the "+
				"property names\" (§3.9.1, p.77), so only its Value may be left out", name)
		}
	}
	lists := [][]xmlda.QName{append(slices.Clone(has), noSuchProperty), {noSuchProperty}}
	for _, name := range has {
		lists = append(lists, []xmlda.QName{name})
	}
	reqs := make([]backend.PropertyRequest, len(lists))
	for i, names := range lists {
		reqs[i] = backend.PropertyRequest{Ref: f.ReadableItem, Names: names, IncludeValues: true}
	}
	for i, res := range get(reqs...) {
		if res.ResultID.IsError() {
			t.Errorf("asked for %v, the item reports %s; a name it does not have is no error of the item", lists[i], res.ResultID.Local)
			continue
		}
		checkNamed(t, "GetProperties", res.Value, lists[i], has)
	}
}

// maxBrowsedLevels is how many levels levelOf looks at.
const maxBrowsedLevels = 200

// levelOf finds the level at which ref is an element.
func levelOf(f Fixture, ref backend.ItemRef) (level backend.ItemRef, ok bool) {
	levels := []backend.ItemRef{f.BrowseRoot}
	for i := 0; i < len(levels) && i < maxBrowsedLevels; i++ {
		res, err := f.Backend.Browser.Browse(context.Background(), backend.BrowseRequest{Ref: levels[i], Filter: xmlda.BrowseFilterAll})
		if err != nil {
			continue
		}
		for _, el := range res.Elements {
			switch {
			case el.Ref == nil:
			case *el.Ref == ref:
				return levels[i], true
			case el.HasChildren && !slices.Contains(levels, *el.Ref):
				levels = append(levels, *el.Ref)
			}
		}
	}
	return level, false
}

// testEURange checks highEU and lowEU of an item that has them: the server
// measures a Deadband against the range between them, and reports every change
// if it cannot.
func testEURange(t *testing.T, f Fixture) {
	if f.Backend.Properties == nil {
		t.Skip("no PropertyReader")
	}
	high, low := backend.Property{ID: xmlda.PropHighEU}.QName(), backend.Property{ID: xmlda.PropLowEU}.QName()
	res, err := f.Backend.Properties.GetProperties(context.Background(),
		[]backend.PropertyRequest{{Ref: f.ReadableItem, Names: []xmlda.QName{high, low}, IncludeValues: true}})
	if err != nil || len(res) != 1 {
		return // GetPropertiesResultShape is about that
	}
	limits := map[xmlda.QName]float64{}
	for _, p := range res[0].Value {
		if name := p.QName(); (name == high || name == low) && !p.ResultID.IsError() {
			v, ok := p.Value.NumericAsFloat64()
			if !ok {
				t.Errorf("the property %s is no number", name.Local)
				return
			}
			limits[name] = v
		}
	}
	switch {
	case len(limits) == 1:
		t.Error("the item has only one of the properties highEU and lowEU. There is no range then, and a client's Deadband is ignored.")
	case len(limits) == 2 && !(limits[high] > limits[low]):
		t.Errorf("highEU is %v and lowEU is %v, which is no range; a client's Deadband is ignored", limits[high], limits[low])
	}
}

// testBrowsePropertiesByName is testGetPropertiesByName for Browse.
func testBrowsePropertiesByName(t *testing.T, f Fixture) {
	if f.Backend.Browser == nil {
		t.Skip("Backend has no Browser")
	}
	level, ok := levelOf(f, f.ReadableItem)
	if !ok {
		t.Skipf("Fixture.ReadableItem was not found in the first page of the first %d levels", maxBrowsedLevels)
	}
	browse := func(req backend.BrowseRequest) []backend.Property {
		t.Helper()
		req.Ref, req.Filter = level, xmlda.BrowseFilterAll
		res, err := f.Backend.Browser.Browse(context.Background(), req)
		if err != nil {
			t.Fatalf("Browse: %v", err)
		}
		for _, el := range res.Elements {
			if el.Ref != nil && *el.Ref == f.ReadableItem {
				return el.Properties
			}
		}
		t.Fatalf("Browse returned %+v before and does not now", f.ReadableItem)
		return nil
	}
	props := browse(backend.BrowseRequest{ReturnAllProperties: true, ReturnPropertyValues: true})
	checkValuesReturned(t, "Browse", props)
	has := propertyNames(props)
	if props := browse(backend.BrowseRequest{}); len(props) != 0 {
		t.Errorf("Browse returned %v although the request asks for no properties", propertyNames(props))
	}
	lists := [][]xmlda.QName{append(slices.Clone(has), noSuchProperty)}
	for _, name := range has {
		lists = append(lists, []xmlda.QName{name})
	}
	for _, names := range lists {
		checkNamed(t, "Browse", browse(backend.BrowseRequest{PropertyNames: names}), names, has)
	}
}
