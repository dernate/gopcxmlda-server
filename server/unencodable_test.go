package server

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/internal/repeated"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// unencodableValues are values a backend can construct without an error
// although no response can carry them.
func unencodableValues() map[string]xmlda.Value {
	return map[string]xmlda.Value{
		"duration": xmlda.NewDuration("secret-garbage"),
		"decimal":  xmlda.NewDecimalValue("secret-garbage"),
		"empty decimal in an array": xmlda.NewArrayValue(xmlda.NewDecimalArray(
			[]xmlda.Decimal{"1.5", ""})),
		"nested value never constructed": xmlda.NewArrayValue(xmlda.NewAnyArray(
			[]xmlda.Value{xmlda.NewInt32(1), {}})),
		"year 0":                        xmlda.NewDateTime(testEpoch.AddDate(-2024, 0, 0)),
		"year 0 in array":               xmlda.NewArrayValue(xmlda.NewAnyArray([]xmlda.Value{xmlda.NewDate(testEpoch.AddDate(-2024, 0, 0))})),
		"QName":                         xmlda.NewQNameValue(xmlda.QName{Space: "urn:v", Local: "secret garbage"}),
		"quality":                       xmlda.NewQualityValue(xmlda.NewQuality("BAD", xmlda.LimitNone, 0)),
		"control character in a string": xmlda.NewString("secret\x01"),
		"string that is not UTF-8":      xmlda.NewString("secret \xF6l"),
		"control character in an array": xmlda.NewArrayValue(xmlda.NewStringArray([]string{"a", "secret\x00"})),
		"control character next to a missing string": xmlda.NewArrayValue(xmlda.NewNullableStringArray([]*string{nil, ptr("secret\x1F")})),
		"nil of an impossible type":                  xmlda.NewNil(xmlda.QName{Space: "urn:\x01", Local: "T"}),
		"nil of no type":                             xmlda.NewNil(xmlda.QName{Space: "urn:v", Local: "no name"}),
	}
}

// overridingWriter reports the same value back for every written item.
type overridingWriter struct{ value xmlda.Value }

func (w overridingWriter) Write(_ context.Context, items []backend.WriteRequestItem) ([]backend.Result[backend.WriteOutcome], error) {
	out := make([]backend.Result[backend.WriteOutcome], len(items))
	for i, it := range items {
		if it.Ref.ItemName == "bad" {
			out[i].Value.Value = &w.value
		}
	}
	return out, nil
}

