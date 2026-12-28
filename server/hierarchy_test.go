package server

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// "A value specified for an item will override the value on list level"
// (§3.5.1, pp.56-57, hierarchical parameters of Subscribe).

// byHandle returns the values of items as text with their types, by
// ClientItemHandle.
func byHandle(items []wire.ItemValue) map[string]string {
	out := map[string]string{}
	for _, iv := range items {
		if iv.Value == nil {
			continue
		}
		s, err := iv.Value.ConvertTo(xmlda.TypeString)
		if err != nil {
			s = xmlda.NewString(err.Error())
		}
		text, _ := s.StringValue()
		out[iv.ClientItemHandle] += iv.Value.TypeName().Local + ":" + text + " "
	}
	return out
}

func TestSubscribe_ItemEnableBufferingOverridesTheList(t *testing.T) {
	for name, tc := range map[string]struct {
		list, item string
		// what the item that says it itself and the one that does not have
		// to report after two changes.
		own, inherited string
	}{
		"list true, item false": {"true", "false", "string:c ", "string:b string:c "},
		"list false, item true": {"false", "true", "string:b string:c ", "string:c "},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newTestReader()
				ref := backend.ItemRef{ItemName: "A"}
				r.Set(ref, xmlda.NewString("a"))
				h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r},
					Config{ReapInterval: time.Hour}, bubbleClock{})
				defer h.BeginShutdown()
				sub := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, opElement("Subscribe", `ReturnValuesOnReply="true"`,
					`<ItemList EnableBuffering="`+tc.list+`" RequestedSamplingRate="1000">`+
						`<Items ItemName="A" ClientItemHandle="own" EnableBuffering="`+tc.item+`"/>`+
						`<Items ItemName="A" ClientItemHandle="inherited"/></ItemList>`)))
				for _, v := range []string{"b", "c"} {
					r.Set(ref, xmlda.NewString(v))
					time.Sleep(3 * time.Second)
				}
				_, got := refresh(t, h, sub.ServerSubHandle, false)
				if len(got.RItemList) != 1 {
					t.Fatalf("got %+v", got.RItemList)
				}
				values := byHandle(got.RItemList[0].Items)
				if values["own"] != tc.own || values["inherited"] != tc.inherited {
					t.Errorf("got %q, want own %q and inherited %q", values, tc.own, tc.inherited)
				}
			})
		})
	}
}

// TestSubscribe_ItemReqTypeOverridesTheList: and a blank ReqType on an item is
// not the same as none. It asks for the item's own type (§3.1.3, p.29), and so
// overrides the list's too.
func TestSubscribe_ItemReqTypeOverridesTheList(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newTestReader()
		ref := backend.ItemRef{ItemName: "A"}
		r.Set(ref, xmlda.NewFloat64(5))
		h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r},
			Config{ReapInterval: time.Hour}, bubbleClock{})
		defer h.BeginShutdown()
		sub := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, opElement("Subscribe", `ReturnValuesOnReply="true"`,
			`<ItemList ReqType="xsd:string" RequestedSamplingRate="1000">`+
				`<Items ItemName="A" ClientItemHandle="int" ReqType="xsd:int"/>`+
				`<Items ItemName="A" ClientItemHandle="blank" ReqType=""/>`+
				`<Items ItemName="A" ClientItemHandle="list"/></ItemList>`)))
		check := func(what string, items []wire.ItemValue, v string) {
			t.Helper()
			got := byHandle(items)
			for handle, want := range map[string]string{"int": "int:", "blank": "double:", "list": "string:"} {
				if got[handle] != want+v+" " {
					t.Errorf("%s: %s has %q, want %q", what, handle, got[handle], want+v)
				}
			}
		}
		var first []wire.ItemValue
		for _, it := range sub.RItemList.Items {
			first = append(first, it.ItemValue)
		}
		check("Subscribe", first, "5")
		r.Set(ref, xmlda.NewFloat64(7))
		time.Sleep(3 * time.Second)
		_, got := refresh(t, h, sub.ServerSubHandle, false)
		if len(got.RItemList) != 1 {
			t.Fatalf("got %+v", got.RItemList)
		}
		check("refresh", got.RItemList[0].Items, "7")
	})
}
