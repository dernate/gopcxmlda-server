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
// after others that cannot be sent get E_OUTOFMEMORY, because looking at values
// has a limit. Their first values were never delivered unless they changed.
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
				if s := strings.Join(got, " "); s != "E_FAIL E_FAIL E_FAIL"+strings.Repeat(" E_OUTOFMEMORY", 5)+" " {
					t.Fatalf("Subscribe answered %s", s)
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
