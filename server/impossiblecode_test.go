package server

import (
	"context"
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock"
	"github.com/dernate/gopcxmlda-server/internal/soap"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// codeBackend answers with result codes. The codes of items and properties are
// in read and write; err is what every call returns if it is not nil.
type codeBackend struct {
	read, write xmlda.ErrorCode
	err         error
}

func (b codeBackend) Read(_ context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	out := make([]backend.Result[backend.ItemSample], len(items))
	for i, it := range items {
		out[i].Value = backend.ItemSample{Value: xmlda.NewInt32(7), Quality: xmlda.NewGoodQuality(), Timestamp: testEpoch}
		if it.Ref.ItemName == "bad" {
			out[i].ResultID = b.read
		}
	}
	return out, b.err
}

func (b codeBackend) Write(_ context.Context, items []backend.WriteRequestItem) ([]backend.Result[backend.WriteOutcome], error) {
	out := make([]backend.Result[backend.WriteOutcome], len(items))
	for i, it := range items {
		if it.Ref.ItemName == "bad" {
			out[i].ResultID = b.write
		}
	}
	return out, b.err
}

func (b codeBackend) GetProperties(_ context.Context, reqs []backend.PropertyRequest) ([]backend.Result[[]backend.Property], error) {
	out := make([]backend.Result[[]backend.Property], len(reqs))
	for i, r := range reqs {
		out[i].Value = b.properties()
		if r.Ref.ItemName == "bad" {
			out[i].ResultID = b.read
		}
	}
	return out, b.err
}

func (b codeBackend) Browse(context.Context, backend.BrowseRequest) (backend.BrowseResult, error) {
	return backend.BrowseResult{Elements: []backend.BrowseElement{
		{Name: "good", IsItem: true, Ref: &backend.ItemRef{ItemName: "good"}, Properties: b.properties()}}}, b.err
}

func (b codeBackend) properties() []backend.Property {
	return []backend.Property{
		{ID: xmlda.PropValue, Value: xmlda.NewInt32(7)},
		{ID: xmlda.PropDescription, Value: xmlda.NewString("x"), ResultID: b.read},
	}
}

func (b codeBackend) handler(t *testing.T, cfg Config) (*Handler, *recordingLogger) {
	t.Helper()
	be, _, _ := newMinimalBackend()
	be.Reader, be.Writer, be.Properties, be.Browser = b, b, b, b
	h := newTestHandler(t, be, cfg, clock.Real{})
	log := &recordingLogger{}
	h.log = log
	return h, log
}

const (
	codeItems     = `<Options ReturnDiagnosticInfo="true"/><ItemList><Items ItemName="good" ClientItemHandle="good"/><Items ItemName="bad" ClientItemHandle="bad"/></ItemList>`
	writtenItems  = `<Options ReturnDiagnosticInfo="true"/><ItemList><Items ItemName="good" ClientItemHandle="good">` + writtenOne + `</Items><Items ItemName="bad" ClientItemHandle="bad">` + writtenOne + `</Items></ItemList>`
	writtenOne    = `<Value xmlns:xsi="` + wire.XSINamespace + `" xmlns:xsd="` + xmlda.XSDNamespace + `" xsi:type="xsd:int">1</Value>`
	codeItemIDs   = `<ItemIDs ItemName="good"/><ItemIDs ItemName="bad"/>`
	allProperties = `ReturnAllProperties="true" ReturnPropertyValues="true" ReturnErrorText="true"`
)

// TestImpossibleCode_IsReplaced: a result code that is no qualified name, or has
// a namespace XML cannot contain, used to be sent with U+FFFD in it, which made
// the reply one that a strict parser or a validating client refuses, with all of
// its items. An error is E_FAIL instead. A success has a value and leaves the
// item written or subscribed, so there the code is left out and all else stays.
func TestImpossibleCode_IsReplaced(t *testing.T) {
	for name, code := range map[string]xmlda.QName{
		"control character in the namespace": {Space: "urn:bad\x01", Local: "E_V"},
		"namespace that is not UTF-8":        {Space: "urn:K\xF6ln", Local: "E_V"},
		"reserved namespace":                 {Space: "http://www.w3.org/2000/xmlns/", Local: "E_V"},
		"namespace of the prefix xml":        {Space: "http://www.w3.org/XML/1998/namespace", Local: "E_V"},
		"namespace that is no URI":           {Space: "%zz", Local: "E_V"},
		"brace in the namespace":             {Space: "urn:a}b", Local: "E_V"},
		"U+FFFD in the namespace":            {Space: "urn:K\uFFFDln", Local: "E_V"},
		"success in no URI":                  {Space: "a#b#c", Local: "S_V"},
		"blank in the name":                  {Space: "urn:v", Local: "E_V V"},
		"blank and control character":        {Space: "urn:v", Local: "E_V \x01"},
		"no name":                            {Space: "urn:v"},
		"success":                            {Space: "urn:bad\x01", Local: "S_V"},
		"success with a blank":               {Space: "urn:v", Local: "S_V V"},
	} {
		t.Run(name, func(t *testing.T) {
			success := strings.HasPrefix(code.Local, "S_")
			impossible := xmlda.ErrorCode{QName: code}
			h, log := codeBackend{read: impossible, write: impossible}.handler(t, Config{})
			post := func(op, attrs, content string) string {
				t.Helper()
				raw := readBody(t, postSOAP(t, h, opElement(op, attrs, content)))
				if strings.Contains(raw, "\uFFFD") || strings.Contains(raw, "Fault") || strings.Contains(raw, "S_V") || strings.Contains(raw, "E_V") {
					t.Errorf("%s: %s", op, raw)
				}
				return raw
			}
			decode := func(raw string, into any) {
				t.Helper()
				if err := wire.Decode([]byte(raw), into); err != nil {
					t.Fatalf("%v\n%s", err, raw)
				}
			}
			items := func(op string, all []wire.ItemValue, errs wire.Errors) {
				t.Helper()
				if len(all) != 2 {
					t.Fatalf("%s: %d items, want 2", op, len(all))
				}
				if good := itemByHandle(t, all, "good"); !good.ResultID.IsZero() || good.Value == nil {
					t.Errorf("%s: the other item: %+v", op, good)
				}
				bad := itemByHandle(t, all, "bad")
				if success {
					if !bad.ResultID.IsZero() || bad.Value == nil || !bad.Value.Equal(xmlda.NewInt32(7)) || bad.Quality == nil || !bad.Quality.IsGood() || deref(bad.DiagnosticInfo) == "" {
						t.Errorf("%s: %+v, want the value without the code, and the reason", op, bad)
					}
					if len(errs) != 0 {
						t.Errorf("%s: Errors = %+v, want none", op, errs)
					}
					return
				}
				if bad.ResultID != xmlda.ErrFail || bad.Value != nil || bad.Quality == nil || !bad.Quality.IsBad() || deref(bad.DiagnosticInfo) == "" {
					t.Errorf("%s: %+v, want E_FAIL without a value and the reason", op, bad)
				}
				if len(errs) != 1 || errs[0].ID != xmlda.ErrFail {
					t.Errorf("%s: Errors = %+v, want one for E_FAIL", op, errs)
				}
			}
			var read soap.Envelope[wire.ReadResponse]
			decode(post("Read", "", codeItems), &read)
			items("Read", read.Body.Content.RItemList.Items, read.Body.Content.Errors)

			var sub soap.Envelope[wire.SubscribeResponse]
			decode(post("Subscribe", `ReturnValuesOnReply="true"`, codeItems), &sub)
			var subscribed []wire.ItemValue
			for _, it := range sub.Body.Content.RItemList.Items {
				subscribed = append(subscribed, it.ItemValue)
			}
			items("Subscribe", subscribed, sub.Body.Content.Errors)

			var refresh soap.Envelope[wire.SubscriptionPolledRefreshResponse]
			decode(post("SubscriptionPolledRefresh", `ReturnAllItems="true"`, `<Options ReturnDiagnosticInfo="true"/><ServerSubHandles>`+
				sub.Body.Content.ServerSubHandle+`</ServerSubHandles>`), &refresh)
			if polled := refresh.Body.Content.RItemList[0].Items; success {
				items("SubscriptionPolledRefresh", polled, refresh.Body.Content.Errors)
			} else if len(polled) != 1 || polled[0].ClientItemHandle != "good" {
				t.Errorf("SubscriptionPolledRefresh: %+v, want the good item only: the other one could not be subscribed", polled)
			}

			// Without values on the reply only the item with a code is in it.
			var plain soap.Envelope[wire.SubscribeResponse]
			decode(post("Subscribe", "", codeItems), &plain)
			if got := plain.Body.Content.RItemList.Items; success {
				if len(got) != 0 || len(plain.Body.Content.Errors) != 0 || plain.Body.Content.ServerSubHandle == "" {
					t.Errorf("Subscribe without values: %+v, want a subscription and nothing about its items", plain.Body.Content)
				}
			} else if len(got) != 1 || got[0].ItemValue.ResultID != xmlda.ErrFail || got[0].ItemValue.Quality == nil || !got[0].ItemValue.Quality.IsBad() {
				t.Errorf("Subscribe without values: %+v", got)
			}

			var props soap.Envelope[wire.GetPropertiesResponse]
			decode(post("GetProperties", allProperties, codeItemIDs), &props)
			lists := props.Body.Content.PropertyLists
			wantCode := xmlda.ErrFail
			if success {
				wantCode = xmlda.ErrorCode{}
			}
			if lists[1].ResultID != wantCode || success && len(lists[1].Properties) != 2 {
				t.Errorf("GetProperties: %+v for the item with the code", lists[1])
			}
			property := func(op string, got []wire.ItemProperty) {
				t.Helper()
				if len(got) != 2 || !got[0].ResultID.IsZero() || got[0].Value == nil || got[1].ResultID != wantCode || (got[1].Value != nil) != success {
					t.Errorf("%s: properties %+v, want the value of the first and the code %v for the second", op, got, wantCode)
				}
			}
			property("GetProperties", lists[0].Properties)
			var browse soap.Envelope[wire.BrowseResponse]
			decode(post("Browse", allProperties, ""), &browse)
			property("Browse", browse.Body.Content.Elements[0].Properties)

			var write soap.Envelope[wire.WriteResponse]
			decode(post("Write", "", writtenItems), &write)
			// Whether an item was written is what the client has to know.
			if got := itemByHandle(t, write.Body.Content.RItemList.Items, "bad"); got.ResultID != wantCode || deref(got.DiagnosticInfo) == "" {
				t.Errorf("Write: %+v, want the code %v and the reason", got, wantCode)
			} else if success != strings.Contains(*got.DiagnosticInfo, "the item was written") {
				t.Errorf("Write: %q, want it to say whether the item was written", *got.DiagnosticInfo)
			}
			for _, field := range []string{"item ResultID", "property ResultID"} {
				if lines := strings.Join(log.Lines(), "\n"); !strings.Contains(lines, "field "+field+" ") {
					t.Errorf("not logged: %s\n%s", field, lines)
				}
			}
		})
	}
}

// TestImpossibleCode_ReadBackLeavesTheWriteASuccess: the item is written, and a
// client told that it was not would write it again.
func TestImpossibleCode_ReadBackLeavesTheWriteASuccess(t *testing.T) {
	for _, local := range []string{"E_V", "S_V"} {
		h, log := codeBackend{read: xmlda.ErrorCode{QName: xmlda.QName{Space: "urn:bad\x01", Local: local}}}.handler(t, Config{})
		resp := decodeResponse[wire.WriteResponse](t, postSOAP(t, h, opElement("Write", `ReturnValuesOnReply="true"`, writtenItems)))
		got := itemByHandle(t, resp.RItemList.Items, "bad")
		if !got.ResultID.IsZero() || (got.Value != nil) != (local == "S_V") || deref(got.DiagnosticInfo) == "" || len(resp.Errors) != 0 {
			t.Errorf("%s: %+v, Errors %v; want a success, with the value unless reading it failed, and the reason", local, got, resp.Errors)
		}
		if good := itemByHandle(t, resp.RItemList.Items, "good"); !good.ResultID.IsZero() || good.Value == nil {
			t.Errorf("%s: the other item: %+v", local, good)
		}
		if lines := strings.Join(log.Lines(), "\n"); !strings.Contains(lines, "field item ResultID ") {
			t.Errorf("%s: not logged:\n%s", local, lines)
		}
	}
}

// TestImpossibleCode_OfTheOnlyItem: "If all items are rejected", there is no
// subscription and no handle (§3.5.2, p.60). So with a handle none may look
// rejected.
func TestImpossibleCode_OfTheOnlyItem(t *testing.T) {
	const list = `<ItemList><Items ItemName="bad"/></ItemList>`
	h, _ := codeBackend{read: xmlda.ErrorCode{QName: xmlda.QName{Space: "urn:bad\x01", Local: "S_V"}}}.handler(t, Config{})
	for _, attr := range []string{`ReturnValuesOnReply="true"`, ""} {
		resp := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, opElement("Subscribe", attr, list)))
		if resp.ServerSubHandle == "" || len(resp.Errors) != 0 || len(resp.RItemList.Items) > 0 && resp.RItemList.Items[0].ItemValue.Quality.IsBad() {
			t.Errorf("%q: %+v", attr, resp)
		}
	}
}

