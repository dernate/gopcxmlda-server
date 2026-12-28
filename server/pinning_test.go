package server

import (
	"runtime"
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestSubscribe_KeepsNothingOfTheRequestBody: a subscription keeps some
// strings of the request that created it, and a string that is a slice of
// something larger keeps all of it. With many subscriptions from large
// requests that would be the size of the requests, which no limit covers.
func TestSubscribe_KeepsNothingOfTheRequestBody(t *testing.T) {
	const size, subscriptions = 128 << 10, 12
	big := strings.Repeat("x", size)
	r := newTestReader()
	r.Set(backend.ItemRef{ItemPath: "path", ItemName: "A"}, xmlda.NewInt32(1))
	const item = `ItemPath="path" ItemName="A" ClientItemHandle="handle" ReqType="xsd:double" EnableBuffering="true"`

	for name, inner := range map[string]string{
		"comment":         `<!--` + big + `--><ItemList><Items ` + item + `/></ItemList>`,
		"rejected items":  `<ItemList><Items ` + item + `/>` + strings.Repeat(`<Items ItemName="unknown"/>`, 900) + `<!--` + big + `--></ItemList>`,
		"long identifier": `<ItemList><Items ` + item + `/><Items ItemName="` + big + `"/></ItemList>`,
		"long attribute":  `<ItemList><Items ` + item + ` RequestedSamplingRate="` + strings.Repeat(" ", size) + `1000" Deadband="` + strings.Repeat(" ", size) + `1"/></ItemList>`,
		"character data":  `<ItemList>` + big + `<Items ` + item + `>` + big + `</Items></ItemList>`,
	} {
		t.Run(name, func(t *testing.T) {
			h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r}, Config{}, nil)
			body := opElement("Subscribe", `ReturnValuesOnReply="true" SubscriptionPingRate="2147483647"`, inner)
			// The handles of polls are looked up, not kept.
			poll := refreshBody("true", "unknown"+big)
			before := liveHeap()
			for range subscriptions {
				handle := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, body)).ServerSubHandle
				if handle == "" {
					t.Fatal("no subscription")
				}
				_ = postSOAP(t, h, strings.Replace(poll, "<ServerSubHandles>", "<ServerSubHandles>"+handle+"</ServerSubHandles><ServerSubHandles>", 1))
			}
			if n := h.subs.Count(); n != subscriptions {
				t.Fatalf("%d subscriptions, want %d", n, subscriptions)
			}
			// One body out of the many there were.
			if grown := int64(liveHeap()) - int64(before); grown > size {
				t.Errorf("%d subscriptions hold %d bytes of heap", subscriptions, grown)
			}
			runtime.KeepAlive(h)
		})
	}
}
