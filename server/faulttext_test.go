package server

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// hookText is what the ErrorText hook of these tests answers.
func hookText(code xmlda.ErrorCode, locale string) string { return "[" + locale + "] " + code.Local }

// TestFaultText_IsLocalized: "The XML-DA server should also return the
// error text for the LocaleID specified in the request" (§2.6, p.21). That
// was done for the Errors of a response and for no fault.
func TestFaultText_IsLocalized(t *testing.T) {
	item := `<ItemList><Items ItemName="A">` + intValue + `</Items></ItemList>`
	past := `RequestDeadline="` + testEpoch.Format(time.RFC3339) + `"`
	options := func(attrs string) string { return `<Options LocaleID="LOCALE" ` + attrs + `/>` }
	long := strings.Repeat("x", 101)
	cases := map[string]struct {
		body   string
		state  xmlda.ServerState
		failed bool   // the backend fails with a FaultAccessDenied
		code   string // of the fault
		detail string // follows the text of the code
	}{
		"empty list":             {body: opElement("Read", "", options("")), code: "E_FAIL", detail: "at least one item is required"},
		"deadline (Read)":        {body: opElement("Read", "", options(past)+item), code: "E_TIMEDOUT"},
		"deadline (Write)":       {body: opElement("Write", "", options(past)+item), code: "E_TIMEDOUT"},
		"deadline (Subscribe)":   {body: opElement("Subscribe", "", options(past)+item), code: "E_TIMEDOUT"},
		"too many items":         {body: opElement("Write", "", options("")+`<ItemList>`+strings.Repeat(writeItem("A", intValue), 6)+`</ItemList>`), code: "E_OUTOFMEMORY", detail: "too many items in one Write request"},
		"over-long string":       {body: opElement("Read", `ItemPath="`+long+`"`, options("")+item), code: "E_OUTOFMEMORY", detail: "ItemPath is longer than the 100 bytes this server is configured to accept"},
		"filter":                 {body: opElement("Browse", `LocaleID="LOCALE" BrowseFilter="some"`, ""), code: "E_INVALIDFILTER"},
		"continuation point":     {body: opElement("Browse", `LocaleID="LOCALE" ContinuationPoint="x"`, ""), code: "E_INVALIDCONTINUATIONPOINT"},
		"not supported":          {body: opElement("GetProperties", `LocaleID="LOCALE"`, `<ItemIDs ItemName="A"/>`), code: "E_NOTSUPPORTED", detail: "GetProperties is not supported by this server"},
		"unknown subscription":   {body: opElement("SubscriptionPolledRefresh", "", options("")+`<ServerSubHandles>x</ServerSubHandles>`), code: "E_NOSUBSCRIPTION"},
		"server state":           {body: opElement("Read", "", options("")+item), state: xmlda.ServerStateFailed, code: "E_SERVERSTATE"},
		"backend (Read)":         {body: opElement("Read", "", options("")+item), failed: true, code: "E_ACCESS_DENIED"},
		"backend (Write)":        {body: opElement("Write", "", options("")+item), failed: true, code: "E_ACCESS_DENIED"},
		"backend (Browse)":       {body: opElement("Browse", `LocaleID="LOCALE"`, ""), failed: true, code: "E_ACCESS_DENIED"},
		"unknown operation":      {body: opElement("Reed", `LocaleID="LOCALE"`, ""), code: "E_NOTSUPPORTED"},
		"response over the size": {body: opElement("Read", "", options("")+`<ItemList><Items ItemName="big"/></ItemList>`), code: "E_OUTOFMEMORY", detail: "the response would be larger than the 5000 bytes this server is configured to send"},
	}
	for name, tc := range cases {
		for requested, want := range map[string]string{"de-DE": "de-DE", "de": "de-DE", "": "en-US", "fr-FR": "en-US"} {
			t.Run(name+"/"+requested, func(t *testing.T) {
				st := newTestStatus()
				st.SetLocales([]string{"en-US", "de-DE"})
				if tc.state != "" {
					st.SetState(tc.state)
				}
				r := newTestReader()
				r.Set(backend.ItemRef{ItemName: "big"}, xmlda.NewString(strings.Repeat("v", 6000)))
				be := backend.Backend{Status: st, Reader: r, Writer: echoWriter{}, Browser: &testBrowser{}}
				if tc.failed {
					f := failingBackend{&backend.BackendError{Fault: backend.FaultAccessDenied}}
					be.Reader, be.Writer, be.Browser = f, f, f
				}
				h := newTestHandler(t, be, Config{ErrorText: hookText, MaxItemsPerRequest: 5, MaxIdentifierLength: 100, MaxResponseBytes: 5000}, clocktest.New(testEpoch))
				// The locales are known once there has been a request, and the
				// unknown operation does not get as far as to ask for them.
				postSOAP(t, h, getStatusRequestBody("c"))
				f := decodeFault(t, postSOAP(t, h, strings.ReplaceAll(tc.body, "LOCALE", requested)))
				text := "[" + want + "] " + tc.code
				if tc.detail != "" {
					text += " " + tc.detail
				}
				if f == nil || f.Code.Local != tc.code || f.Text != text {
					t.Errorf("got %+v, want %s with the text %q", f, tc.code, text)
				}
			})
		}
	}

	// Faults about the document itself have a SOAP code and the text of the
	// parser; there is nothing in them the application could translate.
	be, _, _ := newRWBackend(t)
	h := newTestHandler(t, be, Config{ErrorText: hookText}, nil)
	if f := decodeFault(t, postSOAP(t, h, "<x")); f == nil || strings.Contains(f.Text, "[") {
		t.Errorf("malformed request: got %+v, want the parser's text", f)
	}
}