// eventBackend is a codeBackend that reports changes by itself.
type eventBackend struct {
	codeBackend
	events chan backend.ChangeEvent
}

func (b eventBackend) WatchItems(context.Context, []backend.WatchRequest) (<-chan backend.ChangeEvent, error) {
	return b.events, nil
}

// TestImpossibleCode_InAChangeEvent: the same for what a backend pushes.
func TestImpossibleCode_InAChangeEvent(t *testing.T) {
	impossible := func(local string) xmlda.ErrorCode {
		return xmlda.ErrorCode{QName: xmlda.QName{Space: "urn:bad\x01", Local: local}}
	}
	for name, tc := range map[string]struct {
		event backend.ChangeEvent
		code  xmlda.ErrorCode
	}{
		"success":      {backend.ChangeEvent{ResultID: impossible("S_V")}, xmlda.ErrorCode{}},
		"error":        {backend.ChangeEvent{ResultID: impossible("E_V")}, xmlda.ErrFail},
		"broken watch": {backend.ChangeEvent{Err: &backend.Error{Code: impossible("E_V")}}, xmlda.ErrFail},
	} {
		be, _, _ := newMinimalBackend()
		b := eventBackend{events: make(chan backend.ChangeEvent)}
		be.Reader = b
		h := newTestHandler(t, be, Config{}, clock.Real{})
		sub := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, opElement("Subscribe", `ReturnValuesOnReply="true"`, `<ItemList><Items ItemName="A" ClientItemHandle="A"/></ItemList>`)))
		tc.event.Ref = backend.ItemRef{ItemName: "A"}
		tc.event.Sample = backend.ItemSample{Value: xmlda.NewInt32(8), Quality: xmlda.NewGoodQuality(), Timestamp: testEpoch}
		b.events <- tc.event
		b.events <- backend.ChangeEvent{Ref: backend.ItemRef{ItemName: "none"}} // accepted once the first one is done
		resp := decodeResponse[wire.SubscriptionPolledRefreshResponse](t, postSOAP(t, h, opElement("SubscriptionPolledRefresh", "",
			`<Options ReturnDiagnosticInfo="true"/><ServerSubHandles>`+sub.ServerSubHandle+`</ServerSubHandles>`)))
		if len(resp.RItemList) != 1 || len(resp.RItemList[0].Items) != 1 {
			t.Errorf("%s: %+v, want one change", name, resp)
			continue
		}
		got := resp.RItemList[0].Items[0]
		if got.ResultID != tc.code || deref(got.DiagnosticInfo) == "" ||
			tc.code.IsZero() != (got.Value != nil && got.Value.Equal(xmlda.NewInt32(8)) && got.Quality.IsGood()) {
			t.Errorf("%s: %+v, want the code %v and the reason, and the value if there is none", name, got, tc.code)
		}
	}
}

