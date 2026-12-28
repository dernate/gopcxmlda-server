package server

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestSubscribe_ValuesNotLookedAtComeWithARefresh: with ReturnValuesOnReply, items
// after others that cannot be sent get no value, because looking at values has a
// limit. Their first values were never delivered unless they changed. They have
// no error either, which would say that they are not subscribed.
func TestSubscribe_ValuesNotLookedAtComeWithARefresh(t *testing.T) {
	for _, buffering := range []string{"false", "true"} {
		for _, all := range []string{"false", "true"} {
			t.Run("EnableBuffering="+buffering+"/ReturnAllItems="+all, func(t *testing.T) {
				clk, r := clocktest.New(testEpoch), newTestReader()
				var list strings.Builder
				for i := range 9 {
					name := fmt.Sprint(i)
					r.Set(backend.ItemRef{ItemName: name}, xmlda.NewInt32(int32(i)))
					if i < 3 { // cannot be encoded, and takes long to find out
						r.Set(backend.ItemRef{ItemName: name}, xmlda.NewArrayValue(xmlda.NewStringArray([]string{strings.Repeat("x", 40_000), "\x01"})))
					}
					if i == 8 { // the reply has its quality, which is all there is
						r.quality[backend.ItemRef{ItemName: name}] = xmlda.NewQuality(xmlda.QualityBad, xmlda.LimitNone, 0)
					}
					fmt.Fprintf(&list, `<Items ItemName="%s" ClientItemHandle="%s"/>`, name, name)
				}
				h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r},
					Config{ReapInterval: time.Hour, DefaultSamplingRate: time.Second, MaxResponseBytes: 100_000}, clk)
				sub := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, opElement("Subscribe", `ReturnValuesOnReply="true"`,
					`<ItemList EnableBuffering="`+buffering+`">`+list.String()+`</ItemList>`)))
				var got []string
				for _, it := range sub.RItemList.Items {
					got = append(got, it.ItemValue.ResultID.Local)
				}
				if s := strings.Join(got, " "); s != "E_FAIL E_FAIL E_FAIL"+strings.Repeat(" ", 6) {
					t.Fatalf("Subscribe answered %s", s)
				}
				for i, it := range sub.RItemList.Items[3:] {
					want := xmlda.QualityBadWaitingForInitialData
					if i == 5 {
						want = xmlda.QualityBad // the backend's
					}
					if q := it.ItemValue.Quality; q == nil || q.QualityField() != want {
						t.Errorf("item %d has the quality %v, want %s", 3+i, q, want)
					}
				}
				// The values of 3 to 7 follow, with a change of 7 in the meantime.
				r.Set(backend.ItemRef{ItemName: "7"}, xmlda.NewInt32(70))
				clk.Advance(time.Second)
				want := []string{"3=3 4=4 5=5 6=6 7=70", ""}
				if buffering == "true" {
					want[0] = "3=3 4=4 5=5 6=6 7=7 7=70"
				}
				for i, want := range want {
					if i > 0 {
						all = "false"
					}
					res := decodeResponse[wire.SubscriptionPolledRefreshResponse](t, postSOAP(t, h, refreshBody(all, sub.ServerSubHandle)))
					var got []string
					for _, l := range res.RItemList {
						for _, it := range l.Items {
							if it.ClientItemHandle == "8" && all == "false" {
								t.Errorf("refresh %d has the quality again", i)
							}
							if it.Value != nil {
								v, _ := it.Value.Int32()
								got = append(got, fmt.Sprintf("%s=%d", it.ClientItemHandle, v))
							}
						}
					}
					if s := strings.Join(got, " "); s != want || res.DataBufferOverflow {
						t.Errorf("refresh %d: %q (overflow %v), want %q", i, s, res.DataBufferOverflow, want)
					}
				}
			})
		}
	}
}

