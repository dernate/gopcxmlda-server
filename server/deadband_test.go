package server

import (
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestHandleSubscribe_DeadbandOfTheRange: a Deadband counts in percent of the
// range that GetProperties shows for the item (§3.5.1, p.57), for the list as
// well as for an item.
func TestHandleSubscribe_DeadbandOfTheRange(t *testing.T) {
	ranged, plain := backend.ItemRef{ItemName: "ranged"}, backend.ItemRef{ItemName: "plain"}
	r, clk := newTestReader(), clocktest.New(testEpoch)
	h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r, Properties: &testProperties{props: map[backend.ItemRef][]backend.Property{
		ranged: {{ID: xmlda.PropHighEU, Value: xmlda.NewFloat64(350)}, {ID: xmlda.PropLowEU, Value: xmlda.NewFloat64(250)}},
		plain:  {{ID: xmlda.PropDataType, Value: xmlda.NewQNameValue(xmlda.QName{Space: xmlda.XSDNamespace, Local: "double"})}},
	}}}, Config{ReapInterval: time.Hour}, clk)
	set := func(v float64) {
		for _, ref := range []backend.ItemRef{ranged, plain} {
			r.Set(ref, xmlda.NewFloat64(v))
		}
	}
	for name, attrs := range map[string][2]string{
		"list":                    {`Deadband="1"`, ""},
		"item":                    {"", `Deadband="1"`},
		"item overrides the list": {`Deadband="50"`, `Deadband="1"`},
	} {
		set(300)
		sub := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, opElement("Subscribe", `ReturnValuesOnReply="true"`,
			`<ItemList RequestedSamplingRate="1000" `+attrs[0]+`><Items ItemName="ranged" ClientItemHandle="r" `+attrs[1]+`/><Items ItemName="plain" ClientItemHandle="p" `+attrs[1]+`/></ItemList>`)))
		for _, step := range []struct {
			to      float64
			changed int
		}{{300.5, 1}, {302, 2}, {301.5, 1}} { // the item without a range always changes
			set(step.to)
			clk.Advance(time.Second)
			_, got := refresh(t, h, sub.ServerSubHandle, false)
			n := 0
			for _, l := range got.RItemList {
				n += len(l.Items)
			}
			if n != step.changed {
				t.Errorf("%s: %d items changed with the step to %v, want %d", name, n, step.to, step.changed)
			}
		}
	}
}
