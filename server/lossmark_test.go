package server

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestPolledRefresh_LossIsMarkedWhateverTheCode: that an item has lost changes is
// said by S_DATAQUEUEOVERFLOW on the oldest that is left ("The individual items
// will indicate whether they were impacted", §3.6.2), also if the backend has
// given that a success code. An error stays, and the next one says it.
func TestPolledRefresh_LossIsMarkedWhateverTheCode(t *testing.T) {
	codes := map[byte]xmlda.ErrorCode{
		'.': {}, 'c': xmlda.SuccessClamp, 'v': {QName: xmlda.QName{Space: "urn:v", Local: "S_VENDOR"}}, 'u': impossible("S_V"),
		'e': xmlda.ErrAccessDenied, 'E': xmlda.ErrServerState,
	}
	names := map[string]string{"S_DATAQUEUEOVERFLOW": "!", "S_CLAMP": "c", "S_VENDOR": "v", "": ".", "E_ACCESS_DENIED": "e", "E_SERVERSTATE": "E"}
	// Each letter is the code of a change. The buffer has room for three.
	for _, tc := range []struct{ changes, want string }{
		{".....", "!.."},
		{"ccccc", "!cc"},
		{"vvvvv", "!vv"},
		{"uuuuu", "!.."}, // a code that cannot be sent is left out
		{"..c.v", "!.v"},
		{"..ucv", "!cv"},
		{"..ecv", "e!v"},
		{"..eEc", "eE!"},
		{"..eEe", "eEe"},
		{"ccc", "ccc"}, // nothing is lost
	} {
		for _, pushed := range []bool{false, true} {
			for _, all := range []string{"false", "true"} {
				t.Run(fmt.Sprintf("%s/pushed=%v/ReturnAllItems=%s", tc.changes, pushed, all), func(t *testing.T) {
					r, fake, clk := newPerItemCodes(), clocktest.New(testEpoch), clock.Clock(clock.Real{})
					r.set("A", xmlda.NewString("first"), xmlda.ErrorCode{})
					events := make(chan backend.ChangeEvent)
					be := backend.Backend{Status: newTestStatus(), Reader: r}
					if pushed {
						be.Reader = pushedCodes{r, events}
					} else {
						clk = fake
					}
					h := newTestHandler(t, be, Config{ReapInterval: time.Hour, DefaultSamplingRate: time.Second, MaxBufferedSamplesPerItem: 3}, clk)
					handle := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, opElement("Subscribe", `ReturnValuesOnReply="true"`,
						`<ItemList EnableBuffering="true"><Items ItemName="A"/></ItemList>`))).ServerSubHandle
					record := func(changes, value string) {
						for i := range changes {
							v, code := xmlda.NewString(fmt.Sprint(value, i)), codes[changes[i]]
							if pushed {
								events <- backend.ChangeEvent{Ref: backend.ItemRef{ItemName: "A"}, ResultID: code,
									Sample: backend.ItemSample{Value: v, Quality: xmlda.NewGoodQuality(), Timestamp: testEpoch}}
								events <- backend.ChangeEvent{Ref: backend.ItemRef{ItemName: "none"}}
							} else {
								r.set("A", v, code)
								fake.Advance(time.Second)
							}
						}
					}
					record(tc.changes, "v")
					refresh := func(all string) (string, bool) {
						resp := decodeResponse[wire.SubscriptionPolledRefreshResponse](t, postSOAP(t, h, refreshBody(all, handle)))
						var got strings.Builder
						for _, l := range resp.RItemList {
							for _, iv := range l.Items {
								name, ok := names[iv.ResultID.Local]
								if !ok || (iv.Value != nil) == iv.ResultID.IsError() {
									t.Errorf("code %v, value %v", iv.ResultID, iv.Value)
								}
								got.WriteString(name)
							}
						}
						return got.String(), resp.DataBufferOverflow
					}
					// A client that did not get the reply is told again, one that did is not.
					postLossy(h, refreshBody(all, handle), "while writing", nil)
					lost := len(tc.changes) > 3
					if got, overflow := refresh(all); got != tc.want || overflow != lost {
						t.Errorf("%q with DataBufferOverflow %v, want %q and %v", got, overflow, tc.want, lost)
					}
					record("c", "w")
					if got, overflow := refresh("false"); got != "c" || overflow {
						t.Errorf("then %q with DataBufferOverflow %v, want the backend's code and no overflow", got, overflow)
					}
				})
			}
		}
	}
}