// TestUnencodableBackendValue_CostsOnlyItsItem pins that a value the
// backend should not have returned is that one item's condition. It used to
// fail the encoding of the whole response — a fault, which per §2.6 p. 21
// says that the operation "fails entirely" — or, for a decimal, to go out
// as it was and make the response invalid.
func TestUnencodableBackendValue_CostsOnlyItsItem(t *testing.T) {
	for name, bad := range unencodableValues() {
		t.Run(name, func(t *testing.T) {
			be, _, reader := newRWBackend(t)
			reader.Set(backend.ItemRef{ItemName: "good"}, xmlda.NewInt32(7))
			reader.Set(backend.ItemRef{ItemName: "bad"}, bad)
			be.Writer = overridingWriter{bad}
			props := []backend.Property{
				{ID: xmlda.PropValue, Value: bad},
				{ID: xmlda.PropDescription, Value: xmlda.NewString("fine")},
			}
			be.Properties = &testProperties{props: map[backend.ItemRef][]backend.Property{{ItemName: "good"}: props}}
			be.Browser = &testBrowser{result: backend.BrowseResult{Elements: []backend.BrowseElement{
				{Name: "good", IsItem: true, Ref: &backend.ItemRef{ItemName: "good"}, Properties: props},
			}}}
			log := &recordingLogger{}
			h := newTestHandler(t, be, Config{}, clock.Real{})
			h.log = log

			check := func(op string, items []xmlda.ItemValue, errs xmlda.Errors) {
				t.Helper()
				if len(items) != 2 {
					t.Fatalf("%s: got %d items, want 2", op, len(items))
				}
				got := itemByHandle(t, items, "bad")
				if got.ResultID != xmlda.ErrFail || got.Value != nil {
					t.Errorf("%s: the bad item has ResultID %v and value %v, want E_FAIL and none", op, got.ResultID, got.Value)
				}
				if got.Quality == nil || !got.Quality.IsBad() {
					t.Errorf("%s: the bad item has quality %+v, want bad", op, got.Quality)
				}
				if got.DiagnosticInfo == nil || *got.DiagnosticInfo == "" || strings.Contains(*got.DiagnosticInfo, "secret") {
					t.Errorf("%s: DiagnosticInfo = %v, want the reason without the value", op, got.DiagnosticInfo)
				}
				if good := itemByHandle(t, items, "good"); !good.ResultID.IsZero() || good.Value == nil {
					t.Errorf("%s: the good item was lost: %+v", op, good)
				}
				if len(errs) != 1 || errs[0].ID != xmlda.ErrFail {
					t.Errorf("%s: Errors = %+v, want one entry for E_FAIL", op, errs)
				}
			}
			request := func(op, attrs, item string) string {
				return soapEnvelopeOpen + `<` + op + ` xmlns="` + xmlda.Namespace + `" xmlns:xsd="` + xmlda.XSDNamespace +
					`" xmlns:xsi="` + xmlda.XSINamespace + `" ` + attrs + `><Options ReturnDiagnosticInfo="true"/><ItemList>` +
					strings.ReplaceAll(item, "NAME", "good") + strings.ReplaceAll(item, "NAME", "bad") +
					`</ItemList></` + op + `>` + soapEnvelopeClose
			}
			const plainItem = `<Items ItemName="NAME" ClientItemHandle="NAME"/>`

			read := decodeResponse[xmlda.ReadResponse](t, postSOAP(t, h, request("Read", "", plainItem)))
			check("Read", read.RItemList.Items, read.Errors)

			write := decodeResponse[xmlda.WriteResponse](t, postSOAP(t, h, request("Write", `ReturnValuesOnReply="true"`,
				`<Items ItemName="NAME" ClientItemHandle="NAME"><Value xsi:type="xsd:int">1</Value></Items>`)))
			// Here the bad item was written, and a value that cannot be
			// shown does not change that.
			if len(write.RItemList.Items) != 2 || len(write.Errors) != 0 {
				t.Fatalf("Write: %d items and Errors %+v, want 2 and none", len(write.RItemList.Items), write.Errors)
			}
			if got := itemByHandle(t, write.RItemList.Items, "bad"); !got.ResultID.IsZero() || got.Value != nil ||
				got.Quality == nil || !got.Quality.IsBad() ||
				deref(got.DiagnosticInfo) == "" || strings.Contains(deref(got.DiagnosticInfo), "secret") {
				t.Errorf("Write: got %+v for the bad item, want the result of the write, no value, and the reason", got)
			}
			if good := itemByHandle(t, write.RItemList.Items, "good"); !good.ResultID.IsZero() || good.Value == nil {
				t.Errorf("Write: the good item was lost: %+v", good)
			}

			sub := decodeResponse[xmlda.SubscribeResponse](t, postSOAP(t, h, request("Subscribe", `ReturnValuesOnReply="true"`, plainItem)))
			var subItems []xmlda.ItemValue
			for _, it := range sub.RItemList.Items {
				subItems = append(subItems, it.ItemValue)
			}
			check("Subscribe", subItems, sub.Errors)

			refresh := decodeResponse[xmlda.SubscriptionPolledRefreshResponse](t, postSOAP(t, h,
				strings.Replace(polledRefreshRequestBody(sub.ServerSubHandle, "", 0, true),
					`<ServerSubHandles>`, `<Options ReturnDiagnosticInfo="true"/><ServerSubHandles>`, 1)))
			if len(refresh.RItemList) != 1 {
				t.Fatalf("SubscriptionPolledRefresh: got %d lists, want 1", len(refresh.RItemList))
			}
			check("SubscriptionPolledRefresh", refresh.RItemList[0].Items, refresh.Errors)

			checkProperties := func(op string, got []xmlda.ItemProperty) {
				t.Helper()
				if len(got) != 2 {
					t.Fatalf("%s: got %d properties, want 2", op, len(got))
				}
				if got[0].ResultID != xmlda.ErrFail || got[0].Value != nil {
					t.Errorf("%s: the bad property has ResultID %v and value %v, want E_FAIL and none", op, got[0].ResultID, got[0].Value)
				}
				if !got[1].ResultID.IsZero() || got[1].Value == nil {
					t.Errorf("%s: the good property was lost: %+v", op, got[1])
				}
			}
			gp := decodeResponse[xmlda.GetPropertiesResponse](t, postSOAP(t, h, soapEnvelopeOpen+`<GetProperties xmlns="`+xmlda.Namespace+
				`" ReturnAllProperties="true" ReturnPropertyValues="true"><ItemIDs ItemName="good"/></GetProperties>`+soapEnvelopeClose))
			checkProperties("GetProperties", gp.PropertyLists[0].Properties)
			browse := decodeResponse[xmlda.BrowseResponse](t, postSOAP(t, h, soapEnvelopeOpen+`<Browse xmlns="`+xmlda.Namespace+
				`" ReturnAllProperties="true" ReturnPropertyValues="true" ReturnErrorText="true"/>`+soapEnvelopeClose))
			checkProperties("Browse", browse.Elements[0].Properties)
			if len(browse.Errors) != 1 || browse.Errors[0].ID != xmlda.ErrFail {
				t.Errorf("Browse: Errors = %+v, want one entry for E_FAIL", browse.Errors)
			}

			// Logged for the operator, who needs to know the item — but
			// never its value (telemetry.Logger's rule).
			logged := strings.Join(log.Lines(), "\n")
			if n := strings.Count(logged, "cannot be encoded"); n != 3 {
				t.Errorf("got %d log entries, want one each for items, written items and properties:\n%s", n, logged)
			}
			if !strings.Contains(logged, "bad") || strings.Contains(logged, "secret") {
				t.Errorf("the log does not name the item, or shows its value:\n%s", logged)
			}
		})
	}
}

