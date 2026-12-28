package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/internal/subscription"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// Tests for how a backend's results — good, qualified, and in violation of
// its contract — reach the client and the log.

// TestHandleGetProperties_PropertyConditionsAppearInErrors: every
// ResultID in a reply needs the one Errors entry it "points to" (§2.6,
// p.22), whether the server or the backend set it.
func TestHandleGetProperties_PropertyConditionsAppearInErrors(t *testing.T) {
	props := []backend.Property{
		{ID: xmlda.PropDescription, Value: xmlda.NewString("fine")},
		{ID: xmlda.PropValue, ResultID: xmlda.ErrWriteOnly},
		{ID: xmlda.PropHighEU, ResultID: xmlda.ErrAccessDenied},
		{ID: xmlda.PropLowEU, ResultID: xmlda.ErrAccessDenied},
	}
	be := backend.Backend{Status: newTestStatus(), Reader: newTestReader(),
		Properties: &testProperties{props: map[backend.ItemRef][]backend.Property{{ItemName: "A"}: props}}}
	h := newTestHandler(t, be, Config{}, nil)

	got := decodeResponse[wire.GetPropertiesResponse](t, postSOAP(t, h, opElement("GetProperties",
		`ReturnAllProperties="true" ReturnErrorText="true"`, `<ItemIDs ItemName="A"/>`)))
	texts := map[xmlda.ErrorCode]string{}
	for _, e := range got.Errors {
		if _, dup := texts[e.ID]; dup {
			t.Errorf("%v is listed twice", e.ID)
		}
		texts[e.ID] = e.Text
	}
	if len(texts) != 2 || texts[xmlda.ErrWriteOnly] == "" || texts[xmlda.ErrAccessDenied] == "" {
		t.Errorf("Errors = %+v, want one entry with text for each of the two codes used", got.Errors)
	}
}

// outcomeWriter answers every item with the same outcome.
type outcomeWriter struct {
	res backend.Result[backend.WriteOutcome]
}

func (w outcomeWriter) Write(_ context.Context, items []backend.WriteRequestItem) ([]backend.Result[backend.WriteOutcome], error) {
	out := make([]backend.Result[backend.WriteOutcome], len(items))
	for i := range out {
		out[i] = w.res
	}
	return out, nil
}

// TestHandleWrite_SuccessCodeKeepsValue: "For non-critical exceptions the
// returned value is useful" (§2.6, p.21). The two ways a backend can
// report a clamped write must have the same result, and a critical code
// must still come without a value.
func TestHandleWrite_SuccessCodeKeepsValue(t *testing.T) {
	clampedTo := xmlda.NewInt32(100)
	vendor := xmlda.ErrorCode{QName: xmlda.QName{Space: "urn:vendor", Local: "S_ROUNDED"}}
	cases := map[string]struct {
		res       backend.Result[backend.WriteOutcome]
		want      xmlda.ErrorCode
		wantValue bool
	}{
		"S_CLAMP as ResultID": {backend.Result[backend.WriteOutcome]{ResultID: xmlda.SuccessClamp,
			Value: backend.WriteOutcome{Value: &clampedTo}}, xmlda.SuccessClamp, true},
		"Clamped flag": {backend.Result[backend.WriteOutcome]{
			Value: backend.WriteOutcome{Value: &clampedTo, Clamped: true}}, xmlda.SuccessClamp, true},
		"vendor success code": {backend.Result[backend.WriteOutcome]{ResultID: vendor,
			Value: backend.WriteOutcome{Value: &clampedTo}}, vendor, true},
		"error code": {backend.Result[backend.WriteOutcome]{ResultID: xmlda.ErrRange,
			Value: backend.WriteOutcome{Value: &clampedTo}}, xmlda.ErrRange, false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			// The outcomes are incomplete, so the item is read back; it
			// holds what the backend says it wrote.
			reader := newTestReader()
			reader.Set(backend.ItemRef{ItemName: "A"}, clampedTo)
			be := backend.Backend{Status: newTestStatus(), Reader: reader, Writer: outcomeWriter{tc.res}}
			h := newTestHandler(t, be, Config{}, nil)

			got := decodeResponse[wire.WriteResponse](t, postSOAP(t, h, writeRequestBody("A", "int", "1000", true))).RItemList.Items[0]
			if got.ResultID != tc.want {
				t.Errorf("ResultID %v, want %v", got.ResultID, tc.want)
			}
			switch {
			case tc.wantValue && (got.Value == nil || !got.Value.Equal(clampedTo)):
				t.Errorf("Value %v, want the 100 actually written", got.Value)
			case tc.wantValue && got.Quality == nil:
				t.Error("the value came without a quality")
			case !tc.wantValue && got.Value != nil:
				t.Errorf("a failed write returned the value %v", got.Value)
			}

			// Not asked for: still no value, and no quality either.
			got = decodeResponse[wire.WriteResponse](t, postSOAP(t, h, writeRequestBody("A", "int", "1000", false))).RItemList.Items[0]
			if got.Value != nil || (tc.wantValue && got.Quality != nil) {
				t.Errorf("ReturnValuesOnReply=false returned Value %v, Quality %v", got.Value, got.Quality)
			}
		})
	}
}

