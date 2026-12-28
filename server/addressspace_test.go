package server

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestHandleGetProperties_UnknownNamesByItemResult: a name the server does
// not know is E_INVALIDPID for every item that could be resolved. An item
// with a success code is one: "for non-critical exceptions the returned
// value is useful" (§2.6, p.21).
func TestHandleGetProperties_UnknownNamesByItemResult(t *testing.T) {
	for name, tc := range map[string]struct {
		result xmlda.ErrorCode
		want   int
	}{
		"no condition": {xmlda.ErrorCode{}, 1},
		"success code": {vendorSuccess, 1},
		"error":        {xmlda.ErrUnknownItemName, 0}, // has no properties at all
	} {
		t.Run(name, func(t *testing.T) {
			be := backend.Backend{Status: newTestStatus(), Reader: newTestReader(),
				Properties: funcProperties(func(reqs []backend.PropertyRequest) []backend.Result[[]backend.Property] {
					return []backend.Result[[]backend.Property]{{ResultID: tc.result}}
				})}
			got := decodeResponse[wire.GetPropertiesResponse](t, postSOAP(t, newTestHandler(t, be, Config{}, nil),
				opElement("GetProperties", `ReturnErrorText="true"`, `<ItemIDs ItemName="A"/><PropertyNames>nope</PropertyNames>`)))
			l := got.PropertyLists[0]
			if l.ResultID != tc.result || len(l.Properties) != tc.want {
				t.Fatalf("got %+v, want ResultID %v and %d properties", l, tc.result, tc.want)
			}
			listed := false
			for _, e := range got.Errors {
				listed = listed || e.ID == xmlda.ErrInvalidPID
			}
			if tc.want == 1 && (l.Properties[0].ResultID != xmlda.ErrInvalidPID || l.Properties[0].Name.Local != "nope") || listed != (tc.want == 1) {
				t.Errorf("properties %+v, Errors %+v; want E_INVALIDPID for the name in both", l.Properties, got.Errors)
			}
		})
	}
}

// TestHandleGetProperties_RequestReachesTheBackend: which properties of
// which items (§3.9.1, pp.76-77).
func TestHandleGetProperties_RequestReachesTheBackend(t *testing.T) {
	a := backend.ItemRef{ItemName: "A"}
	names := `<PropertyNames xmlns:o="` + xmlda.Namespace + `">o:value</PropertyNames><PropertyNames>description</PropertyNames>`
	qnames := []xmlda.QName{xmlda.StandardPropertyName(xmlda.PropValue), xmlda.StandardPropertyName(xmlda.PropDescription)}
	for name, tc := range map[string]struct {
		attrs, content string
		want           []backend.PropertyRequest
	}{
		"names":                 {"", `<ItemIDs ItemName="A"/>` + names, []backend.PropertyRequest{{Ref: a, Names: qnames}}},
		"names and values":      {`ReturnPropertyValues="true"`, `<ItemIDs ItemName="A"/>` + names, []backend.PropertyRequest{{Ref: a, Names: qnames, IncludeValues: true}}},
		"all, names are moot":   {`ReturnAllProperties="true"`, `<ItemIDs ItemName="A"/>` + names, []backend.PropertyRequest{{Ref: a, All: true}}},
		"neither names nor all": {"", `<ItemIDs ItemName="A"/>`, []backend.PropertyRequest{{Ref: a}}},
		// The path of an item overrides the request's, "" included.
		"item paths": {`ItemPath="P"`, `<ItemIDs ItemName="A"/><ItemIDs ItemName="A" ItemPath=""/><ItemIDs ItemName="A" ItemPath="Q"/>`,
			[]backend.PropertyRequest{{Ref: backend.ItemRef{ItemPath: "P", ItemName: "A"}}, {Ref: a}, {Ref: backend.ItemRef{ItemPath: "Q", ItemName: "A"}}}},
	} {
		t.Run(name, func(t *testing.T) {
			var got []backend.PropertyRequest
			be := backend.Backend{Status: newTestStatus(), Reader: newTestReader(),
				Properties: funcProperties(func(reqs []backend.PropertyRequest) []backend.Result[[]backend.Property] {
					got = reqs
					out := make([]backend.Result[[]backend.Property], len(reqs))
					for i := range out {
						// Values nobody asked for must not get out.
						out[i].Value = []backend.Property{{ID: xmlda.PropValue, Value: xmlda.NewInt32(1)}}
					}
					return out
				})}
			resp := decodeResponse[wire.GetPropertiesResponse](t, postSOAP(t, newTestHandler(t, be, Config{}, nil), opElement("GetProperties", tc.attrs, tc.content)))
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("the backend got %+v, want %+v", got, tc.want)
			}
			for _, l := range resp.PropertyLists {
				if has, want := l.Properties[0].Value != nil, strings.Contains(tc.attrs, "ReturnPropertyValues"); has != want {
					t.Errorf("a value was returned: %v, want %v", has, want)
				}
			}
		})
	}
}

