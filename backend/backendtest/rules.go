package backendtest

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// How long the suite waits for a backend. Variables, so that its own tests do
// not take seconds for each backend that never answers.
var (
	// callWait is how long any call may take to return.
	callWait = 30 * time.Second
	// cancelWait is how long a call may take to return although its context is
	// done.
	cancelWait = 5 * time.Second
	// applyWait is how long what was written may take to be read.
	applyWait = 2 * time.Second
	// watchEventWait is how long testWatchEvents waits for an event.
	watchEventWait = 2 * time.Second
	// unrevisedWait is how long it waits for a change, if the backend does not
	// say how often it looks.
	unrevisedWait = 5 * time.Second
	// watchDrain is how long testWatchEvents goes on looking at further events.
	watchDrain = 100 * time.Millisecond
)

// aType is the name of the type of v with its article: "a string", "an int".
func aType(v xmlda.Value) string {
	name := v.TypeName().Local
	if name != "" && strings.ContainsRune("aeiouAEIOU", rune(name[0])) {
		return "an " + name
	}
	return "a " + name
}

// usable reports whether a value next to code is of use to a client: with no
// code and with an S_ code (§2.6, p.21).
func usable(code xmlda.ErrorCode) bool { return code.IsZero() || code.IsSuccess() }

// checkSample checks the sample of an item that was read, or is in an event,
// without a failure.
func checkSample(t *testing.T, what string, s backend.ItemSample) {
	t.Helper()
	if err := s.Quality.CheckEncodable(); err != nil {
		t.Errorf("%s: the server cannot send the quality, the client gets E_FAIL for the item: %v", what, err)
	}
	sent := !s.Quality.IsBad() || s.Quality.QualityField() == xmlda.QualityBadLastKnownValue
	switch {
	case !s.Value.IsValid():
		// Not constructed: the callers say what to do about that.
	case s.Value.IsNil():
		if !s.Quality.IsBad() {
			t.Errorf("%s has no value and the quality %q. A good or uncertain quality says that there is one "+
				"(§3.1.5, p.32); give a missing value a bad quality, such as xmlda.QualityBad.", what, s.Quality.QualityField())
		}
	case sent:
		if err := s.Value.CheckEncodable(); err != nil {
			t.Errorf("%s: the server cannot send the value, the client gets E_FAIL for the item: %v", what, err)
		}
	}
}

// checkProperties checks the values of props, which were asked for with
// values.
func checkProperties(t *testing.T, what string, props []backend.Property) {
	t.Helper()
	for _, p := range props {
		if p.ResultID.IsSuccess() && !p.Value.IsValid() {
			t.Errorf("%s: the property %v has the code %s and no value, although values were asked for; an S_ code "+
				"says that there is one. Use an E_ code, or xmlda.NewNil.", what, p.QName(), p.ResultID.Local)
		}
		if !p.Value.IsValid() || p.Value.IsNil() {
			continue
		}
		if !usable(p.ResultID) {
			t.Errorf("%s: the property %v has the code %s and a value. The client gets no value with such a code; "+
				"use an S_ code if the value is of use, and leave it out if not.", what, p.QName(), p.ResultID.Local)
		} else if _, err := p.Value.QNameValue(); err != nil && p.QName() == xmlda.StandardPropertyName(xmlda.PropDataType) {
			t.Errorf("%s: the property dataType is %s; it names a type, so it is an xmlda.NewQNameValue",
				what, aType(p.Value))
		} else if err := p.Value.CheckEncodable(); err != nil {
			t.Errorf("%s: the server cannot send the value of the property %v, the client gets E_FAIL for it: %v",
				what, p.QName(), err)
		}
	}
}