// TestPolledRefresh_LossOfAReducedReplyIsMarked: the same if it is the size of the
// reply that costs an item its older changes.
func TestPolledRefresh_LossOfAReducedReplyIsMarked(t *testing.T) {
	long := "S_" + strings.Repeat("V", 700)
	for name, tc := range map[string]struct {
		codes []xmlda.ErrorCode
		want  string
	}{
		"clamped":       {[]xmlda.ErrorCode{xmlda.SuccessClamp, xmlda.SuccessClamp, xmlda.SuccessClamp, xmlda.SuccessClamp}, "!*"},
		"not possible":  {[]xmlda.ErrorCode{impossible("S_V"), impossible("S_V"), impossible("S_V"), impossible("S_V")}, "!."},
		"long":          {[]xmlda.ErrorCode{{}, {}, {}, {QName: xmlda.QName{Space: "urn:v", Local: long}}}, "!*"},
		"long, before":  {[]xmlda.ErrorCode{{}, {}, {QName: xmlda.QName{Space: "urn:v", Local: long}}, {}}, "!."},
		"error at last": {[]xmlda.ErrorCode{{}, xmlda.SuccessClamp, xmlda.SuccessClamp, xmlda.ErrAccessDenied}, "!!*"},
	} {
		t.Run(name, func(t *testing.T) {
			clk, r := clocktest.New(testEpoch), newPerItemCodes()
			r.set("A", xmlda.NewString("0"), xmlda.ErrorCode{})
			h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r},
				Config{ReapInterval: time.Hour, DefaultSamplingRate: time.Second, MaxResponseBytes: 10_000}, clk)
			handle := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, opElement("Subscribe", `ReturnValuesOnReply="true"`,
				`<ItemList EnableBuffering="true"><Items ItemName="A"/></ItemList>`))).ServerSubHandle
			for i, code := range tc.codes {
				r.set("A", xmlda.NewString(fmt.Sprint(i)+strings.Repeat("v", 3000)), code)
				clk.Advance(time.Second)
			}
			resp := decodeResponse[wire.SubscriptionPolledRefreshResponse](t, postSOAP(t, h, refreshBody("false", handle)))
			got := ""
			for _, iv := range resp.RItemList[0].Items {
				switch {
				case iv.ResultID == xmlda.SuccessDataQueueOverflow:
					got += "!"
				case iv.ResultID.IsZero():
					got += "."
				default:
					got += "*"
				}
			}
			if !strings.HasPrefix(got, "!") || strings.Count(got, "!") != 1 || !resp.DataBufferOverflow || len(got) < 2 {
				t.Errorf("%q with DataBufferOverflow %v, want two changes or more, and the first marked", got, resp.DataBufferOverflow)
			}
			if name != "error at last" && got != tc.want {
				t.Errorf("%q, want %q", got, tc.want)
			}
		})
	}
}

// TestPolledRefresh_MarkIsMeasured: what an entry takes depends on whether it gets
// the mark in place of its own code, which is known last. If that were measured too
// small, the reply would be too large after all, and be cut down to one change.
func TestPolledRefresh_MarkIsMeasured(t *testing.T) {
	vendor := func(n int) xmlda.ErrorCode {
		return xmlda.ErrorCode{QName: xmlda.QName{Space: "urn:v", Local: "S_" + strings.Repeat("V", n)}}
	}
	long, none := vendor(700), xmlda.ErrorCode{}
	for name, codes := range map[string][4]xmlda.ErrorCode{
		"none":              {},
		"the newest":        {none, none, none, long},
		"the one before":    {none, none, long, none},
		"all but the first": {none, long, long, long},
		"all":               {long, long, long, long},
		"short ones":        {xmlda.SuccessClamp, xmlda.SuccessClamp, xmlda.SuccessClamp, xmlda.SuccessClamp},
		"short, then none":  {none, none, none, xmlda.SuccessClamp},
	} {
		most := 0
		for limit := int64(5000); limit < 18_000; limit += 60 {
			clk, r := clocktest.New(testEpoch), newPerItemCodes()
			r.set("A", xmlda.NewString("0"), none)
			h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r},
				Config{ReapInterval: time.Hour, DefaultSamplingRate: time.Second, MaxResponseBytes: limit}, clk)
			handle := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, opElement("Subscribe", `ReturnValuesOnReply="true"`,
				`<ItemList EnableBuffering="true"><Items ItemName="A"/></ItemList>`))).ServerSubHandle
			for i, code := range codes {
				r.set("A", xmlda.NewString(fmt.Sprint(i)+strings.Repeat("v", 3000)), code)
				clk.Advance(time.Second)
			}
			resp := decodeResponse[wire.SubscriptionPolledRefreshResponse](t, postSOAP(t, h, refreshBody("false", handle)))
			n := len(resp.RItemList[0].Items)
			if n < most {
				t.Errorf("%s: %d changes with a limit of %d bytes, %d with less", name, n, limit, most)
				break
			}
			most = n
		}
		if most != 4 {
			t.Errorf("%s: never more than %d changes", name, most)
		}
	}
}