// miscountingBackend returns extra more (or, if negative, fewer) results
// than it was asked for, each a perfectly good one.
type miscountingBackend struct{ extra int }

func miscounted[T any](n, extra int) []backend.Result[T] {
	return make([]backend.Result[T], n+extra)
}

func (m miscountingBackend) Read(_ context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	out := miscounted[backend.ItemSample](len(items), m.extra)
	for i := range out {
		out[i].Value = backend.ItemSample{Value: xmlda.NewInt32(int32(i)), Quality: xmlda.NewGoodQuality()}
	}
	return out, nil
}

func (m miscountingBackend) Write(_ context.Context, items []backend.WriteRequestItem) ([]backend.Result[backend.WriteOutcome], error) {
	return miscounted[backend.WriteOutcome](len(items), m.extra), nil
}

func (m miscountingBackend) GetProperties(_ context.Context, reqs []backend.PropertyRequest) ([]backend.Result[[]backend.Property], error) {
	out := miscounted[[]backend.Property](len(reqs), m.extra)
	for i := range out {
		out[i].Value = []backend.Property{{ID: xmlda.PropDescription}}
	}
	return out, nil
}

func newLoggedHandler(t *testing.T, be backend.Backend) (*Handler, *recordingLogger) {
	t.Helper()
	log := &recordingLogger{}
	h, err := New(Deps{Backend: be, Logger: log}, Config{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Shutdown(context.Background()) })
	return h, log
}

func errorLines(log *recordingLogger) []string {
	var out []string
	for _, l := range log.Lines() {
		if strings.HasPrefix(l, "ERROR ") {
			out = append(out, l)
		}
	}
	return out
}