// testPropertyValues checks the values of the properties, in GetProperties and
// in Browse.
func testPropertyValues(t *testing.T, f Fixture) {
	if f.Backend.Properties == nil {
		t.Skip("Backend has no PropertyReader")
	}
	reqs := []backend.PropertyRequest{{Ref: f.ReadableItem, All: true, IncludeValues: true}}
	if f.WritableItem != (backend.ItemRef{}) {
		reqs = append(reqs, backend.PropertyRequest{Ref: f.WritableItem, All: true, IncludeValues: true})
	}
	got, err := f.Backend.Properties.GetProperties(context.Background(), reqs)
	if err != nil || len(got) != len(reqs) {
		t.Fatalf("GetProperties returned %d results for %d requests and the error %v", len(got), len(reqs), err)
	}
	for i, res := range got {
		checkProperties(t, "GetProperties", res.Value)
		checkDataType(t, f, reqs[i].Ref, res.Value)
	}
	if f.Backend.Browser == nil {
		return
	}
	level, ok := levelOf(f, f.ReadableItem)
	if !ok {
		return // BrowsePropertiesByName says so
	}
	res, err := f.Backend.Browser.Browse(context.Background(), backend.BrowseRequest{
		Ref: level, Filter: xmlda.BrowseFilterAll, ReturnAllProperties: true, ReturnPropertyValues: true})
	if err != nil {
		t.Fatalf("Browse: %v", err)
	}
	for _, el := range res.Elements {
		checkProperties(t, "Browse", el.Properties)
	}
}

// testWriteUnknownItem is testReadUnknownItemIsPerItem for Write.
func testWriteUnknownItem(t *testing.T, f Fixture) {
	if f.Backend.Writer == nil {
		t.Skip("Backend has no Writer")
	}
	if f.WritableItem == (backend.ItemRef{}) || !f.WriteValue.IsValid() {
		t.Skip("Fixture.WritableItem/WriteValue not set")
	}
	if f.UnknownItem == (backend.ItemRef{}) {
		t.Skip("Fixture.UnknownItem not set")
	}
	known := backend.WriteRequestItem{Ref: f.WritableItem, Value: f.WriteValue}
	unknown := backend.WriteRequestItem{Ref: f.UnknownItem, Value: f.WriteValue}
	for u, items := range [][]backend.WriteRequestItem{{unknown, known}, {known, unknown}} {
		got, err := f.Backend.Writer.Write(context.Background(), items)
		if err != nil {
			t.Fatalf("Write returned a whole-operation error because one item was unknown: %v\n"+
				"The client cannot tell what was written. Report it as that item's Result.ResultID.", err)
		}
		if len(got) != 2 {
			t.Fatalf("Write returned %d results for 2 items", len(got))
		}
		checkCode(t, "Write's ResultID for the unknown item", got[u].ResultID)
		if !got[u].ResultID.IsError() {
			t.Errorf("the unknown item reports ResultID %v, want an E_ code (E_UNKNOWNITEMNAME)", got[u].ResultID)
		}
		if got[1-u].ResultID.IsError() {
			t.Errorf("the writable item reports %v next to an unknown one; results are in the order of the items", got[1-u].ResultID)
		}
	}
}

// readOne reads ref, and reports false if there is nothing to go by.
func readOne(f Fixture, ref backend.ItemRef) (backend.ItemSample, bool) {
	got, err := f.Backend.Reader.Read(context.Background(), []backend.ReadRequestItem{{Ref: ref}})
	if err != nil || len(got) != 1 || !usable(got[0].ResultID) || !got[0].Value.Value.IsValid() {
		return backend.ItemSample{}, false
	}
	return got[0].Value, true
}