// TestUnsendableNames: a name or text with characters XML does not have
// cannot be reported for an item, but it must not be altered in silence.
func TestUnsendableNames(t *testing.T) {
	be, _, reader := newMinimalBackend()
	reader.Set(backend.ItemRef{ItemName: "x"}, xmlda.NewInt32(1))
	be.Browser = &testBrowser{result: backend.BrowseResult{Elements: []backend.BrowseElement{
		{Name: "fine \uFFFD", IsItem: true, Ref: &backend.ItemRef{ItemName: "fine"}},
		{Name: "K\xF6ln", IsItem: true, Ref: &backend.ItemRef{ItemName: "bad\x01"},
			Properties: []backend.Property{{ID: xmlda.PropDescription, Description: "bad\x02"}}},
	}}}
	log := &recordingLogger{}
	h := newTestHandler(t, be, Config{}, clock.Real{})
	h.log = log
	got := decodeResponse[xmlda.BrowseResponse](t, postSOAP(t, h, soapEnvelopeOpen+
		`<Browse xmlns="`+xmlda.Namespace+`" ReturnAllProperties="true"/>`+soapEnvelopeClose))
	if len(got.Elements) != 2 || got.Elements[1].Name != "K\uFFFDln" {
		t.Errorf("elements: %+v", got.Elements)
	}
	logged := strings.Join(log.Lines(), "\n")
	for _, field := range []string{"Browse element Name", "Browse element ItemName", "property Description"} {
		if strings.Count(logged, field) != 1 {
			t.Errorf("want one log entry about the %s:\n%s", field, logged)
		}
	}
	if n := len(log.Lines()); n != 3 {
		t.Errorf("%d log entries, want 3:\n%s", n, logged)
	}
}