// TestCode_WithAReplacementCharacterInItsName: U+FFFD is no character of a name
// for XML's grammar, but the parsers let it pass in a value, and a text of the
// backend has it already if that could not convert its own. The code is sent.
func TestCode_WithAReplacementCharacterInItsName(t *testing.T) {
	code := xmlda.ErrorCode{QName: xmlda.QName{Space: "urn:v", Local: "E_K\uFFFDln"}}
	h, _ := codeBackend{read: code}.handler(t, Config{})
	if raw := readBody(t, postSOAP(t, h, opElement("Read", "", codeItems))); !strings.Contains(raw, ":E_K\uFFFDln\"") || strings.Contains(raw, "E_FAIL") {
		t.Errorf("want the code as it is: %s", raw)
	}
}

// TestImpossibleCode_InAFault: the same for a code that is for the whole
// operation, from the backend or from Config.RequiresFault.
func TestImpossibleCode_InAFault(t *testing.T) {
	for _, space := range []string{"urn:bad\x01", "http://www.w3.org/2000/xmlns/", "http://www.w3.org/XML/1998/namespace", "%zz", "urn:a}b", "urn:\uFFFD"} {
		testImpossibleFault(t, xmlda.ErrorCode{QName: xmlda.QName{Space: space, Local: "E_V"}})
	}
}