// testWriteKeepsType checks that a value of another type does not change the
// type of an item: "The server will attempt to convert the client's supplied
// value to the server's canonical representation of the data else return an
// E_BADTYPE error" (§3.4.1, p.53).
func testWriteKeepsType(t *testing.T, f Fixture) {
	if f.Backend.Writer == nil {
		t.Skip("Backend has no Writer")
	}
	if f.WritableItem == (backend.ItemRef{}) || !f.WriteValue.IsValid() {
		t.Skip("Fixture.WritableItem/WriteValue not set")
	}
	before, ok := readOne(f, f.WritableItem)
	if !ok {
		t.Log("NOTE: Fixture.WritableItem cannot be read, so its type cannot be checked")
		return
	}
	// A value that moves by itself cannot be compared.
	again, ok := readOne(f, f.WritableItem)
	moves := !ok || !again.Value.Equal(before.Value)
	anyType := xmlda.QName{Space: xmlda.XSDNamespace, Local: "anyType"}
	if before.Value.TypeName() == anyType || hasDataType(f, f.WritableItem, anyType) {
		return // an item that takes any type
	}
	other := otherType(before.Value)
	got, err := f.Backend.Writer.Write(context.Background(), []backend.WriteRequestItem{{Ref: f.WritableItem, Value: other}})
	if err != nil {
		t.Fatalf("Write of %s to an item of the type %s returned a whole-operation error: %v — that is the item's "+
			"xmlda.ErrBadType", aType(other), before.Value.TypeName().Local, err)
	}
	if len(got) != 1 {
		t.Fatalf("Write returned %d results for 1 item", len(got))
	}
	checkCode(t, "Write's ResultID", got[0].ResultID)
	after, ok := readOne(f, f.WritableItem)
	// A write may be applied late: what it does to the item shows only then.
	if !moves && !got[0].ResultID.IsError() {
		for end := time.Now().Add(applyWait); ok && after.Value.Equal(before.Value) && time.Now().Before(end); {
			time.Sleep(applyWait / 100)
			if s, read := readOne(f, f.WritableItem); read {
				after = s
			}
		}
	}
	switch {
	case !ok:
	case after.Value.TypeName() == before.Value.TypeName():
		if !got[0].ResultID.IsError() && !moves && after.Value.Equal(before.Value) {
			t.Logf("NOTE: Write of %s to an item of the type %s reports success and changes nothing; the client "+
				"should get xmlda.ErrBadType", aType(other), before.Value.TypeName().Local)
		}
		if got[0].ResultID.IsError() && !after.Value.Equal(before.Value) &&
			!movesByItself(t, f, f.WritableItem, after.Value, "that a refused write leaves it as it was") {
			t.Errorf("Write of %s reports %v, but the item had %s and has %s now; an item that is refused is left "+
				"as it was", aType(other), got[0].ResultID, show(before.Value), show(after.Value))
		}
	case f.Backend.Properties == nil && !got[0].ResultID.IsError():
		t.Logf("NOTE: after a Write of %s the item is of the type %s, before it was of the type %s. That is right "+
			"for an item that takes any type, which without a PropertyReader cannot be told. If it is not one, "+
			"convert what is written (xmlda.Value.ConvertTo) or answer xmlda.ErrBadType.", aType(other),
			after.Value.TypeName().Local, before.Value.TypeName().Local)
	default:
		t.Errorf("after a Write of %s the item is of the type %s, before it was of the type %s; convert what is "+
			"written (xmlda.Value.ConvertTo) or answer xmlda.ErrBadType. An item that takes every type declares its "+
			"dataType as xsd:anyType.", aType(other),
			after.Value.TypeName().Local, before.Value.TypeName().Local)
	}
}

// movesByItself reports whether ref gets another value than v within applyWait
// although the suite does not write to it, and says in the log that what could
// therefore not be checked. A value that counts, or follows a process, differs
// without anybody's fault from what was there before.
func movesByItself(t *testing.T, f Fixture, ref backend.ItemRef, v xmlda.Value, what string) bool {
	t.Helper()
	for end := time.Now().Add(applyWait); time.Now().Before(end); time.Sleep(applyWait / 100) {
		if s, ok := readOne(f, ref); ok && !s.Value.Equal(v) {
			t.Logf("NOTE: %+v changes by itself, so it could not be checked %s", ref, what)
			return true
		}
	}
	return false
}

// hasDataType reports whether the property dataType of ref is name.
func hasDataType(f Fixture, ref backend.ItemRef, name xmlda.QName) bool {
	if f.Backend.Properties == nil {
		return false
	}
	got, err := f.Backend.Properties.GetProperties(context.Background(), []backend.PropertyRequest{
		{Ref: ref, Names: []xmlda.QName{xmlda.StandardPropertyName(xmlda.PropDataType)}, IncludeValues: true}})
	if err != nil || len(got) != 1 {
		return false
	}
	return slices.ContainsFunc(got[0].Value, func(p backend.Property) bool {
		q, err := p.Value.QNameValue()
		return err == nil && q == name
	})
}