// TestUnencodableValues_LogIsBounded: a backend that does it once does it for
// every item, in every reply.
func TestUnencodableValues_LogIsBounded(t *testing.T) {
	const n = 500
	be, _, _ := newRWBackend(t)
	be.Writer = outcomeWriter{}
	bad := xmlda.NewString("a\x00")
	be.Reader = sampleReader{backend.ItemSample{Value: bad, Quality: xmlda.NewGoodQuality(), Timestamp: testEpoch}}
	var properties []backend.Property
	for i := range n {
		name := "p" + strconv.Itoa(i)
		properties = append(properties, backend.Property{Name: name, Namespace: "urn:v", Value: bad}, backend.Property{Name: name})
	}
	be.Browser = &testBrowser{result: backend.BrowseResult{Elements: []backend.BrowseElement{{Name: "x", IsItem: true, Properties: properties}}}}
	fake, log := clocktest.New(testEpoch), &recordingLogger{}
	h := newTestHandler(t, be, Config{}, fake)
	h.log = log
	requests := func() []string {
		before := len(log.Lines())
		list := `<ItemList>` + strings.Repeat(writeItem("A", intValue), n) + `</ItemList>`
		for range 2 {
			postSOAP(t, h, opElement("Read", "", list))
			postSOAP(t, h, opElement("Write", `ReturnValuesOnReply="true"`, list))
			postSOAP(t, h, opElement("Browse", `ReturnAllProperties="true" ReturnPropertyValues="true"`, ""))
		}
		return log.Lines()[before:]
	}
	// One each for the item and the written item, and for the first
	// properties and all the others, whose values are wrong or whose
	// namespaces are missing.
	const want = 2 + 2*(repeated.MaxSubjects+1)
	if lines := requests(); len(lines) != want {
		t.Errorf("%d log entries, want %d:\n%s", len(lines), want, strings.Join(lines, "\n"))
	}
	fake.Advance(repeated.LogInterval)
	// The same again, but for each of these the number since then.
	lines := requests()
	if len(lines) != want || !strings.Contains(strings.Join(lines, "\n"), fmt.Sprint("count ", 2*n-1, " ")) {
		t.Errorf("later: %d log entries, want %d with the number since the first:\n%s", len(lines), want, strings.Join(lines, "\n"))
	}
	before := len(log.Lines())
	h.BeginShutdown()
	if lines := log.Lines()[before:]; len(lines) != want {
		t.Errorf("shutdown: %d log entries, want %d", len(lines), want)
	}
}

// TestAlteredTexts_LogIsBounded: an address space with names in another
// encoding must not fill the log on every Browse, and the log must not show
// a DiagnosticInfo, which can contain process data.
func TestAlteredTexts_LogIsBounded(t *testing.T) {
	elements := make([]backend.BrowseElement, 1000)
	for i := range elements {
		name := "K\xF6ln " + strconv.Itoa(i)
		elements[i] = backend.BrowseElement{Name: name, IsItem: true, Ref: &backend.ItemRef{ItemName: name}}
	}
	be, _, _ := newMinimalBackend()
	be.Browser = &testBrowser{result: backend.BrowseResult{Elements: elements}}
	be.Reader = diagnosticReader{"secret \x01"}
	fake := clocktest.New(testEpoch)
	log := &recordingLogger{}
	h := newTestHandler(t, be, Config{}, fake)
	h.log = log
	browse := func() {
		decodeResponse[xmlda.BrowseResponse](t, postSOAP(t, h, soapEnvelopeOpen+`<Browse xmlns="`+xmlda.Namespace+`"/>`+soapEnvelopeClose))
	}
	browse()
	browse()
	lines := log.Lines()
	const want = 2 * (repeated.MaxSubjects + 1) // ItemName and Name
	if len(lines) != want {
		t.Fatalf("%d log entries, want some for each kind of text:\n%s", len(lines), strings.Join(lines[:min(5, len(lines))], "\n"))
	}
	if !strings.Contains(lines[0], `K\xf6ln 0`) {
		t.Errorf("the entry does not name the item: %s", lines[0])
	}
	fake.Advance(repeated.LogInterval)
	browse()
	lines = log.Lines()[want:]
	if len(lines) != want || !strings.Contains(strings.Join(lines, "\n"), fmt.Sprint("count ", 2*(1000-repeated.MaxSubjects)-1, " ")) {
		t.Errorf("later: want as many entries again, with the number of texts since the first:\n%s", strings.Join(lines, "\n"))
	}

	before := len(log.Lines())
	readAndSubscribe(t, h)
	lines = log.Lines()[before:]
	if len(lines) != 1 || !strings.Contains(lines[0], "DiagnosticInfo") || strings.Contains(lines[0], "secret") || !strings.Contains(lines[0], " 8") {
		t.Errorf("want one entry about DiagnosticInfo with its length only:\n%s", strings.Join(lines, "\n"))
	}
}

// diagnosticReader returns a value with the same DiagnosticInfo for all items.
type diagnosticReader struct{ info string }

func (r diagnosticReader) Read(_ context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	out := make([]backend.Result[backend.ItemSample], len(items))
	for i := range out {
		out[i].Value = backend.ItemSample{Value: xmlda.NewInt32(1), Quality: xmlda.NewGoodQuality(), Timestamp: testEpoch}
		out[i].DiagnosticInfo = r.info
	}
	return out, nil
}