// A fault needs a code, so one of success is not dropped there but replaced too.
func TestImpossibleCode_OfSuccessInAFault(t *testing.T) {
	h, _ := codeBackend{}.handler(t, Config{RequiresFault: func(string, xmlda.ServerState) (bool, xmlda.ErrorCode) {
		return true, xmlda.ErrorCode{QName: xmlda.QName{Space: "%zz", Local: "S_V"}}
	}})
	if raw := readBody(t, postSOAP(t, h, opElement("Read", "", codeItems))); strings.Contains(raw, "S_V") || !strings.Contains(raw, ":E_FAIL<") {
		t.Errorf("want a fault with E_FAIL:\n%s", raw)
	}
}

func testImpossibleFault(t *testing.T, impossible xmlda.ErrorCode) {
	t.Helper()
	failing, failingLog := codeBackend{err: &backend.Error{Code: impossible}}.handler(t, Config{})
	refusing, refusingLog := codeBackend{}.handler(t, Config{
		RequiresFault: func(string, xmlda.ServerState) (bool, xmlda.ErrorCode) { return true, impossible }})
	for name, tt := range map[string]struct {
		h       *Handler
		log     *recordingLogger
		request string
	}{
		"Read":          {failing, failingLog, opElement("Read", "", codeItems)},
		"Write":         {failing, failingLog, opElement("Write", "", writtenItems)},
		"Browse":        {failing, failingLog, opElement("Browse", "", "")},
		"GetProperties": {failing, failingLog, opElement("GetProperties", allProperties, codeItemIDs)},
		"RequiresFault": {refusing, refusingLog, opElement("Read", "", codeItems)},
	} {
		before := len(tt.log.Lines())
		raw := readBody(t, postSOAP(t, tt.h, tt.request))
		if strings.Contains(raw, "\uFFFD") || strings.Contains(raw, "E_V") || !strings.Contains(raw, ":E_FAIL<") {
			t.Errorf("%s: want a fault with E_FAIL for %v:\n%s", name, impossible, raw)
		}
		if lines := strings.Join(tt.log.Lines()[before:], "\n"); !strings.Contains(lines, "field fault code ") {
			t.Errorf("%s: not logged:\n%s", name, lines)
		}
	}
}