// testBrowseLimit checks MaxElementsReturned, "Server must not return any more
// elements than this value" (§3.8.1, p.70), and that the pages of a backend
// that pages hold what there is without a limit.
func testBrowseLimit(t *testing.T, f Fixture) {
	if f.Backend.Browser == nil {
		t.Skip("Backend has no Browser")
	}
	levels := []backend.ItemRef{f.BrowseRoot}
	if level, ok := levelOf(f, f.ReadableItem); ok && level != f.BrowseRoot {
		levels = append(levels, level)
	}
	// pages follows the continuation points of a level, and reports false if
	// that does not give all of it.
	const maxPages = 1000
	pages := func(level backend.ItemRef, limit int) (names []string, complete bool) {
		req := backend.BrowseRequest{Ref: level, Filter: xmlda.BrowseFilterAll, MaxElementsReturned: limit}
		// The page that came with each continuation point.
		seen := map[string][]string{}
		for range maxPages {
			res, err := f.Backend.Browser.Browse(context.Background(), req)
			if err != nil {
				t.Fatalf("Browse of %+v with MaxElementsReturned %d and the continuation point %q: %v",
					level, limit, req.ContinuationPoint, err)
			}
			if limit > 0 && len(res.Elements) > limit {
				t.Errorf("Browse returned %d elements although MaxElementsReturned is %d; the server cuts off the rest, "+
					"which the client then cannot get", len(res.Elements), limit)
				return nil, false
			}
			first := len(names)
			for _, el := range res.Elements {
				name := el.Name
				if el.Ref != nil {
					name = fmt.Sprintf("%s %+v", name, *el.Ref)
				}
				names = append(names, name)
			}
			if res.ContinuationPoint == "" {
				return names, !res.MoreElements
			}
			// A backend may keep its place itself, and hand out the same
			// continuation point again, but then not for the same page.
			page, ok := seen[res.ContinuationPoint]
			if ok && slices.Equal(page, names[first:]) {
				t.Errorf("Browse of %+v with MaxElementsReturned %d gives the same page %q and the same continuation "+
					"point %q again; a client would follow it for ever", level, limit, page, res.ContinuationPoint)
				return nil, false
			}
			seen[res.ContinuationPoint] = slices.Clone(names[first:])
			req.ContinuationPoint = res.ContinuationPoint
		}
		return names, false
	}
	for _, level := range levels {
		all, allComplete := pages(level, 0)
		slices.Sort(all)
		for _, limit := range []int{1, 2} {
			paged, complete := pages(level, limit)
			if !allComplete || !complete {
				t.Logf("NOTE: the pages of %+v do not end after %d, or there is no continuation point for the rest; "+
					"they are not compared with the level in one piece", level, maxPages)
				break
			}
			slices.Sort(paged)
			if !slices.Equal(all, paged) {
				t.Errorf("Browse of %+v gives %q in one piece and %q in pages of %d; a continuation point has to "+
					"lead to every element once", level, all, paged, limit)
				break
			}
		}
	}
}

// callReturns runs call, which has a context that is done, and fails if it does
// not return. It goes on without it then: call must not touch t.
func callReturns(t *testing.T, method string, call func()) (returned bool) {
	t.Helper()
	done := make(chan any, 1)
	go func() {
		defer func() { done <- recover() }()
		call()
	}()
	select {
	case r := <-done:
		if r != nil {
			t.Errorf("%s panicked with a context that was done: %v", method, r)
		}
		return true
	case <-time.After(cancelWait):
		t.Errorf("%s had not returned %v after its context was done. The server gives up on such a call, but "+
			"its goroutine and what it holds stay.", method, cancelWait)
		return false
	}
}

// testCallsReturnWhenContextIsDone checks that no method waits for something
// else once its context is done. Whether it then fails or still answers is up
// to the backend.
func testCallsReturnWhenContextIsDone(state *runState) func(*testing.T, Fixture) {
	return func(t *testing.T, f Fixture) { checkCallsReturn(t, f, state) }
}