// TestFaultText_WithoutHook: the specific text alone, as before.
func TestFaultText_WithoutHook(t *testing.T) {
	be, _, _ := newRWBackend(t)
	h := newTestHandler(t, be, Config{ErrorText: standardTextHook}, nil)
	for name, h := range map[string]*Handler{"no hook": newTestHandler(t, be, Config{}, nil), "hook without a text of its own": h} {
		f := decodeFault(t, postSOAP(t, h, opElement("Read", "", "")))
		if f == nil || f.Text != "at least one item is required" {
			t.Errorf("%s: got %+v", name, f)
		}
	}
}

// standardTextHook is a hook that has nothing to add to the standard texts.
func standardTextHook(c xmlda.ErrorCode, _ string) string { return xmlda.StandardErrorText(c) }

// TestFaultText_PanickingHook: the answer to a panic is a fault, whose text
// comes from the hook that panicked.
func TestFaultText_PanickingHook(t *testing.T) {
	be, _, _ := newRWBackend(t)
	h := newTestHandler(t, be, Config{ErrorText: func(xmlda.ErrorCode, string) string { panic("no text") }}, nil)
	for name, body := range map[string]string{"in a response": readRequestBody([]string{"unknown"}), "in a fault": opElement("Read", "", "")} {
		if f := decodeFault(t, postSOAP(t, h, body)); f == nil || f.Code.Local != "E_FAIL" || f.Text == "" {
			t.Errorf("%s: got %+v, want E_FAIL", name, f)
		}
	}
}

// TestVendorCode_AlwaysHasAText: "For each OPCError there will be a Text
// element" (§3.1.9, p.37), whether or not the application supplies one.
func TestVendorCode_AlwaysHasAText(t *testing.T) {
	vendorFault := xmlda.ErrorCode{QName: xmlda.QName{Space: "urn:vendor", Local: "E_CLOSED"}}
	for name, hook := range map[string]func(xmlda.ErrorCode, string) string{"no hook": nil, "hook without a text": standardTextHook} {
		t.Run(name, func(t *testing.T) {
			h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: conditionBackend{}}, Config{ErrorText: hook}, nil)
			got := decodeResponse[xmlda.ReadResponse](t, postSOAP(t, h, readRequestBody([]string{"vendor error", "vendor success"})))
			if len(got.Errors) != 2 {
				t.Fatalf("Errors %+v, want 2", got.Errors)
			}
			for _, e := range got.Errors {
				failed := strings.Contains(e.Text, "error")
				if !strings.Contains(e.Text, e.ID.Local) || failed != e.ID.IsError() {
					t.Errorf("%v has the text %q", e.ID, e.Text)
				}
			}

			// The same for a fault; RequiresFault may choose any code.
			h = newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: conditionBackend{}}, Config{ErrorText: hook,
				RequiresFault: func(string, xmlda.ServerState) (bool, xmlda.ErrorCode) { return true, vendorFault }}, nil)
			if f := decodeFault(t, postSOAP(t, h, readRequestBody([]string{"A"}))); f == nil || f.Code.Local != "E_CLOSED" || !strings.Contains(f.Text, "E_CLOSED") {
				t.Errorf("fault %+v, want E_CLOSED with a text", f)
			}
		})
	}
}

// TestCodeWithoutNamespace_IsLoggedOnce: vendor codes "must be qualified
// with a vendor-specific namespace" (§3.1.9, p.38). Without one a client
// takes the code for one of OPC's. The code is passed on all the same.
func TestCodeWithoutNamespace_IsLoggedOnce(t *testing.T) {
	odd := func(name string) xmlda.ErrorCode { return xmlda.ErrorCode{QName: xmlda.QName{Local: name}} }
	be := backend.Backend{Status: newTestStatus(),
		Reader: funcReader(func(_ context.Context, items []backend.ReadRequestItem) (readResults, error) {
			return readResults{{ResultID: odd("E_READ")}}, nil
		}),
		Writer: outcomeWriter{backend.Result[backend.WriteOutcome]{ResultID: odd("E_WRITE")}},
		Properties: &testProperties{props: map[backend.ItemRef][]backend.Property{
			{ItemName: "A"}: {{ID: xmlda.PropValue, ResultID: odd("E_PROPERTY")}}}},
	}
	h, log := newLoggedHandler(t, be)
	for range 3 {
		if raw := readBody(t, postSOAP(t, h, readRequestBody([]string{"A"}))); !strings.Contains(raw, `ResultID="E_READ"`) {
			t.Fatalf("the code was not passed on: %s", raw)
		}
		postSOAP(t, h, writeRequestBody("A", "int", "1", false))
		postSOAP(t, h, getPropertiesRequestBody("A"))
	}
	lines := log.Lines()
	for _, code := range []string{"E_READ", "E_WRITE", "E_PROPERTY"} {
		n := 0
		for _, l := range lines {
			if strings.HasPrefix(l, "WARN ") && strings.HasSuffix(l, "code "+code) {
				n++
			}
		}
		if n != 1 {
			t.Errorf("%s was logged %d times, want once: %q", code, n, lines)
		}
	}
	if len(lines) != 3 {
		t.Errorf("%d log lines, want 3: %q", len(lines), lines)
	}

	// However many a backend makes up, neither the log nor the memory of
	// what was logged grows with them.
	log.lines = nil
	for i := range 10 * maxLoggedCodes {
		h.noteCode(odd("E_" + strings.Repeat("x", i)))
	}
	if n := len(log.Lines()); n > maxLoggedCodes || len(h.loggedCodes) > maxLoggedCodes {
		t.Errorf("%d lines logged and %d codes kept, want at most %d", n, len(h.loggedCodes), maxLoggedCodes)
	}
}

