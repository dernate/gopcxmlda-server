package server

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/internal/soap"
	"github.com/dernate/gopcxmlda-server/internal/wire"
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
		failed bool   // the backend fails with E_ACCESS_DENIED
		code   string // of the fault
		detail string // follows the text of the code
	}{
		"empty list":      {body: opElement("Read", "", options("")), code: "E_FAIL", detail: "at least one item is required"},
		"deadline (Read)": {body: opElement("Read", "", options(past)+item), code: "E_TIMEDOUT"},
		"deadline (Write)": {body: opElement("Write", "", options(past)+item), code: "E_TIMEDOUT",
			detail: "The operation did not complete within the allowed time. The items were not written."},
		"deadline (Subscribe)":   {body: opElement("Subscribe", "", options(past)+item), code: "E_TIMEDOUT"},
		"too many items":         {body: opElement("Write", "", options("")+`<ItemList>`+strings.Repeat(writeItem("A", intValue), 6)+`</ItemList>`), code: "E_OUTOFMEMORY", detail: "too many <Items> in one Write request (maximum 5)"},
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
					f := failingBackend{&backend.Error{Code: xmlda.ErrAccessDenied}}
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

// TestErrorText_PanickingHook: a text that cannot be had costs the text.
// The result stands, above all that of a Write: the items are written by the
// time anybody asks for texts.
func TestErrorText_PanickingHook(t *testing.T) {
	st := newTestStatus()
	st.SetLocales([]string{"de-DE"})
	h, log := newLoggedHandler(t, backend.Backend{Status: st, Reader: conditionBackend{}, Writer: conditionBackend{}})
	h.cfg.ErrorText = func(xmlda.ErrorCode, string) string { panic("no text") }
	list := `<ItemList>` + writeItem("fine", intValue) + writeItem("unknown", intValue) + `</ItemList>`
	check := func(op string, items []wire.ItemValue, errs wire.Errors) {
		t.Helper()
		if got := itemByHandle(t, items, "fine").ResultID; !got.IsZero() {
			t.Errorf("%s: the good item reports %v", op, got)
		}
		if got := itemByHandle(t, items, "unknown").ResultID; got != xmlda.ErrUnknownItemName {
			t.Errorf("%s: the unknown item reports %v", op, got)
		}
		if len(errs) != 1 || errs[0].Text != xmlda.StandardErrorText(xmlda.ErrUnknownItemName) {
			t.Errorf("%s: Errors %+v, want the built-in text", op, errs)
		}
		if logged := strings.Join(log.Lines(), "\n"); !strings.Contains(logged, "panic recovered") || !strings.Contains(logged, "no text") {
			t.Errorf("%s: the panic was not logged: %s", op, logged)
		}
		log.lines = nil
	}
	read := decodeResponse[wire.ReadResponse](t, postSOAP(t, h, opElement("Read", "", list)))
	check("Read", read.RItemList.Items, read.Errors)
	write := decodeResponse[wire.WriteResponse](t, postSOAP(t, h, opElement("Write", "", list)))
	check("Write", write.RItemList.Items, write.Errors)

	if f := decodeFault(t, postSOAP(t, h, opElement("Read", "", ""))); f == nil || f.Code.Local != "E_FAIL" || f.Text != "at least one item is required" {
		t.Errorf("fault %+v, want the one there would be without a hook", f)
	}
}

// TestVendorCode_AlwaysHasAText: "For each OPCError there will be a Text
// element" (§3.1.9, p.37), whether or not the application supplies one.
func TestVendorCode_AlwaysHasAText(t *testing.T) {
	vendorFault := xmlda.ErrorCode{QName: xmlda.QName{Space: "urn:vendor", Local: "E_CLOSED"}}
	for name, hook := range map[string]func(xmlda.ErrorCode, string) string{"no hook": nil, "hook without a text": standardTextHook} {
		t.Run(name, func(t *testing.T) {
			h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: conditionBackend{}}, Config{ErrorText: hook}, nil)
			got := decodeResponse[wire.ReadResponse](t, postSOAP(t, h, readRequestBody([]string{"vendor error", "vendor success"})))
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

	// The item of a GetProperties has a code as well.
	log.lines = nil
	h.backend.Properties = funcProperties(func([]backend.PropertyRequest) []backend.Result[[]backend.Property] {
		return []backend.Result[[]backend.Property]{{ResultID: odd("E_ITEM")}}
	})
	postSOAP(t, h, getPropertiesRequestBody("A"))
	if lines := log.Lines(); len(lines) != 1 || !strings.HasSuffix(lines[0], "code E_ITEM") {
		t.Errorf("logged %q, want E_ITEM once", lines)
	}

	// However many a backend makes up, neither the log nor the memory of
	// what was logged grows with them.
	log.lines = nil
	for i := range 10 * maxLogged {
		h.noteCode(odd("E_" + strings.Repeat("x", i)))
	}
	if n := len(log.Lines()); n > maxLogged || len(h.loggedCodes.seen) > maxLogged {
		t.Errorf("%d lines logged and %d codes kept, want at most %d", n, len(h.loggedCodes.seen), maxLogged)
	}
}

// TestRevisedLocaleID_IsTheNegotiatedLocale: the locale selected for the
// request (§2.4, p.11), and nothing else. A client that sees another one
// takes its locale for unsupported, so it must not come and go with the
// items of a request, and it must be one that GetStatus lists.
func TestRevisedLocaleID_IsTheNegotiatedLocale(t *testing.T) {
	german := func(xmlda.ErrorCode, string) string { return "Fehler" }
	both := []string{"de-DE", "en-US"}
	const none = "none"
	for name, tc := range map[string]struct {
		hook      func(xmlda.ErrorCode, string) string
		supported []string
		requested string // or none
		want      string
	}{
		"text in German":         {german, both, "de-DE", "de-DE"},
		"no hook":                {nil, both, "de-DE", "de-DE"},
		"nothing from the hook":  {standardTextHook, both, "de-DE", "de-DE"},
		"English not listed":     {nil, []string{"de-DE"}, "de-DE", "de-DE"},
		"not supported":          {nil, both, "fr-FR", "de-DE"},
		"no locales":             {nil, nil, "de-DE", ""},
		"none requested":         {nil, both, none, "de-DE"}, // "must return its default locale"
		"none, invariant listed": {nil, []string{"en-US", ""}, none, "en-US"},
		"invariant":              {nil, []string{"en-US", ""}, "", ""},
		"invariant, unsupported": {nil, both, "", "de-DE"},
	} {
		for _, items := range [][]string{{"fine"}, {"fine", "unknown"}, {"vendor error"}} {
			for _, errorText := range []string{"true", "false"} {
				t.Run(name+"/"+strings.Join(items, "+")+"/ReturnErrorText="+errorText, func(t *testing.T) {
					st := newTestStatus()
					st.SetLocales(tc.supported)
					b := conditionBackend{}
					h := newTestHandler(t, backend.Backend{Status: st, Reader: b, Writer: b, Browser: &testBrowser{},
						Properties: funcProperties(func(reqs []backend.PropertyRequest) []backend.Result[[]backend.Property] {
							out := make([]backend.Result[[]backend.Property], len(reqs))
							for i, r := range reqs {
								out[i].ResultID = b.sample(r.Ref.ItemName).ResultID
							}
							return out
						})}, Config{ErrorText: tc.hook}, nil)
					var list, ids strings.Builder
					for _, n := range items {
						list.WriteString(writeItem(n, intValue))
						ids.WriteString(`<ItemIDs ItemName="` + n + `"/>`)
					}
					attrs := `ReturnErrorText="` + errorText + `"`
					if tc.requested != none {
						attrs += ` LocaleID="` + tc.requested + `"`
					}
					body := `<Options ` + attrs + `/><ItemList>` + list.String() + `</ItemList>`
					check := func(op, got string) {
						t.Helper()
						if got != tc.want {
							t.Errorf("%s: RevisedLocaleID %q, want %q", op, got, tc.want)
						}
					}
					check("Read", decodeResponse[wire.ReadResponse](t, postSOAP(t, h, opElement("Read", "", body))).Result.RevisedLocaleID)
					check("Write", decodeResponse[wire.WriteResponse](t, postSOAP(t, h, opElement("Write", "", body))).Result.RevisedLocaleID)
					sub := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, opElement("Subscribe", `ReturnValuesOnReply="true"`, body)))
					check("Subscribe", sub.Result.RevisedLocaleID)
					if sub.ServerSubHandle != "" {
						check("SubscriptionPolledRefresh", decodeResponse[wire.SubscriptionPolledRefreshResponse](t, postSOAP(t, h, opElement("SubscriptionPolledRefresh",
							`ReturnAllItems="true"`, `<Options `+attrs+`/><ServerSubHandles>`+sub.ServerSubHandle+`</ServerSubHandles>`))).Result.RevisedLocaleID)
					}
					check("Browse", decodeResponse[wire.BrowseResponse](t, postSOAP(t, h, opElement("Browse", attrs, ""))).Result.RevisedLocaleID)
					check("GetProperties", decodeResponse[wire.GetPropertiesResponse](t, postSOAP(t, h, opElement("GetProperties", attrs, ids.String()))).Result.RevisedLocaleID)
				})
			}
		}
	}
}