// TestSubscribe_RevisedRateIsToldWhateverTheCode: "If error conditions (like …
// unsupported rate) are detected by the server, then Item Elements will be
// returned" (§3.5.2, p.59), also if the backend has given the value a success code,
// which gives way as it does to S_DATAQUEUEOVERFLOW. An error stays.
func TestSubscribe_RevisedRateIsToldWhateverTheCode(t *testing.T) {
	vendor := xmlda.ErrorCode{QName: xmlda.QName{Space: "urn:v", Local: "S_VENDOR"}}
	for name, tc := range map[string]struct{ code, slow, asked, refreshed xmlda.ErrorCode }{
		"none":        {xmlda.ErrorCode{}, xmlda.SuccessUnsupportedRate, xmlda.ErrorCode{}, xmlda.ErrorCode{}},
		"clamped":     {xmlda.SuccessClamp, xmlda.SuccessUnsupportedRate, xmlda.SuccessClamp, xmlda.SuccessClamp},
		"vendor":      {vendor, xmlda.SuccessUnsupportedRate, vendor, vendor},
		"not to send": {impossible("S_V"), xmlda.SuccessUnsupportedRate, xmlda.ErrorCode{}, xmlda.ErrorCode{}},
		"error":       {xmlda.ErrAccessDenied, xmlda.ErrAccessDenied, xmlda.ErrAccessDenied, xmlda.ErrorCode{}},
	} {
		for _, returned := range []string{"true", "false"} {
			t.Run(name+"/ReturnValuesOnReply="+returned, func(t *testing.T) {
				r := newPerItemCodes()
				for _, item := range []string{"slow", "asked"} {
					r.set(item, xmlda.NewString("v"), tc.code)
				}
				h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r},
					Config{ReapInterval: time.Hour, MinSamplingRate: time.Second}, clocktest.New(testEpoch))
				resp := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, opElement("Subscribe", `ReturnValuesOnReply="`+returned+`"`,
					`<ItemList><Items ItemName="slow" ClientItemHandle="slow" RequestedSamplingRate="10"/>`+
						`<Items ItemName="asked" ClientItemHandle="asked" RequestedSamplingRate="1000"/></ItemList>`)))
				want := map[string]xmlda.ErrorCode{"slow": tc.slow, "asked": tc.asked}
				if returned == "false" && tc.asked.IsZero() {
					delete(want, "asked")
				}
				for _, it := range resp.RItemList.Items {
					iv := it.ItemValue
					code, ok := want[iv.ClientItemHandle]
					if delete(want, iv.ClientItemHandle); !ok || iv.ResultID != code || it.RevisedSamplingRate != 1000 {
						t.Errorf("item %s: code %v at rate %d, want %v at 1000, listed %v", iv.ClientItemHandle, iv.ResultID, it.RevisedSamplingRate, code, ok)
					}
					if (iv.Value != nil) != (returned == "true" && !code.IsError()) {
						t.Errorf("item %s: value %v", iv.ClientItemHandle, iv.Value)
					}
				}
				if len(want) != 0 {
					t.Errorf("not listed: %v", want)
				}
				if tc.code.IsError() {
					return
				}
				// The rate is no matter of the value: with that comes the backend's code.
				res := decodeResponse[wire.SubscriptionPolledRefreshResponse](t, postSOAP(t, h, refreshBody("true", resp.ServerSubHandle)))
				for _, iv := range res.RItemList[0].Items {
					if iv.ResultID != tc.refreshed || iv.Value == nil {
						t.Errorf("refresh: item %s: %v, want %v", iv.ClientItemHandle, iv.ResultID, tc.refreshed)
					}
				}
			})
		}
	}
}