// TestHandleGetProperties_BackendErrors: the faults of §3.9.2 (p.79) a
// backend can cause.
func TestHandleGetProperties_BackendErrors(t *testing.T) {
	for fault, want := range map[xmlda.ErrorCode]string{{}: "E_FAIL", xmlda.ErrOutOfMemory: "E_OUTOFMEMORY",
		xmlda.ErrServerState: "E_SERVERSTATE", xmlda.ErrTimedOut: "E_TIMEDOUT"} {
		f := failingBackend{&backend.BackendError{Code: fault}}
		h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: f, Properties: f}, Config{}, nil)
		if got := decodeFault(t, postSOAP(t, h, getPropertiesRequestBody("A"))); got == nil || got.Code.Local != want {
			t.Errorf("%v: got %+v, want %s", fault, got, want)
		}
	}
}

// funcBrowser is a backend.Browser made of a function.
type funcBrowser func(backend.BrowseRequest) backend.BrowseResult

func (f funcBrowser) Browse(_ context.Context, req backend.BrowseRequest) (backend.BrowseResult, error) {
	return f(req), nil
}

func newBrowseHandler(t *testing.T, cfg Config, f funcBrowser) *Handler {
	t.Helper()
	return newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: newTestReader(), Browser: f}, cfg, nil)
}

// TestHandleBrowse_RequestReachesTheBackend: everything the request says
// (§3.8.1, pp.69-71), and the limit as the server makes it out.
func TestHandleBrowse_RequestReachesTheBackend(t *testing.T) {
	const names = `<PropertyNames xmlns:v="urn:v">v:p</PropertyNames>`
	all := xmlda.BrowseFilterAll
	for name, tc := range map[string]struct {
		attrs, content string
		want           backend.BrowseRequest
	}{
		"nothing": {"", "", backend.BrowseRequest{Filter: all, MaxElementsReturned: 50}},
		"level and filters": {`ItemPath="P" ItemName="N" BrowseFilter="branch" ElementNameFilter="a*" VendorFilter="v"`, "",
			backend.BrowseRequest{Ref: backend.ItemRef{ItemPath: "P", ItemName: "N"}, Filter: xmlda.BrowseFilterBranch, ElementNameFilter: "a*", VendorFilter: "v", MaxElementsReturned: 50}},
		"names": {`ReturnPropertyValues="true"`, names,
			backend.BrowseRequest{Filter: all, MaxElementsReturned: 50, ReturnPropertyValues: true, PropertyNames: []xmlda.QName{{Space: "urn:v", Local: "p"}}}},
		"all properties": {`ReturnAllProperties="true"`, "", backend.BrowseRequest{Filter: all, MaxElementsReturned: 50, ReturnAllProperties: true}},
		// "If MaxElementsReturned is missing or 0 then there is no client
		// side restriction" (p.70); the server's own remains.
		"no client limit":       {`MaxElementsReturned="0"`, "", backend.BrowseRequest{Filter: all, MaxElementsReturned: 50}},
		"negative client limit": {`MaxElementsReturned="-1"`, "", backend.BrowseRequest{Filter: all, MaxElementsReturned: 50}},
		"client limit":          {`MaxElementsReturned="7"`, "", backend.BrowseRequest{Filter: all, MaxElementsReturned: 7}},
		"client limit too high": {`MaxElementsReturned="70"`, "", backend.BrowseRequest{Filter: all, MaxElementsReturned: 50}},
	} {
		t.Run(name, func(t *testing.T) {
			var got backend.BrowseRequest
			h := newBrowseHandler(t, Config{MaxBrowseElements: 50}, func(req backend.BrowseRequest) backend.BrowseResult {
				got = req
				return backend.BrowseResult{}
			})
			postSOAP(t, h, opElement("Browse", tc.attrs, tc.content))
			if len(got.PropertyNames) == 0 {
				got.PropertyNames = nil
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("the backend got %+v, want %+v", got, tc.want)
			}
		})
	}
}

// TestHandleBrowse_AllPropertiesOverrideNames: with ReturnAllProperties
// "PropertyName is ignored" (§3.8.1, p.70): it does not make the page
// smaller, and no backend has to know the rule.
func TestHandleBrowse_AllPropertiesOverrideNames(t *testing.T) {
	for attrs, wantLimit := range map[string]int{`ReturnAllProperties="true"`: 50, "": 8} {
		var got backend.BrowseRequest
		h := newBrowseHandler(t, Config{MaxBrowseElements: 50}, func(req backend.BrowseRequest) backend.BrowseResult {
			got = req
			return backend.BrowseResult{}
		})
		postSOAP(t, h, opElement("Browse", attrs+` xmlns:v="urn:v"`, strings.Repeat("<PropertyNames>v:p</PropertyNames>", 100)))
		if got.ReturnAllProperties != (attrs != "") || got.MaxElementsReturned != wantLimit || (len(got.PropertyNames) == 0) != (attrs != "") {
			t.Errorf("%s: the backend got ReturnAllProperties=%v, %d names and a limit of %d, want %d", attrs, got.ReturnAllProperties, len(got.PropertyNames), got.MaxElementsReturned, wantLimit)
		}
	}
}