// TestErrorText_InvariantLocale: LocaleID="" is not the same request as no
// LocaleID (§2.4, p.11), for the texts of results and of all kinds of faults.
func TestErrorText_InvariantLocale(t *testing.T) {
	st := newTestStatus()
	st.SetLocales([]string{"de-DE", ""})
	h := newTestHandler(t, backend.Backend{Status: st, Reader: newTestReader()},
		Config{ErrorText: func(_ xmlda.ErrorCode, locale string) string { return "locale<" + locale + ">" }, MaxItemsPerRequest: 1, MaxIdentifierLength: 100}, nil)
	postSOAP(t, h, opElement("GetStatus", "", "")) // makes the locales known
	const items = `<ItemList><Items ItemName="unknown"/></ItemList>`
	for name, body := range map[string]func(locale string) string{
		"result":             func(l string) string { return opElement("Read", "", `<Options `+l+`/>`+items) },
		"fault for a limit":  func(l string) string { return opElement("Read", "", `<Options `+l+`/>`+items+items) },
		"fault for a Browse": func(l string) string { return opElement("Browse", l, "") },
		"refused document": func(l string) string {
			return opElement("Read", "", `<Options `+l+`/>`+strings.Replace(items, "<Items ", `<Items xmlns:q="`+strings.Repeat("n", 101)+`" `, 1))
		},
	} {
		for attr, want := range map[string]string{"": "de-DE", `LocaleID=""`: "", `LocaleID="de-DE"`: "de-DE"} {
			raw := string(readBody(t, postSOAP(t, h, body(attr))))
			if !strings.Contains(raw, "locale&lt;"+want+"&gt;") {
				t.Errorf("%s, %q: want the text for locale %q in %s", name, attr, want, raw)
			}
		}
	}
}