// TestWrongResultCount_FailsEveryItem: with one result missing or one too
// many there is no telling which item any of them belongs to. Handing out
// the ones that are there puts a good-quality value on the wrong item.
func TestWrongResultCount_FailsEveryItem(t *testing.T) {
	const val = `<Value xsi:type="xsd:int">1</Value>`
	// The second item is refused by the server itself; that condition is
	// certain and must survive.
	badName := `ItemName="` + strings.Repeat("x", 2000) + `"`
	cases := map[string]struct {
		body    string
		results func(t *testing.T, r *http.Response) []xmlda.ErrorCode
	}{
		"Read": {
			opElement("Read", "", `<ItemList><Items ItemName="A"/><Items `+badName+`/><Items ItemName="B"/></ItemList>`),
			func(t *testing.T, r *http.Response) (codes []xmlda.ErrorCode) {
				for _, it := range decodeResponse[wire.ReadResponse](t, r).RItemList.Items {
					if it.Value != nil {
						t.Errorf("a value of unknown origin was delivered: %+v", it)
					}
					codes = append(codes, it.ResultID)
				}
				return codes
			},
		},
		"Write": {
			opElement("Write", `ReturnValuesOnReply="true"`, `<ItemList><Items ItemName="A">`+val+`</Items><Items `+
				badName+`>`+val+`</Items><Items ItemName="B">`+val+`</Items></ItemList>`),
			func(t *testing.T, r *http.Response) (codes []xmlda.ErrorCode) {
				for _, it := range decodeResponse[wire.WriteResponse](t, r).RItemList.Items {
					codes = append(codes, it.ResultID)
				}
				return codes
			},
		},
		"GetProperties": {
			opElement("GetProperties", `ReturnAllProperties="true"`, `<ItemIDs ItemName="A"/><ItemIDs `+badName+`/><ItemIDs ItemName="B"/>`),
			func(t *testing.T, r *http.Response) (codes []xmlda.ErrorCode) {
				for _, l := range decodeResponse[wire.GetPropertiesResponse](t, r).PropertyLists {
					if len(l.Properties) != 0 {
						t.Errorf("properties of unknown origin were delivered: %+v", l)
					}
					codes = append(codes, l.ResultID)
				}
				return codes
			},
		},
	}
	for op, tc := range cases {
		for name, extra := range map[string]int{"one missing": -1, "one too many": 1, "none": -2} {
			t.Run(op+"/"+name, func(t *testing.T) {
				b := miscountingBackend{extra}
				h, log := newLoggedHandler(t, backend.Backend{Status: newTestStatus(), Reader: b, Writer: b, Properties: b})
				got := tc.results(t, postSOAP(t, h, tc.body))
				if len(got) != 3 || got[0] != xmlda.ErrFail || got[1] != xmlda.ErrInvalidItemName || got[2] != xmlda.ErrFail {
					t.Errorf("results %v, want E_FAIL, E_INVALIDITEMNAME, E_FAIL", got)
				}
				lines := errorLines(log)
				if len(lines) != 1 || !strings.Contains(lines[0], "wrong number of results") ||
					!strings.HasSuffix(lines[0], fmt.Sprintf("operation %s requested 2 returned %d", op, 2+extra)) {
					t.Errorf("want one error line naming %s and both counts, got %v", op, lines)
				}
			})
		}
	}
}

// failingBackend fails every operation as a whole.
type failingBackend struct{ err error }

func (f failingBackend) Read(context.Context, []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	return nil, f.err
}

func (f failingBackend) Write(context.Context, []backend.WriteRequestItem) ([]backend.Result[backend.WriteOutcome], error) {
	return nil, f.err
}

func (f failingBackend) Browse(context.Context, backend.BrowseRequest) (backend.BrowseResult, error) {
	return backend.BrowseResult{}, f.err
}

func (f failingBackend) GetProperties(context.Context, []backend.PropertyRequest) ([]backend.Result[[]backend.Property], error) {
	return nil, f.err
}

// localeFailingStatus fails with err for locale only, or always if locale
// is "*".
type localeFailingStatus struct {
	*testStatus
	locale string
	err    error
}

func (s localeFailingStatus) GetStatus(ctx context.Context) (backend.ServerStatus, error) {
	locale, _ := backend.LocaleFromContext(ctx)
	if s.locale == "*" || (s.locale != "" && s.locale == locale) {
		return backend.ServerStatus{}, s.err
	}
	return s.testStatus.GetStatus(ctx)
}