func checkCallsReturn(t *testing.T, f Fixture, state *runState) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	returns := func(method string, call func()) {
		t.Helper()
		if first, ok := state.hung[method]; ok {
			t.Errorf("not checked: %s", first)
			return
		}
		callReturns(t, method, call)
	}
	returns("GetStatus", func() { _, _ = f.Backend.Status.GetStatus(ctx) })
	returns("Read", func() { _, _ = f.Backend.Reader.Read(ctx, []backend.ReadRequestItem{{Ref: f.ReadableItem}}) })
	if f.Backend.Writer != nil && f.WritableItem != (backend.ItemRef{}) && f.WriteValue.IsValid() {
		items := []backend.WriteRequestItem{{Ref: f.WritableItem, Value: f.WriteValue}}
		var accepted bool
		if _, hung := state.hung["Write"]; hung {
			returns("Write", nil)
		} else if !callReturns(t, "Write", func() {
			got, err := f.Backend.Writer.Write(ctx, items)
			accepted = err == nil && len(got) == 1 && !got[0].ResultID.IsError()
		}) {
			t.Errorf("The Write that did not return may still change %+v to %s. Check the item, and set it back by hand.",
				f.WritableItem, show(f.WriteValue))
		} else if accepted {
			// Restoring has to know of a write that may still be on its way.
			state.acceptedRaw = items
		}
	}
	if f.Backend.Browser != nil {
		returns("Browse", func() {
			_, _ = f.Backend.Browser.Browse(ctx, backend.BrowseRequest{Ref: f.BrowseRoot, Filter: xmlda.BrowseFilterAll})
		})
	}
	if f.Backend.Properties != nil {
		returns("GetProperties", func() {
			_, _ = f.Backend.Properties.GetProperties(ctx, []backend.PropertyRequest{{Ref: f.ReadableItem, All: true, IncludeValues: true}})
		})
	}
	if r, ok := f.Backend.Reader.(backend.SamplingRateReviser); ok {
		returns("ReviseSamplingRates", func() {
			_, _ = r.ReviseSamplingRates(ctx, []backend.RateRequest{{Ref: f.ReadableItem, RequestedSamplingRate: time.Second}})
		})
	}
	if cn, ok := f.Backend.Reader.(backend.ChangeNotifier); ok {
		// Until the channel is closed, if there is one.
		returns("WatchItems", func() {
			ch, err := cn.WatchItems(ctx, []backend.WatchRequest{{Ref: f.ReadableItem, RequestedSamplingRate: time.Second}})
			if err == nil && ch != nil {
				for range ch {
				}
			}
		})
	}
}

// render writes out v and everything that can be reached from it, so that a
// later rendering differs if any of it was changed. A struct with fields of its
// own that are not exported, such as an xmlda.Value or a time.Time, is written
// as a whole: an xmlda.Value cannot be changed, only replaced.
func render(v any) string {
	var b strings.Builder
	var walk func(reflect.Value)
	walk = func(v reflect.Value) {
		switch v.Kind() {
		case reflect.Pointer:
			if v.IsNil() {
				b.WriteString("nil")
				return
			}
			b.WriteByte('&')
			walk(v.Elem())
		case reflect.Slice:
			b.WriteByte('[')
			for i := range v.Len() {
				walk(v.Index(i))
				b.WriteByte(' ')
			}
			b.WriteByte(']')
		case reflect.Struct:
			for i := range v.NumField() {
				if !v.Type().Field(i).IsExported() {
					fmt.Fprintf(&b, "%#v", v.Interface())
					return
				}
			}
			b.WriteByte('{')
			for i := range v.NumField() {
				b.WriteString(v.Type().Field(i).Name)
				b.WriteByte(':')
				walk(v.Field(i))
				b.WriteByte(' ')
			}
			b.WriteByte('}')
		default:
			fmt.Fprintf(&b, "%#v", v.Interface())
		}
	}
	walk(reflect.ValueOf(v))
	return b.String()
}

// kept is what a call returned, and how it looked then.
type kept struct {
	call    string
	result  any
	was     string
	changed bool
}