// TestAlteredTexts_EveryBackendString sends a text XML cannot contain through
// every place a backend or the application can put one, and expects an entry
// for each. The place that is forgotten is the one an operator searches for.
func TestAlteredTexts_EveryBackendString(t *testing.T) {
	const bad = "bad\x01"
	vendorCode := xmlda.ErrorCode{QName: xmlda.QName{Space: "urn:" + bad, Local: "E_VENDOR"}}
	ref := backend.ItemRef{ItemName: bad, ItemPath: bad}
	props := []backend.Property{
		{Namespace: "urn:v", Name: "a", Description: bad, Ref: &ref, Value: xmlda.NewInt32(1)},
		{Namespace: "urn:v", Name: "b", ResultID: vendorCode},
		// Without a name there is no property; see hasPropertyName.
		{Namespace: "urn:v", Name: bad},
		{Namespace: bad, Name: "fine"},
	}
	be, _, _ := newMinimalBackend()
	be.Status = badStatus{backend.ServerStatus{State: xmlda.ServerStateRunning, StartTime: testEpoch,
		ProductVersion: bad, StatusInfo: bad, VendorInfo: bad, SupportedLocaleIDs: []string{"en", bad}}}
	be.Browser = &testBrowser{result: backend.BrowseResult{Elements: []backend.BrowseElement{
		{Name: bad, IsItem: true, Ref: &ref, Properties: props}}}}
	be.Properties = &testProperties{props: map[backend.ItemRef][]backend.Property{{ItemName: "x"}: props}}
	be.Reader = failingReader{vendorCode, bad}
	log := &recordingLogger{}
	h := newTestHandler(t, be, Config{ErrorText: func(xmlda.ErrorCode, string) string { return bad }}, clock.Real{})
	h.log = log
	post := func(op, attrs, content string) {
		t.Helper()
		raw := readBody(t, postSOAP(t, h, soapEnvelopeOpen+`<`+op+` xmlns="`+xmlda.Namespace+`" `+attrs+`>`+content+`</`+op+`>`+soapEnvelopeClose))
		if strings.Contains(raw, "Fault") {
			t.Errorf("%s: %s", op, raw)
		}
	}
	logged := func() string { return strings.Join(log.Lines(), "\n") }

	post("GetStatus", "", "")
	for _, field := range []string{"ProductVersion", "StatusInfo", "VendorInfo", "SupportedLocaleIDs"} {
		if !strings.Contains(logged(), "field "+field+" ") {
			t.Errorf("GetStatus: no entry about %s", field)
		}
	}
	post("Browse", `ReturnAllProperties="true" ReturnPropertyValues="true" ReturnErrorText="true"`, "")
	for _, field := range []string{"Browse element Name", "Browse element ItemName", "Browse element ItemPath",
		"property Description", "property ItemName", "property ItemPath", "property ResultID", "error text"} {
		if !strings.Contains(logged(), "field "+field+" ") {
			t.Errorf("Browse: no entry about %s", field)
		}
	}
	if n := strings.Count(logged(), "problem Name or Namespace is not possible in XML"); n != 2 {
		t.Errorf("Browse: %d entries about names of properties, want 2", n)
	}
	post("Read", "", `<Options ReturnDiagnosticInfo="true"/><ItemList><Items ItemName="x"/></ItemList>`)
	for _, field := range []string{"DiagnosticInfo", "item ResultID"} {
		if !strings.Contains(logged(), "field "+field+" ") {
			t.Errorf("Read: no entry about %s", field)
		}
	}
}

type badStatus struct{ status backend.ServerStatus }

func (s badStatus) GetStatus(context.Context) (backend.ServerStatus, error) {
	return s.status, nil
}

// failingReader answers every item with the same code and DiagnosticInfo.
type failingReader struct {
	code xmlda.ErrorCode
	info string
}

func (r failingReader) Read(_ context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	out := make([]backend.Result[backend.ItemSample], len(items))
	for i := range out {
		out[i].ResultID, out[i].DiagnosticInfo = r.code, r.info
	}
	return out, nil
}

