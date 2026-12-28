package server

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// A result code that no reply can carry (sendableCode), of an item whose value is
// not in the reply either: it is not looked at, waits for a later refresh, or is
// too large for any.

// perItemCodes is a testReader with a result code for each item. An E_ code comes
// without a value.
type perItemCodes struct {
	*testReader
	codes map[string]xmlda.ErrorCode
}

func newPerItemCodes() *perItemCodes {
	return &perItemCodes{newTestReader(), map[string]xmlda.ErrorCode{}}
}

// set gives an item its value and code, for the next poll.
func (r *perItemCodes) set(name string, v xmlda.Value, code xmlda.ErrorCode) {
	r.Set(backend.ItemRef{ItemName: name}, v)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.codes[name] = code
}

func (r *perItemCodes) Read(ctx context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	out, err := r.testReader.Read(ctx, items)
	r.mu.Lock()
	defer r.mu.Unlock()
	for i, it := range items {
		if out[i].ResultID = r.codes[it.Ref.ItemName]; out[i].ResultID.IsError() {
			out[i].Value = backend.ItemSample{}
		}
	}
	return out, err
}

func impossible(local string) xmlda.ErrorCode {
	return xmlda.ErrorCode{QName: xmlda.QName{Space: "urn:bad\x01", Local: local}}
}

const withDiagnostics = `<Options ReturnDiagnosticInfo="true"/>`

// codedEntry returns the value of iv, cut to eight characters, or its result
// code. If the item's code is one that cannot be sent, the client has to learn
// that unless it is told of another problem.
func codedEntry(t *testing.T, iv wire.ItemValue, hasImpossible bool) string {
	t.Helper()
	if hasImpossible && iv.ResultID != xmlda.ErrOutOfMemory && !strings.Contains(deref(iv.DiagnosticInfo), impossibleCode) {
		t.Errorf("item %s: DiagnosticInfo %q does not say that its code is missing", iv.ClientItemHandle, deref(iv.DiagnosticInfo))
	}
	waits := iv.Quality != nil && iv.Quality.QualityField() == xmlda.QualityBadWaitingForInitialData
	if (iv.Value != nil || waits) != iv.ResultID.IsZero() {
		t.Errorf("item %s: code %v, value %v", iv.ClientItemHandle, iv.ResultID, iv.Value)
	}
	if iv.Value == nil {
		return iv.ResultID.Local
	}
	if f, err := iv.Value.Float64(); err == nil {
		return fmt.Sprint(f)
	}
	s, err := iv.Value.StringValue()
	if err != nil {
		t.Fatal(err)
	}
	return s[:min(len(s), 8)]
}

func codedRefresh(t *testing.T, h *Handler, all, handle string) (got []string, resp *wire.SubscriptionPolledRefreshResponse) {
	t.Helper()
	raw := readBody(t, postSOAP(t, h, strings.Replace(refreshBody(all, handle), "<ServerSubHandles>", withDiagnostics+"<ServerSubHandles>", 1)))
	if strings.Contains(raw, "\uFFFD") || strings.Contains(raw, "S_V") || strings.Contains(raw, "E_V") {
		t.Errorf("the code was sent: %.1000s", raw)
	}
	resp = decodeResponseFrom[wire.SubscriptionPolledRefreshResponse](t, raw)
	for _, l := range resp.RItemList {
		for _, iv := range l.Items {
			got = append(got, iv.ClientItemHandle+"="+codedEntry(t, iv, true))
		}
	}
	return got, resp
}