// TestSubscribe_ValuesNotLookedAtAreNoErrors: an item with an error in a
// SubscribeResponse is one that was rejected (§3.5.2, p.60), and "if the server
// does not have a value for some of the items at the time of Subscribe", the item
// comes without one. That is what an item is like whose value was not looked at.
// Its quality says so, as no quality at all would be a good one (§3.1.5, p.32), for
// which a value is due. If no values are asked for, there is nothing to say.
func TestSubscribe_ValuesNotLookedAtAreNoErrors(t *testing.T) {
	clamp := xmlda.SuccessClamp
	for name, tc := range map[string]struct {
		returned  string
		expensive int // items whose values take the work up, four of them all of it
	}{
		"with values":                    {"true", 4},
		"without values":                 {"false", 4},
		"without values, many of a sort": {"false", 6},
		"with values, many of a sort":    {"true", 6},
	} {
		t.Run(name, func(t *testing.T) {
			clk, r := clocktest.New(testEpoch), newPerItemCodes()
			var list strings.Builder
			add := func(name string, v xmlda.Value, code xmlda.ErrorCode, attrs string) {
				r.set(name, v, code)
				fmt.Fprintf(&list, `<Items ItemName="%s" ClientItemHandle="%s" %s/>`, name, name, attrs)
			}
			for i := range tc.expensive { // text of 64 KiB that is a number
				add(fmt.Sprint("x", i), xmlda.NewString("0.5"+strings.Repeat("0", 64<<10)), xmlda.ErrorCode{}, "")
			}
			seven := xmlda.NewString("7")
			add("plain", seven, xmlda.ErrorCode{}, "")
			add("clamped", seven, clamp, "")
			add("slow", seven, xmlda.ErrorCode{}, `RequestedSamplingRate="10"`)
			add("failed", seven, xmlda.ErrAccessDenied, "")
			add("no double", xmlda.NewArrayValue(xmlda.NewStringArray([]string{"7"})), xmlda.ErrorCode{}, "")
			h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r},
				Config{MaxResponseBytes: 200_000, MinSamplingRate: time.Second, ReapInterval: 24 * time.Hour}, clk)
			resp := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, opElement("Subscribe", `ReturnValuesOnReply="`+tc.returned+`"`,
				`<ItemList ReqType="xsd:double" RequestedSamplingRate="1000">`+list.String()+`</ItemList>`)))
			if resp.ServerSubHandle == "" {
				t.Fatal("no handle")
			}
			want := map[string]xmlda.ErrorCode{"clamped": clamp, "slow": xmlda.SuccessUnsupportedRate, "failed": xmlda.ErrAccessDenied, "no double": xmlda.ErrBadType}
			if tc.returned == "true" {
				want["plain"] = xmlda.ErrorCode{}
				for i := range tc.expensive {
					want[fmt.Sprint("x", i)] = xmlda.ErrorCode{}
				}
			}
			delivered := map[string]int{}
			for _, it := range resp.RItemList.Items {
				iv, handle := it.ItemValue, it.ItemValue.ClientItemHandle
				code, ok := want[handle]
				if !ok || iv.ResultID != code {
					t.Errorf("item %s has the code %v, want %v, listed %v", handle, iv.ResultID, code, ok)
				}
				delete(want, handle)
				if iv.Value != nil {
					delivered[handle]++
				} else if q := iv.Quality; !code.IsError() && tc.returned == "false" && q != nil {
					t.Errorf("item %s has the quality %v, but no value", handle, q)
				} else if !code.IsError() && tc.returned == "true" &&
					(q == nil || *q != xmlda.NewQuality(xmlda.QualityBadWaitingForInitialData, xmlda.LimitNone, 0)) {
					t.Errorf("item %s waits for its value, but has the quality %v", handle, q)
				}
				if !code.IsError() && it.RevisedSamplingRate == 0 {
					t.Errorf("item %s has no RevisedSamplingRate", handle)
				}
			}
			if len(want) != 0 {
				t.Errorf("not listed: %v", want)
			}
			if n := len(delivered); tc.returned == "true" && n != 4 || tc.returned == "false" && n != 0 {
				t.Errorf("values of %v in the reply", delivered)
			}
			var codes []string
			for _, e := range resp.Errors {
				codes = append(codes, e.ID.Local)
			}
			if s := strings.Join(codes, " "); strings.Contains(s, "E_OUTOFMEMORY") || len(codes) != 4 {
				t.Errorf("Errors for %s", s)
			}
			for range 3 {
				res := decodeResponse[wire.SubscriptionPolledRefreshResponse](t, postSOAP(t, h, refreshBody("false", resp.ServerSubHandle)))
				for _, l := range res.RItemList {
					for _, iv := range l.Items {
						if iv.Value == nil {
							t.Errorf("refresh: item %s without a value: %v", iv.ClientItemHandle, iv.ResultID)
						}
						delivered[iv.ClientItemHandle]++
					}
				}
			}
			for handle, n := range delivered {
				if n != 1 {
					t.Errorf("item %s had its value %d times", handle, n)
				}
			}
			if len(delivered) != tc.expensive+3 {
				t.Errorf("%d items had a value: %v", len(delivered), delivered)
			}
		})
	}
}