// TestRevisedLocaleID_IsTheLocaleUsed: "the server should set the
// RevisedLocaleID ... to indicate what locale was actually used if it
// differs from the requested locale" (§2.4, p.11). A server that lists
// German but has only the built-in English texts does not answer in German.
func TestRevisedLocaleID_IsTheLocaleUsed(t *testing.T) {
	german := func(code xmlda.ErrorCode, locale string) string {
		if locale == "de-DE" && code == xmlda.ErrUnknownItemName {
			return "Unbekannt"
		}
		return xmlda.StandardErrorText(code)
	}
	both := []string{"de-DE", "en-US"}
	for name, tc := range map[string]struct {
		hook      func(xmlda.ErrorCode, string) string
		supported []string
		requested string
		items     []string
		want      string
	}{
		"text in German":         {german, both, "de-DE", []string{"unknown"}, "de-DE"},
		"one text in German":     {german, both, "de-DE", []string{"unknown", "vendor error"}, "de-DE"},
		"no German text for it":  {german, both, "de-DE", []string{"vendor error"}, "en-US"},
		"no hook":                {nil, both, "de-DE", []string{"unknown"}, "en-US"},
		"no text at all":         {nil, both, "de-DE", []string{"fine"}, "de-DE"},
		"English not listed":     {nil, []string{"de-DE"}, "de-DE", []string{"unknown"}, "en"},
		"English requested":      {nil, []string{"de-DE", "en-GB"}, "en-GB", []string{"unknown"}, "en-GB"},
		"no locales":             {nil, nil, "de-DE", []string{"unknown"}, ""},
		"none requested":         {nil, both, "", []string{"unknown"}, "de-DE"}, // "must return its default locale"
		"invariant locale first": {nil, []string{"en-US", ""}, "", []string{"fine"}, "en-US"},
	} {
		t.Run(name, func(t *testing.T) {
			st := newTestStatus()
			st.SetLocales(tc.supported)
			b := conditionBackend{}
			h := newTestHandler(t, backend.Backend{Status: st, Reader: b, Writer: b,
				Properties: funcProperties(func(reqs []backend.PropertyRequest) []backend.Result[[]backend.Property] {
					out := make([]backend.Result[[]backend.Property], len(reqs))
					for i, r := range reqs {
						out[i].ResultID = b.sample(r.Ref.ItemName).ResultID
					}
					return out
				})}, Config{ErrorText: tc.hook}, nil)
			var items, ids strings.Builder
			for _, n := range tc.items {
				items.WriteString(writeItem(n, intValue))
				ids.WriteString(`<ItemIDs ItemName="` + n + `"/>`)
			}
			list := `<Options LocaleID="` + tc.requested + `"/><ItemList>` + items.String() + `</ItemList>`
			check := func(op, got string) {
				t.Helper()
				if got != tc.want {
					t.Errorf("%s: RevisedLocaleID %q, want %q", op, got, tc.want)
				}
			}
			check("Read", decodeResponse[xmlda.ReadResponse](t, postSOAP(t, h, opElement("Read", "", list))).Result.RevisedLocaleID)
			check("Write", decodeResponse[xmlda.WriteResponse](t, postSOAP(t, h, opElement("Write", "", list))).Result.RevisedLocaleID)
			check("Subscribe", decodeResponse[xmlda.SubscribeResponse](t, postSOAP(t, h, opElement("Subscribe", "", list))).Result.RevisedLocaleID)
			check("GetProperties", decodeResponse[xmlda.GetPropertiesResponse](t, postSOAP(t, h, opElement("GetProperties",
				`ReturnErrorText="true" LocaleID="`+tc.requested+`"`, ids.String()))).Result.RevisedLocaleID)
		})
	}
}

type funcProperties func([]backend.PropertyRequest) []backend.Result[[]backend.Property]

func (f funcProperties) GetProperties(_ context.Context, reqs []backend.PropertyRequest) ([]backend.Result[[]backend.Property], error) {
	return f(reqs), nil
}