// TestContinuationPoint_MayHoldAnyBytes: "The Continuation Point will allow the
// Client to resume the Browse request from the previous completion point"
// (§3.8.1, p.70), and that is up to the server, whatever the backend's cursor
// consists of. XML can carry neither the first two nor, in an attribute, a
// line break as such.
func TestContinuationPoint_MayHoldAnyBytes(t *testing.T) {
	for _, cursor := range []string{"page\x00two", "page \xF6", " a\r\n\tb ", `<"&:>`, "\uFFFD\uFFFE"} {
		br := &pagingBrowser{nextCurs: cursor}
		be, _, _ := newMinimalBackend()
		be.Browser = br
		h, log := newLoggedHandler(t, be)
		first := decodeResponse[xmlda.BrowseResponse](t, postSOAP(t, h, browseRequestBody()))
		if strings.Contains(first.ContinuationPoint, "page") {
			t.Errorf("%q is sent as it is: %q", cursor, first.ContinuationPoint)
		}
		postSOAP(t, h, opElement("Browse", `ContinuationPoint="`+first.ContinuationPoint+`"`, ""))
		if got := br.Cursors(); len(got) != 2 || got[1] != cursor {
			t.Errorf("the backend got the cursors %q, want %q the second time", got, cursor)
		}
		if lines := log.Lines(); len(lines) != 0 {
			t.Errorf("%q: logged %q", cursor, lines)
		}
	}
}

// TestItemProblems_DoNotHideEachOther: the first item with a value that cannot
// be sent was the only one in the log for an hour, and if clients then
// stopped to ask for it, for good.
func TestItemProblems_DoNotHideEachOther(t *testing.T) {
	r := newTestReader()
	be := backend.Backend{Status: newTestStatus(), Reader: r}
	for _, name := range []string{"PumpA", "ReactorB"} {
		r.Set(backend.ItemRef{ItemName: name}, xmlda.NewString(name+"\x00"))
	}
	log := &recordingLogger{}
	h := newTestHandler(t, be, Config{}, clocktest.New(testEpoch))
	h.log = log
	read := func(name string) { postSOAP(t, h, readRequestBody([]string{name})) }
	for range 5 {
		read("PumpA")
	}
	for range 3 {
		read("ReactorB")
	}
	if lines := log.Lines(); len(lines) != 2 || !strings.Contains(lines[0], "PumpA") || !strings.Contains(lines[1], "ReactorB") {
		t.Errorf("want an entry for each item:\n%s", strings.Join(lines, "\n"))
	}
	if err := h.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if last := strings.Join(log.Lines()[2:], "\n"); !strings.Contains(last, `subject "PumpA" count 4 `) || !strings.Contains(last, `subject "ReactorB" count 2 `) {
		t.Errorf("the other events were never reported:\n%s", last)
	}
}

// TestItemProblems_SameNameInTwoPaths: such items are different ones.
func TestItemProblems_SameNameInTwoPaths(t *testing.T) {
	r, log := newTestReader(), &recordingLogger{}
	h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r}, Config{}, clocktest.New(testEpoch))
	h.log = log
	for _, path := range []string{"Line1", "Line2"} {
		r.Set(backend.ItemRef{ItemPath: path, ItemName: "Temp"}, xmlda.NewString("\x00"))
		postSOAP(t, h, opElement("Read", "", `<ItemList><Items ItemPath="`+path+`" ItemName="Temp"/></ItemList>`))
	}
	if lines := log.Lines(); len(lines) != 2 || !strings.Contains(lines[0], "Line1") || !strings.Contains(lines[1], "Line2") {
		t.Errorf("want an entry for each item:\n%s", strings.Join(lines, "\n"))
	}
}

// TestShutdown_ReportsEventsOfTheLastRequests: requests that were being
// answered when the shutdown began can still have problems. These are logged
// at the end of it.
func TestShutdown_ReportsEventsOfTheLastRequests(t *testing.T) {
	log := &recordingLogger{}
	h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: newTestReader()}, Config{}, clocktest.New(testEpoch))
	h.log = log
	h.BeginShutdown()
	for range 3 {
		h.logItemProblem(h.log.Warn, "value", "A", "it broke")
	}
	if err := h.wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	if lines := log.Lines(); len(lines) != 2 || !strings.Contains(lines[1], `subject "A" count 2 `) {
		t.Errorf("want one entry, and one about the other two events:\n%s", strings.Join(lines, "\n"))
	}
}