// TestBackendError_IsLoggedForTheOperator: the client only ever sees the
// generic text of the code, so the log is the one place the cause can be.
func TestBackendError_IsLoggedForTheOperator(t *testing.T) {
	cause := errors.New("PLC 7 unreachable")
	f := failingBackend{cause}
	cases := []struct{ name, op, body, failLocale string }{
		{"Read", "Read", readRequestBody([]string{"A"}), ""},
		{"Write", "Write", writeRequestBody("A", "int", "1", false), ""},
		{"Browse", "Browse", browseRequestBody(), ""},
		{"GetProperties", "GetProperties", getPropertiesRequestBody("A"), ""},
		{"Subscribe", "Subscribe", subscribeRequestBody("A", "h", true), ""},
		{"state check", "Read", readRequestBody([]string{"A"}), "*"},
		{"GetStatus with locale", "GetStatus", opElement("GetStatus", `LocaleID="en-US"`, ""), "en-US"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, log := newLoggedHandler(t, backend.Backend{
				Status: localeFailingStatus{newTestStatus(), tc.failLocale, cause},
				Reader: f, Writer: f, Browser: f, Properties: f})
			raw := readBody(t, postSOAP(t, h, tc.body))
			if !strings.Contains(raw, "E_FAIL") || strings.Contains(raw, "PLC 7") {
				t.Errorf("want an E_FAIL fault without the cause, got %s", raw)
			}
			lines := errorLines(log)
			if len(lines) != 1 || !strings.Contains(lines[0], "PLC 7 unreachable") || !strings.Contains(lines[0], tc.op) {
				t.Errorf("want one error line with the operation and the cause, got %v", lines)
			}
		})
	}
	t.Run("client gone", func(t *testing.T) {
		c := failingBackend{context.Canceled}
		h, log := newLoggedHandler(t, backend.Backend{Status: newTestStatus(), Reader: c})
		postSOAP(t, h, readRequestBody([]string{"A"}))
		if lines := errorLines(log); len(lines) != 0 {
			t.Errorf("a client hanging up is not a backend failure: %v", lines)
		}
	})
}

// TestInvalidServerState_IsTreatedAsFailed: §3.1.7 enumerates six states.
// Another value is schema-invalid on the wire, and compared as is it
// passes every state check: a server that reported "Failed" kept serving.
func TestInvalidServerState_IsTreatedAsFailed(t *testing.T) {
	be, st, r := newRWBackend(t)
	r.Set(backend.ItemRef{ItemName: "A"}, xmlda.NewInt32(1))
	log := &recordingLogger{}
	h, err := New(Deps{Backend: be, Logger: log}, Config{StatusCacheTTL: -1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Shutdown(context.Background()) })
	read := func() *http.Response { return postSOAP(t, h, readRequestBody([]string{"A"})) }

	st.SetState("Running")
	if f := decodeFault(t, read()); f == nil || f.Code.Local != "E_SERVERSTATE" {
		t.Errorf("Read: got %+v, want E_SERVERSTATE", f)
	}
	for _, attrs := range []string{"", `LocaleID="en-US"`} {
		got := decodeResponse[wire.GetStatusResponse](t, postSOAP(t, h, opElement("GetStatus", attrs, "")))
		if got.Result.ServerState != xmlda.ServerStateFailed {
			t.Errorf("GetStatus %s: ServerState %q, want %q", attrs, got.Result.ServerState, xmlda.ServerStateFailed)
		}
	}
	if lines := errorLines(log); len(lines) != 1 || !strings.Contains(lines[0], "Running") {
		t.Errorf("want one error line naming the value, however many requests: %v", lines)
	}

	// Every state of the enumeration passes unchanged, and a relapse is
	// worth a new line.
	for _, s := range []xmlda.ServerState{"running", "failed", "noConfig", "suspended", "test", "commFault"} {
		st.SetState(s)
		if got := decodeResponse[wire.GetStatusResponse](t, postSOAP(t, h, getStatusRequestBody("c"))); got.Result.ServerState != s {
			t.Errorf("state %q was reported as %q", s, got.Result.ServerState)
		}
	}
	st.SetState("Running")
	read()
	if lines := errorLines(log); len(lines) != 2 {
		t.Errorf("want a second line after the state had been valid in between: %v", lines)
	}
}

