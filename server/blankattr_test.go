package server

import (
	"testing"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestBlankAttributes_KeepTheDefaults: ReturnErrorText="" used to turn off
// the error texts, which are on by default (§3.1.6 p.34), and a blank
// boolean or number faulted Browse, GetProperties and a whole Read.
func TestBlankAttributes_KeepTheDefaults(t *testing.T) {
	be, _, reader := newMinimalBackend()
	reader.Set(backend.ItemRef{ItemName: "x"}, xmlda.NewInt32(1))
	be.Browser = &testBrowser{}
	be.Properties = &testProperties{props: map[backend.ItemRef][]backend.Property{{ItemName: "x"}: nil}}
	h := newTestHandler(t, be, Config{}, clock.Real{})
	request := func(op, attrs, inner string) string {
		return soapEnvelopeOpen + `<` + op + ` xmlns="` + xmlda.Namespace + `" ` + attrs + `>` + inner + `</` + op + `>` + soapEnvelopeClose
	}

	read := decodeResponse[wire.ReadResponse](t, postSOAP(t, h, request("Read", "",
		`<Options ReturnErrorText="" ReturnItemTime=""/><ItemList MaxAge=""><Items ItemName="x" MaxAge=""/><Items ItemName="none"/></ItemList>`)))
	if len(read.Errors) != 1 || read.Errors[0].Text == "" {
		t.Errorf("Errors = %+v, want one with a text", read.Errors)
	}
	if first := read.RItemList.Items[0]; !first.ResultID.IsZero() || first.Value == nil {
		t.Errorf("the item with a blank MaxAge: %+v", first)
	}

	flags := `ReturnAllProperties="" ReturnPropertyValues="" ReturnErrorText=""`
	decodeResponse[wire.BrowseResponse](t, postSOAP(t, h, request("Browse", flags+` MaxElementsReturned="" BrowseFilter=""`, "")))
	decodeResponse[wire.GetPropertiesResponse](t, postSOAP(t, h, request("GetProperties", flags, `<ItemIDs ItemName="x"/>`)))
}