// TestHandleBrowse_MoreElementsAndContinuationPoint pins the four
// combinations a backend can answer with. A server "may return a
// Continuation Point at a value less than MaxElementsReturned" (§3.8.1,
// p.70), and one that cannot continue still says that there is more.
func TestHandleBrowse_MoreElementsAndContinuationPoint(t *testing.T) {
	for name, tc := range map[string]struct {
		attrs         string
		result        backend.BrowseResult
		returned      int
		more, resumes bool
	}{
		"all there is":             {"", backend.BrowseResult{}, 3, false, false},
		"more, but no way there":   {"", backend.BrowseResult{MoreElements: true}, 3, true, false},
		"more, with a cursor":      {"", backend.BrowseResult{MoreElements: true, ContinuationPoint: "c"}, 3, true, true},
		"a cursor alone":           {"", backend.BrowseResult{ContinuationPoint: "c"}, 3, true, true},
		"stops below client limit": {`MaxElementsReturned="10"`, backend.BrowseResult{MoreElements: true, ContinuationPoint: "c"}, 3, true, true},
		"exactly the client limit": {`MaxElementsReturned="3"`, backend.BrowseResult{}, 3, false, false},
		"client limit not honored": {`MaxElementsReturned="2"`, backend.BrowseResult{}, 2, true, false},
		"zero is no limit":         {`MaxElementsReturned="0"`, backend.BrowseResult{}, 3, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			tc.result.Elements = []backend.BrowseElement{{Name: "1"}, {Name: "2"}, {Name: "3"}}
			var cursor string
			h := newBrowseHandler(t, Config{}, func(req backend.BrowseRequest) backend.BrowseResult {
				cursor = req.ContinuationPoint
				return tc.result
			})
			raw := readBody(t, postSOAP(t, h, opElement("Browse", tc.attrs, "")))
			got := decodeResponseFrom[wire.BrowseResponse](t, raw)
			if len(got.Elements) != tc.returned || got.MoreElements != tc.more || (got.ContinuationPoint != "") != tc.resumes {
				t.Errorf("%d elements, MoreElements %v, ContinuationPoint %q; want %d, %v, one: %v",
					len(got.Elements), got.MoreElements, got.ContinuationPoint, tc.returned, tc.more, tc.resumes)
			}
			// "This attribute is always returned" (p.72), so also if it is false.
			if want := map[bool]string{true: `MoreElements="true"`, false: `MoreElements="false"`}[tc.more]; !strings.Contains(raw, want) {
				t.Errorf("the reply lacks %s: %s", want, raw)
			}
			if !tc.resumes {
				return
			}
			resume := func(attrs string) string {
				t.Helper()
				cursor = ""
				postSOAP(t, h, opElement("Browse", tc.attrs+` ContinuationPoint="`+got.ContinuationPoint+`" `+attrs, ""))
				return cursor
			}
			// "" is the same as absent (§3.1.2, p.28); another level is not
			// the one the cursor belongs to.
			if c := resume(`ItemPath="" ItemName=""`); c != "c" {
				t.Errorf("continuing: the backend got the cursor %q, want %q", c, "c")
			}
			for _, other := range []string{`ItemPath="P"`, `ItemName="N"`} {
				if c := resume(other); c != "" {
					t.Errorf("continuing with %s reached the backend", other)
				}
			}
		})
	}
}

// TestHandleBrowse_ValuesOnlyIfRequested: ReturnPropertyValues has the
// values returned "in addition to the property names" (§3.8.1, p.70).
func TestHandleBrowse_ValuesOnlyIfRequested(t *testing.T) {
	h := newBrowseHandler(t, Config{}, func(backend.BrowseRequest) backend.BrowseResult {
		return backend.BrowseResult{Elements: []backend.BrowseElement{{Name: "a", Properties: []backend.Property{{ID: xmlda.PropValue, Value: xmlda.NewInt32(1)}}}}}
	})
	for attrs, want := range map[string]bool{"": false, `ReturnPropertyValues="false"`: false, `ReturnPropertyValues="true"`: true} {
		p := decodeResponse[wire.BrowseResponse](t, postSOAP(t, h, opElement("Browse", `ReturnAllProperties="true" `+attrs, ""))).Elements[0].Properties
		if len(p) != 1 || p[0].Name.Local != "value" || (p[0].Value != nil) != want {
			t.Errorf("%q: got %+v, want the name, and the value: %v", attrs, p, want)
		}
	}
}