// TestMissingErrorText_IsLoggedOnce: only the operator can do something
// about texts that are in English although the server offers other locales.
func TestMissingErrorText_IsLoggedOnce(t *testing.T) {
	partly := func(code xmlda.ErrorCode, locale string) string {
		if locale == "de-DE" {
			return "Fehler"
		}
		return xmlda.StandardErrorText(code)
	}
	for name, tc := range map[string]struct {
		hook func(xmlda.ErrorCode, string) string
		want []string // locales
	}{
		"no hook":              {nil, []string{"de-DE", "fr-FR"}},
		"hook for one of them": {partly, []string{"fr-FR"}},
	} {
		t.Run(name, func(t *testing.T) {
			st := newTestStatus()
			st.SetLocales([]string{"en-US", "de-DE", "fr-FR"})
			h, log := newLoggedHandler(t, backend.Backend{Status: st, Reader: conditionBackend{}})
			h.cfg.ErrorText = tc.hook
			for range 2 {
				for _, locale := range []string{"", "en-US", "de-DE", "fr-FR"} {
					options := `<Options LocaleID="` + locale + `"/>`
					postSOAP(t, h, opElement("Read", "", options+`<ItemList><Items ItemName="unknown"/></ItemList>`))
					postSOAP(t, h, opElement("Read", "", options)) // a fault
				}
			}
			lines := log.Lines()
			if len(lines) != len(tc.want) {
				t.Fatalf("logged %q, want one line for each of %v", lines, tc.want)
			}
			for i, locale := range tc.want {
				if !strings.HasPrefix(lines[i], "WARN ") || !strings.Contains(lines[i], "Config.ErrorText") || !strings.HasSuffix(lines[i], "locale "+locale) {
					t.Errorf("logged %q, want a warning about %s", lines[i], locale)
				}
			}
		})
	}
}

type funcProperties func([]backend.PropertyRequest) []backend.Result[[]backend.Property]