// TestGetStatus_MissingStartTimeAndVersion: §3.2.2 requires "valid values
// for all of the items". The year 1 is not when any server was started,
// and it is what a backend that forgets StartTime used to publish.
func TestGetStatus_MissingStartTimeAndVersion(t *testing.T) {
	for name, tc := range map[string]struct {
		status    backend.ServerStatus
		wantStart time.Time
		wantLog   []string
	}{
		"complete": {backend.ServerStatus{StartTime: testEpoch.Add(-time.Hour), ProductVersion: "1.2.3"},
			testEpoch.Add(-time.Hour), nil},
		"no StartTime": {backend.ServerStatus{ProductVersion: "1.2.3"}, testEpoch, []string{"ERROR", "StartTime"}},
		"no ProductVersion": {backend.ServerStatus{StartTime: testEpoch.Add(-time.Hour)},
			testEpoch.Add(-time.Hour), []string{"WARN", "ProductVersion"}},
	} {
		t.Run(name, func(t *testing.T) {
			tc.status.State = xmlda.ServerStateRunning
			tc.status.SupportedLocaleIDs = []string{"en-US"}
			clk, log := clocktest.New(testEpoch), &recordingLogger{}
			h, err := New(Deps{Backend: backend.Backend{Status: fixedStatus(tc.status), Reader: newTestReader()},
				Clock: clk, Logger: log}, Config{})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = h.Shutdown(context.Background()) }()
			for range 3 {
				got := decodeResponse[wire.GetStatusResponse](t, postSOAP(t, h, getStatusRequestBody("c"))).Status
				if !got.StartTime.Equal(tc.wantStart) || got.ProductVersion != tc.status.ProductVersion {
					t.Errorf("StartTime %v, ProductVersion %q; want %v, %q", got.StartTime, got.ProductVersion, tc.wantStart, tc.status.ProductVersion)
				}
				clk.Advance(time.Hour) // the status cache expires, the start time must not move
			}
			lines := log.Lines()
			if tc.wantLog == nil {
				if len(lines) != 0 {
					t.Errorf("a complete status was complained about: %q", lines)
				}
				return
			}
			if len(lines) != 1 || !strings.HasPrefix(lines[0], tc.wantLog[0]) || !strings.Contains(lines[0], tc.wantLog[1]) {
				t.Errorf("log %q, want one %s line about %s", lines, tc.wantLog[0], tc.wantLog[1])
			}
		})
	}
}

type fixedStatus backend.ServerStatus

func (s fixedStatus) GetStatus(context.Context) (backend.ServerStatus, error) {
	return backend.ServerStatus(s), nil
}

// TestWrongResultCount_IsReportedAlikeEverywhere: Read, Write and
// GetProperties are checked in this package, the reads of a subscription in
// its own. Neither the client nor the operator should have to know that.
func TestWrongResultCount_IsReportedAlikeEverywhere(t *testing.T) {
	const val = `<Value xsi:type="xsd:int">1</Value>`
	line := func(op string) string {
		return "ERROR backend returned the wrong number of results; failing every item of the call operation " + op +
			" requested 2 returned 3"
	}
	b := miscountingBackend{1}
	for op, inner := range map[string]string{
		"Read":          `<ItemList><Items ItemName="A"/><Items ItemName="B"/></ItemList>`,
		"Write":         `<ItemList><Items ItemName="A">` + val + `</Items><Items ItemName="B">` + val + `</Items></ItemList>`,
		"GetProperties": `<ItemIDs ItemName="A"/><ItemIDs ItemName="B"/>`,
		"Subscribe":     `<ItemList><Items ItemName="A"/><Items ItemName="B"/></ItemList>`,
	} {
		h, log := newLoggedHandler(t, backend.Backend{Status: newTestStatus(), Reader: b, Writer: b, Properties: b})
		raw := readBody(t, postSOAP(t, h, opElement(op, "", inner)))
		if n := strings.Count(raw, `ResultID="opc:E_FAIL"`); n != 2 {
			t.Errorf("%s: %d items with E_FAIL, want both: %s", op, n, raw)
		}
		if lines := errorLines(log); len(lines) != 1 || lines[0] != line(op) {
			t.Errorf("%s: log %q\nwant %q", op, lines, line(op))
		}
	}

	t.Run("poll", func(t *testing.T) {
		clk, r, log := clocktest.New(testEpoch), &engineReader{testReader: newTestReader()}, &recordingLogger{}
		r.Set(backend.ItemRef{ItemName: "A"}, xmlda.NewInt32(1))
		h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r}, Config{ReapInterval: time.Hour, DefaultSamplingRate: time.Second}, clk)
		h.subs = subscription.NewManager(h.backend, clk, log, nil, subscription.Config{ReapInterval: time.Hour})
		t.Cleanup(func() { _ = h.subs.Shutdown(context.Background()) })
		handle := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, opElement("Subscribe", "",
			`<ItemList><Items ItemName="A"/><Items ItemName="A"/></ItemList>`))).ServerSubHandle
		r.read = func(context.Context, int) (int, error) { return 1, nil }
		for range 3 { // logged when it begins, not on every poll
			clk.Advance(2 * time.Second)
		}
		raw, _ := refresh(t, h, handle, false)
		if n := strings.Count(raw, `ResultID="opc:E_FAIL"`); n != 2 {
			t.Errorf("%d items with E_FAIL, want both: %s", n, raw)
		}
		if lines := errorLines(log); len(lines) != 1 || lines[0] != line("SubscriptionPoll") {
			t.Errorf("log %q\nwant %q", lines, line("SubscriptionPoll"))
		}
	})
}