// testResultsAreNotModified checks that what a backend has returned stays as
// it is. The server uses it uncopied, possibly long after the call: a backend
// that writes into it again changes replies, and can crash the server.
//
// The suite can only see a change that further calls of its own make, such as
// with a slice that is reused for the next call, or filtered in place. It does
// not see one made later by the backend's own goroutines; go test -race finds
// those that happen while the suite runs.
func testResultsAreNotModified(t *testing.T, f Fixture) {
	ctx := context.Background()
	var all []*kept
	// after keeps result, and looks whether the call that gave it changed an
	// earlier one.
	after := func(call string, result any) {
		t.Helper()
		for _, k := range all {
			if !k.changed && render(k.result) != k.was {
				k.changed = true
				t.Errorf("%s changed what %s had returned before:\n was %.300s\n now %.300s\n"+
					"What is returned must not be modified afterwards; return a slice and pointers of its own each time.",
					call, k.call, k.was, render(k.result))
			}
		}
		if result != nil {
			all = append(all, &kept{call: call, result: result, was: render(result)})
		}
	}

	status, err := f.Backend.Status.GetStatus(ctx)
	if err == nil {
		after("GetStatus", status)
		for _, id := range slices.Backward(slices.Clone(status.SupportedLocaleIDs)) {
			if got, err := f.Backend.Status.GetStatus(backend.ContextWithLocale(ctx, id)); err == nil {
				after(fmt.Sprintf("GetStatus in the locale %q", id), got)
			}
		}
	}

	read := func(call string, refs ...backend.ItemRef) {
		t.Helper()
		var items []backend.ReadRequestItem
		for _, ref := range refs {
			if ref != (backend.ItemRef{}) {
				items = append(items, backend.ReadRequestItem{Ref: ref})
			}
		}
		if got, err := f.Backend.Reader.Read(ctx, items); err == nil {
			after(call, got)
		}
	}
	read("Read", f.ReadableItem, f.WritableItem)
	read("another Read", f.UnknownItem, f.ReadableItem, f.ReadableItem)

	if f.Backend.Writer != nil && f.WritableItem != (backend.ItemRef{}) && f.WriteValue.IsValid() {
		write := func(call string, items ...backend.WriteRequestItem) {
			t.Helper()
			if got, err := f.Backend.Writer.Write(ctx, items); err == nil {
				after(call, got)
			}
		}
		item := backend.WriteRequestItem{Ref: f.WritableItem, Value: f.WriteValue}
		write("Write", item)
		q := xmlda.NewQuality(xmlda.QualityUncertain, xmlda.LimitNone, 0)
		ts := time.Now().UTC().Add(-time.Hour)
		write("Write with Quality and Timestamp", backend.WriteRequestItem{Ref: f.WritableItem, Value: f.WriteValue, Quality: &q, Timestamp: &ts})
		write("another Write", item, item)
		read("a Read after the writes", f.WritableItem)
	}

	if f.Backend.Properties != nil {
		get := func(call string, reqs ...backend.PropertyRequest) {
			t.Helper()
			if got, err := f.Backend.Properties.GetProperties(ctx, reqs); err == nil {
				after(call, got)
			}
		}
		every := backend.PropertyRequest{Ref: f.ReadableItem, All: true, IncludeValues: true}
		get("GetProperties", every)
		get("GetProperties by name", backend.PropertyRequest{Ref: f.ReadableItem, IncludeValues: true,
			Names: []xmlda.QName{noSuchProperty, xmlda.StandardPropertyName(xmlda.PropDataType)}})
		get("GetProperties without values", backend.PropertyRequest{Ref: f.ReadableItem, All: true})
		if f.WritableItem != (backend.ItemRef{}) {
			get("GetProperties of the writable item", backend.PropertyRequest{Ref: f.WritableItem, All: true, IncludeValues: true})
		}
		get("another GetProperties", every)
	}

	if f.Backend.Browser != nil {
		browse := func(call string, req backend.BrowseRequest) {
			t.Helper()
			if got, err := f.Backend.Browser.Browse(ctx, req); err == nil {
				after(call, got)
			}
		}
		level, ok := levelOf(f, f.ReadableItem)
		if !ok {
			level = f.BrowseRoot
		}
		every := backend.BrowseRequest{Ref: level, Filter: xmlda.BrowseFilterAll, ReturnAllProperties: true, ReturnPropertyValues: true}
		browse("Browse", every)
		browse("Browse without properties", backend.BrowseRequest{Ref: level, Filter: xmlda.BrowseFilterAll})
		browse("Browse without values", backend.BrowseRequest{Ref: level, Filter: xmlda.BrowseFilterAll, ReturnAllProperties: true})
		browse("Browse of one element", backend.BrowseRequest{Ref: level, Filter: xmlda.BrowseFilterAll, MaxElementsReturned: 1})
		browse("Browse of the items", backend.BrowseRequest{Ref: level, Filter: xmlda.BrowseFilterItem})
		browse("Browse of the branches", backend.BrowseRequest{Ref: level, Filter: xmlda.BrowseFilterBranch})
		browse("Browse of the root", backend.BrowseRequest{Ref: f.BrowseRoot, Filter: xmlda.BrowseFilterAll})
		browse("another Browse", every)
	}

	if r, ok := f.Backend.Reader.(backend.SamplingRateReviser); ok {
		for _, rate := range []time.Duration{time.Minute, 0, time.Hour} {
			req := backend.RateRequest{Ref: f.ReadableItem, RequestedSamplingRate: rate}
			if got, err := r.ReviseSamplingRates(ctx, []backend.RateRequest{req, req}); err == nil {
				after("ReviseSamplingRates", got)
			}
		}
	}
	after("the last call", nil)
}

