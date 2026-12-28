package server

import (
	"encoding/xml"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestArrayValue_HasOneTimestamp: "If the Item Value is an array, then there is
// a single Timestamp which will be associated with all array elements" (§2.5.5,
// p.19).
func TestArrayValue_HasOneTimestamp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newTestReader()
		ref := backend.ItemRef{ItemName: "A"}
		r.Set(ref, xmlda.NewArrayValue(xmlda.NewInt32Array([]int32{1, 2, 3})))
		h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r},
			Config{ReapInterval: time.Hour}, bubbleClock{})
		defer h.BeginShutdown()

		check := func(what, raw string) {
			t.Helper()
			// On which elements a Timestamp stands, as an attribute or as an
			// element of its own.
			var on []string
			values := 0
			d := xml.NewDecoder(strings.NewReader(raw))
			for {
				tok, err := d.Token()
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				el, ok := tok.(xml.StartElement)
				if !ok {
					continue
				}
				if el.Name.Local == "int" {
					values++
				}
				if el.Name.Local == "Timestamp" {
					on = append(on, "element")
				}
				for _, a := range el.Attr {
					if a.Name.Local == "Timestamp" {
						on = append(on, el.Name.Local)
					}
				}
			}
			if values != 3 || !slices.Equal(on, []string{"Items"}) {
				t.Errorf("%s: %d values, Timestamp on %q; want 3 values and one Timestamp, on the item\n%s", what, values, on, raw)
			}
		}
		check("Read", readBody(t, postSOAP(t, h, opElement("Read", "",
			`<Options ReturnItemTime="true"/><ItemList><Items ItemName="A"/></ItemList>`))))
		sub := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, opElement("Subscribe", `ReturnValuesOnReply="false"`,
			`<Options ReturnItemTime="true"/><ItemList RequestedSamplingRate="1000"><Items ItemName="A"/></ItemList>`)))
		r.Set(ref, xmlda.NewArrayValue(xmlda.NewInt32Array([]int32{4, 5, 6})))
		time.Sleep(3 * time.Second)
		check("refresh", readBody(t, postSOAP(t, h, opElement("SubscriptionPolledRefresh", "",
			`<Options ReturnItemTime="true"/><ServerSubHandles>`+sub.ServerSubHandle+`</ServerSubHandles>`))))
	})
}