// TestProperties_ValueOnlyWithAUsableOutcome: a property follows the rule for
// items. With a code for a critical error, or one with neither prefix, which a
// backend must not use (§3.1.9, p.38), nothing says that its value is useful, and
// then the value is no reason for another code either.
func TestProperties_ValueOnlyWithAUsableOutcome(t *testing.T) {
	vendor := func(local string) xmlda.ErrorCode {
		return xmlda.ErrorCode{QName: xmlda.QName{Space: "urn:vendor", Local: local}}
	}
	for _, tc := range []struct {
		code  xmlda.ErrorCode
		value bool
	}{
		{xmlda.ErrorCode{}, true},
		{xmlda.SuccessClamp, true},
		{vendor("S_STALE"), true},
		{xmlda.ErrAccessDenied, false},
		{vendor("E_BROKEN"), false},
		{vendor("JUNK"), false},
	} {
		props := []backend.Property{
			{ID: xmlda.PropHighEU, Value: xmlda.NewFloat64(100), ResultID: tc.code},
			{ID: xmlda.PropLowEU, Value: xmlda.NewNil(xmlda.QName{Space: xmlda.XSDNamespace, Local: "double"}), ResultID: tc.code},
		}
		if !tc.value {
			props = append(props, backend.Property{ID: xmlda.PropDescription, Value: xmlda.NewString("\x01"), ResultID: tc.code})
		}
		h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: newTestReader(),
			Properties: &testProperties{props: map[backend.ItemRef][]backend.Property{{ItemName: "A"}: props}},
			Browser: &testBrowser{result: backend.BrowseResult{Elements: []backend.BrowseElement{
				{Name: "A", IsItem: true, Ref: &backend.ItemRef{ItemName: "A"}, Properties: props}}}},
		}, Config{}, nil)
		const all = `ReturnAllProperties="true" ReturnPropertyValues="true"`
		got := map[string][]wire.ItemProperty{}
		for _, l := range decodeResponse[wire.GetPropertiesResponse](t, postSOAP(t, h, opElement("GetProperties", all, `<ItemIDs ItemName="A"/>`))).PropertyLists {
			got["GetProperties"] = l.Properties
		}
		for _, e := range decodeResponse[wire.BrowseResponse](t, postSOAP(t, h, browseBody(all))).Elements {
			got["Browse"] = e.Properties
		}
		for _, op := range []string{"GetProperties", "Browse"} {
			if len(got[op]) != len(props) {
				t.Errorf("%s, %q: %d properties, want %d", op, tc.code.Local, len(got[op]), len(props))
			}
			for i, p := range got[op] {
				if p.ResultID != tc.code {
					t.Errorf("%s, %q: %v has the code %v", op, tc.code.Local, p.Name, p.ResultID)
				}
				if want := tc.value && i == 0; (p.Value != nil) != want {
					t.Errorf("%s, %q: %v has a value: %v, want %v", op, tc.code.Local, p.Name, p.Value != nil, want)
				}
			}
		}
	}
}