// testStatus checks what the server would otherwise have to make up, and logs
// as a problem of the backend: a ServerState that exists, and a StartTime.
func testStatus(t *testing.T, f Fixture) {
	st, err := f.Backend.Status.GetStatus(context.Background())
	if err != nil {
		t.Fatalf("GetStatus: %v", err)
	}
	switch st.State {
	case xmlda.ServerStateRunning, xmlda.ServerStateFailed, xmlda.ServerStateNoConfig,
		xmlda.ServerStateSuspended, xmlda.ServerStateTest, xmlda.ServerStateCommFault:
	default:
		t.Errorf("GetStatus reports the State %q, which is none of the xmlda.ServerState constants", st.State)
	}
	if st.StartTime.IsZero() {
		t.Error("GetStatus reports no StartTime; clients take from it whether the server was started anew")
	}
}

// checkOutcome checks what a successful Write says about the item now, which
// the server sends on.
func checkOutcome(t *testing.T, r backend.Result[backend.WriteOutcome]) {
	t.Helper()
	if !usable(r.ResultID) {
		return
	}
	if q := r.Value.Quality; q != nil {
		if err := q.CheckEncodable(); err != nil {
			t.Errorf("the server cannot send WriteOutcome.Quality: %v", err)
		}
	}
	switch v := r.Value.Value; {
	case v == nil:
	case !v.IsValid():
		t.Error("WriteOutcome.Value was never constructed; leave it nil if there is no value to report")
	case !v.IsNil():
		if err := v.CheckEncodable(); err != nil {
			t.Errorf("the server cannot send WriteOutcome.Value: %v", err)
		}
	}
}

// testBrowseElements notes elements without a name, and checks that the filter
// is obeyed: "item" asks for items only, "branch" for everything but the items
// without children (§3.8.1, p.71).
func testBrowseElements(t *testing.T, f Fixture) {
	if f.Backend.Browser == nil {
		t.Skip("Backend has no Browser")
	}
	levels := []backend.ItemRef{f.BrowseRoot}
	if level, ok := levelOf(f, f.ReadableItem); ok && level != f.BrowseRoot {
		levels = append(levels, level)
	}
	for _, level := range levels {
		for _, filter := range []xmlda.BrowseFilter{xmlda.BrowseFilterAll, xmlda.BrowseFilterItem, xmlda.BrowseFilterBranch} {
			res, err := f.Backend.Browser.Browse(context.Background(), backend.BrowseRequest{Ref: level, Filter: filter})
			if err != nil {
				t.Fatalf("Browse of %+v with the filter %v: %v", level, filter, err)
			}
			for _, el := range res.Elements {
				// The Name is optional in the schema (p.73).
				if el.Name == "" && filter == xmlda.BrowseFilterAll {
					t.Logf("NOTE: Browse of %+v returns an element without a Name (%+v), which a client has nothing to "+
						"show for", level, el.Ref)
				}
				switch {
				case filter == xmlda.BrowseFilterItem && !el.IsItem:
					t.Errorf("Browse of %+v for items only returns %q, which is none", level, el.Name)
				// The table of §3.8.1 (p.71): an empty branch, which is no
				// item and has no children, is listed under "branch", too.
				case filter == xmlda.BrowseFilterBranch && el.IsItem && !el.HasChildren:
					t.Errorf("Browse of %+v for branches only returns %q, which is an item without children", level, el.Name)
				default:
					continue
				}
				return
			}
		}
	}
}

// checkDataType checks that the value of ref is of the type that its property
// dataType names.
func checkDataType(t *testing.T, f Fixture, ref backend.ItemRef, props []backend.Property) {
	t.Helper()
	anyType := xmlda.QName{Space: xmlda.XSDNamespace, Local: "anyType"}
	for _, p := range props {
		if p.QName() != xmlda.StandardPropertyName(xmlda.PropDataType) || !usable(p.ResultID) {
			continue
		}
		name, err := p.Value.QNameValue()
		if err != nil || name == anyType {
			continue
		}
		s, ok := readOne(f, ref)
		if ok && !s.Value.IsNil() && !s.Quality.IsBad() && s.Value.TypeName() != anyType && s.Value.TypeName() != name {
			t.Errorf("%+v has the property dataType %s, and Read gives a value of the type %s", ref, name.Local,
				s.Value.TypeName().Local)
		}
	}
}