// TestImpossibleCode_OfAnOwedValue: of ten items a reply has the values of four, as
// it takes too much work to convert the others. They get theirs with the next ones, without
// the code that cannot be sent and without another in its place.
func TestImpossibleCode_OfAnOwedValue(t *testing.T) {
	for _, returned := range []string{"false", "true"} {
		for _, buffering := range []string{"false", "true"} {
			t.Run("ReturnValuesOnReply="+returned+"/EnableBuffering="+buffering, func(t *testing.T) {
				const items = 10
				clk, r := clocktest.New(testEpoch), newPerItemCodes()
				set := func(from int, code xmlda.ErrorCode) {
					for i := range items {
						r.set(fmt.Sprint(i), xmlda.NewString(fmt.Sprintf("%d.5", from+i)+strings.Repeat("0", 64<<10)), code)
					}
				}
				set(100, impossible("S_V"))
				r.set("rejected", xmlda.NewInt32(1), impossible("E_V"))
				var list strings.Builder
				for i := range items {
					fmt.Fprintf(&list, `<Items ItemName="%d" ClientItemHandle="%d"/>`, i, i)
				}
				h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r},
					Config{MaxResponseBytes: 200_000, ReapInterval: 24 * time.Hour}, clk)
				sub := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, opElement("Subscribe", `ReturnValuesOnReply="`+returned+`"`,
					withDiagnostics+`<ItemList ReqType="xsd:double" RequestedSamplingRate="1000" EnableBuffering="`+buffering+`">`+
						list.String()+`<Items ItemName="rejected" ClientItemHandle="rejected"/></ItemList>`)))

				got := map[string][]string{} // the values each item has delivered
				var replied, refused []string
				for _, it := range sub.RItemList.Items {
					handle, e := it.ItemValue.ClientItemHandle, codedEntry(t, it.ItemValue, true)
					replied = append(replied, e)
					if it.ItemValue.Value != nil {
						got[handle] = append(got[handle], e)
					}
					if e == "E_FAIL" {
						refused = append(refused, handle)
					}
				}
				if !slices.Equal(refused, []string{"rejected"}) || sub.ServerSubHandle == "" {
					t.Errorf("Subscribe refused %v, want only the item with an E_ code", refused)
				}
				if returned == "false" && len(replied) != 1 || returned == "true" && (len(replied) != items+1 || len(got) != 4) {
					t.Errorf("Subscribe answered %v", replied)
				}
				drain := func(all string) {
					t.Helper()
					for range 4 {
						entries, resp := codedRefresh(t, h, all, sub.ServerSubHandle)
						if resp.DataBufferOverflow || (len(resp.Errors) > 0) != (all == "true") {
							t.Errorf("DataBufferOverflow %v, Errors %v", resp.DataBufferOverflow, resp.Errors)
						}
						for _, e := range entries {
							handle, v, _ := strings.Cut(e, "=")
							if v != "E_OUTOFMEMORY" {
								got[handle] = append(got[handle], v)
							} else if all == "false" {
								t.Errorf("item %s: %s, want the value or nothing", handle, v)
							}
						}
						all = "false"
					}
				}
				drain("false")
				set(200, impossible("S_V"))
				clk.Advance(time.Second)
				drain("true")
				for i := range items {
					if want := fmt.Sprintf("[%d.5 %d.5]", 100+i, 200+i); fmt.Sprint(got[fmt.Sprint(i)]) != want {
						t.Errorf("item %d delivered %v, want %s", i, got[fmt.Sprint(i)], want)
					}
				}
				if len(got) != items {
					t.Errorf("%d items delivered something, want %d", len(got), items)
				}
				// An E_ code has no value that could wait.
				set(300, impossible("E_V"))
				clk.Advance(time.Second)
				entries, resp := codedRefresh(t, h, "false", sub.ServerSubHandle)
				if len(entries) != items || strings.Count(strings.Join(entries, " "), "=E_FAIL") != items ||
					len(resp.Errors) != 1 || resp.Errors[0].ID != xmlda.ErrFail {
					t.Errorf("then %v, Errors %v, want E_FAIL for each item", entries, resp.Errors)
				}
			})
		}
	}
}

