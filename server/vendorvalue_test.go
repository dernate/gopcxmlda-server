package server

import (
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestVendorValue_CannotBreakOtherClientsResponses writes vendor-typed
// values the way one client does and reads them back the way another does.
// The response has to stay readable, for the healthy item next to them
// above all; a value no response could carry is refused as that item's
// E_BADTYPE and never reaches the backend.
func TestVendorValue_CannotBreakOtherClientsResponses(t *testing.T) {
	be, _, reader := newRWBackend(t)
	healthy := backend.ItemRef{ItemName: "healthy"}
	reader.Set(healthy, xmlda.NewInt32(7))
	for _, name := range []string{"lang", "prefixes", "duplicate", "unbound"} {
		reader.Set(backend.ItemRef{ItemName: name}, xmlda.NewString("initial"))
	}
	h := newTestHandler(t, be, Config{}, clock.Real{})

	item := func(name, content string) string {
		return `<Items ItemName="` + name + `" ClientItemHandle="` + name + `"><Value xsi:type="v:T">` + content + `</Value></Items>`
	}
	body := soapEnvelopeOpen + `<Write xmlns="` + xmlda.Namespace + `" xmlns:xsi="` + xmlda.XSINamespace +
		`" xmlns:v="urn:v" xmlns:opc="urn:not-opc" ReturnValuesOnReply="true"><ItemList>` +
		item("lang", `<a xml:lang="de"/>`) +
		item("prefixes", `<v:a/><opc:b/>`) +
		item("duplicate", `<a k="1" k="2"/>`) +
		item("unbound", `<nope:a/>`) +
		`</ItemList></Write>` + soapEnvelopeClose

	raw := readBody(t, postSOAP(t, h, body))
	assertUniqueAttrs(t, []byte(raw))
	written := decodeResponseFrom[xmlda.WriteResponse](t, raw)
	for name, want := range map[string]xmlda.ErrorCode{
		"lang": {}, "prefixes": {}, "duplicate": xmlda.ErrBadType, "unbound": xmlda.ErrBadType,
	} {
		if got := itemByHandle(t, written.RItemList.Items, name).ResultID; got != want {
			t.Errorf("writing %q: ResultID %v, want %v", name, got, want)
		}
		if stored := reader.values[backend.ItemRef{ItemName: name}].IsUnknown(); stored != want.IsZero() {
			t.Errorf("%q reached the backend: %v", name, stored)
		}
	}

	raw = readBody(t, postSOAP(t, h, readRequestBody([]string{"lang", "prefixes", "healthy"})))
	assertUniqueAttrs(t, []byte(raw))
	for _, want := range []string{`<a xml:lang="de"></a>`, `<opc:b></opc:b>`, `xmlns:opc="urn:not-opc"`} {
		if !strings.Contains(raw, want) {
			t.Errorf("the response lacks %s:\n%s", want, raw)
		}
	}
	read := decodeResponseFrom[xmlda.ReadResponse](t, raw)
	if v := read.RItemList.Items[2].Value; v == nil || !v.Equal(xmlda.NewInt32(7)) {
		t.Errorf("the healthy item was lost: %+v", read.RItemList.Items[2])
	}
}