func (f funcProperties) GetProperties(_ context.Context, reqs []backend.PropertyRequest) ([]backend.Result[[]backend.Property], error) {
	return f(reqs), nil
}

// TestFaultText_StatesItsLanguage: SOAP 1.2 requires xml:lang on the text of
// a fault (Part 1, §5.4.2.1). It is that of the text, which is not always
// that of the reply.
func TestFaultText_StatesItsLanguage(t *testing.T) {
	german := func(code xmlda.ErrorCode, locale string) string {
		if locale == "de-DE" && code == xmlda.ErrFail {
			return "Fehler"
		}
		return ""
	}
	st := newTestStatus()
	st.SetLocales([]string{"en-US", "de-DE"})
	for name, tc := range map[string]struct {
		hook               func(xmlda.ErrorCode, string) string
		op, locale, expect string
	}{
		"text of the hook":        {german, "Read", "de", `xml:lang="de-DE">Fehler at least`},
		"hook has none for it":    {german, "Reed", "de-DE", `xml:lang="en">The requested operation`},
		"hook has none in French": {german, "Read", "fr-FR", `xml:lang="en">at least`},
		"no hook":                 {nil, "Read", "de-DE", `xml:lang="en">at least`},
		"hook in English":         {hookText, "Read", "en-US", `xml:lang="en-US">[en-US] E_FAIL`},
	} {
		t.Run(name, func(t *testing.T) {
			h := newTestHandler(t, backend.Backend{Status: st, Reader: newTestReader()}, Config{ErrorText: tc.hook}, nil)
			postSOAP(t, h, getStatusRequestBody("c")) // the locales are known from here on
			body := opElement(tc.op, "", `<Options LocaleID="`+tc.locale+`"/>`)
			if raw := readBody(t, postSOAP(t, h, strings.ReplaceAll(body, soap.NS11, soap.NS12))); !strings.Contains(raw, tc.expect) {
				t.Errorf("want %s in %s", tc.expect, raw)
			}
		})
	}

	// Before the first status nobody knows the locales; the hook is asked
	// with the tag that says so. "" is the ID of the invariant locale.
	h := newTestHandler(t, backend.Backend{Status: st, Reader: newTestReader()}, Config{ErrorText: hookText}, nil)
	if raw := readBody(t, postSOAP(t, h, strings.ReplaceAll(opElement("Reed", "", ""), soap.NS11, soap.NS12))); !strings.Contains(raw, `xml:lang="und">[und] E_NOTSUPPORTED`) {
		t.Errorf("without locales: %s", raw)
	}
}

// TestRevisedLocaleID_InvariantIsNamed: with the invariant locale as the
// default, a client whose locale is not supported got no RevisedLocaleID,
// which means that it was. The ID of the invariant locale is the empty string
// (§2.4, p.11), and that is what the attribute has to say.
func TestRevisedLocaleID_InvariantIsNamed(t *testing.T) {
	for _, tc := range []struct {
		supported []string
		attr      string
		want      string // "" for no attribute
	}{
		{[]string{"", "en-US"}, `LocaleID="de-DE"`, `RevisedLocaleID=""`},
		{[]string{"", "en-US"}, `LocaleID="en-US"`, `RevisedLocaleID="en-US"`},
		{[]string{"", "en-US"}, `LocaleID=""`, ""},
		{[]string{"", "en-US"}, "", ""},
		{nil, `LocaleID="de-DE"`, ""},
	} {
		st := newTestStatus()
		st.SetLocales(tc.supported)
		r := newTestReader()
		r.Set(backend.ItemRef{ItemName: "A"}, xmlda.NewInt32(1))
		h := newTestHandler(t, backend.Backend{Status: st, Reader: r, Browser: &testBrowser{}}, Config{}, nil)
		options := `<Options ` + tc.attr + `/>`
		for op, body := range map[string]string{
			"GetStatus": opElement("GetStatus", tc.attr, ""),
			"Browse":    opElement("Browse", tc.attr, ""),
			"Read":      opElement("Read", "", options+`<ItemList><Items ItemName="A"/></ItemList>`),
		} {
			raw := string(readBody(t, postSOAP(t, h, body)))
			if n := strings.Count(raw, "RevisedLocaleID"); (n == 0) != (tc.want == "") || !strings.Contains(raw, tc.want) {
				t.Errorf("%s with %q, supported %q: want %q in %s", op, tc.attr, tc.supported, tc.want, raw)
			}
		}
	}
}