// TestImpossibleCode_OfAnOversizeValue: E_OUTOFMEMORY takes the place of the value
// and of its code; the next value that fits comes without a code. The same goes
// for what the backend pushes.
func TestImpossibleCode_OfAnOversizeValue(t *testing.T) {
	huge := strings.Repeat("h", 9000)
	steps := []struct{ a, code, want string }{
		{huge, "S_V", "[A=E_OUTOFMEMORY B=1]"},
		{"", "", "[]"},
		{"fits", "S_V", "[A=fits]"},
		{huge, "E_V", "[A=E_FAIL]"},
	}
	for _, buffering := range []string{"false", "true"} {
		for _, pushed := range []bool{false, true} {
			t.Run(fmt.Sprintf("EnableBuffering=%s/pushed=%v", buffering, pushed), func(t *testing.T) {
				r, fake, clk := newPerItemCodes(), clocktest.New(testEpoch), clock.Clock(clock.Real{})
				r.set("A", xmlda.NewString("a"), xmlda.ErrorCode{})
				r.set("B", xmlda.NewString("0"), xmlda.ErrorCode{})
				events := make(chan backend.ChangeEvent)
				be := backend.Backend{Status: newTestStatus(), Reader: r}
				if pushed {
					be.Reader = pushedCodes{r, events}
				} else {
					clk = fake
				}
				h := newTestHandler(t, be, Config{ReapInterval: time.Hour, DefaultSamplingRate: time.Second, MaxResponseBytes: 5000}, clk)
				handle := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, opElement("Subscribe", `ReturnValuesOnReply="true"`,
					`<ItemList EnableBuffering="`+buffering+`"><Items ItemName="A" ClientItemHandle="A"/><Items ItemName="B" ClientItemHandle="B"/></ItemList>`))).ServerSubHandle
				change := func(name, value string, code xmlda.ErrorCode) {
					if !pushed {
						r.set(name, xmlda.NewString(value), code)
						return
					}
					events <- backend.ChangeEvent{Ref: backend.ItemRef{ItemName: name}, ResultID: code,
						Sample: backend.ItemSample{Value: xmlda.NewString(value), Quality: xmlda.NewGoodQuality(), Timestamp: testEpoch}}
				}
				for i, s := range steps {
					if s.a != "" {
						change("A", s.a, impossible(s.code))
					}
					if i == 0 {
						change("B", "1", impossible("S_V"))
					}
					if pushed { // accepted once the others are done
						events <- backend.ChangeEvent{Ref: backend.ItemRef{ItemName: "none"}}
					} else {
						fake.Advance(time.Second)
					}
					got, resp := codedRefresh(t, h, "false", handle)
					if fmt.Sprint(got) != s.want || resp.DataBufferOverflow || (len(resp.Errors) == 1) != strings.Contains(s.want, "E_") {
						t.Errorf("refresh %d: %v, DataBufferOverflow %v, Errors %v; want %s", i, got, resp.DataBufferOverflow, resp.Errors, s.want)
					}
				}
			})
		}
	}
}

type pushedCodes struct {
	*perItemCodes
	events chan backend.ChangeEvent
}

func (b pushedCodes) WatchItems(context.Context, []backend.WatchRequest) (<-chan backend.ChangeEvent, error) {
	return b.events, nil
}

// TestImpossibleCode_TakesNoRoom: how much room there is for the values of a reply
// that has to be reduced does not depend on a code that is not going to be in
// it, however long that is.
func TestImpossibleCode_TakesNoRoom(t *testing.T) {
	refresh := func(code xmlda.ErrorCode) string {
		clk, r := clocktest.New(testEpoch), newPerItemCodes()
		h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r},
			Config{ReapInterval: time.Hour, DefaultSamplingRate: time.Second, MaxResponseBytes: 8000}, clk)
		var list strings.Builder
		for _, name := range []string{"A", "B", "C", "D"} {
			r.set(name, xmlda.NewString("0"), xmlda.ErrorCode{})
			list.WriteString(`<Items ItemName="` + name + `" ClientItemHandle="` + name + `"/>`)
		}
		handle := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, opElement("Subscribe", `ReturnValuesOnReply="true"`,
			`<ItemList>`+list.String()+`</ItemList>`))).ServerSubHandle
		for _, name := range []string{"A", "B", "C"} {
			r.set(name, xmlda.NewString(strings.Repeat(strings.ToLower(name), 3000)), xmlda.ErrorCode{})
		}
		r.set("D", xmlda.NewString("d"), code)
		clk.Advance(time.Second)
		var out []string
		for range 3 {
			resp := decodeResponse[wire.SubscriptionPolledRefreshResponse](t, postSOAP(t, h, refreshBody("false", handle)))
			for _, l := range resp.RItemList {
				for _, iv := range l.Items {
					out = append(out, iv.ClientItemHandle+"="+codedEntry(t, iv, false))
				}
			}
			out = append(out, "|")
		}
		return strings.Join(out, " ")
	}
	long := strings.Repeat("x y", 2000)
	for _, tc := range []struct{ code, want xmlda.ErrorCode }{
		{xmlda.ErrorCode{QName: xmlda.QName{Space: "urn:v", Local: "S_" + long}}, xmlda.ErrorCode{}},
		{xmlda.ErrorCode{QName: xmlda.QName{Space: "urn:v", Local: "E_" + long}}, xmlda.ErrFail},
	} {
		if got, want := refresh(tc.code), refresh(tc.want); got != want || strings.Contains(got, "E_OUTOFMEMORY") {
			t.Errorf("%s: %s\nwant, as with the code that is sent instead: %s", tc.code.Local[:2], got, want)
		}
	}
}
