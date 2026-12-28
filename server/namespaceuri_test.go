package server

import (
	"testing"

	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestVendorValue_NamespacesAreURIs: a value of a vendor's type is sent on to
// other clients with the namespaces it uses. One that is no URI, or has a } in
// it, with which Python's ElementTree writes names, costs them the whole reply.
func TestVendorValue_NamespacesAreURIs(t *testing.T) {
	const good = `urn:w`
	for _, uri := range []string{"%zz", "urn:a}b", "urn:\uFFFD", "a#b#c"} {
		q := `xmlns:q="` + uri + `"`
		expectRefused(t, []string{
			`<Value ` + q + ` xsi:type="q:T">1</Value>`,
			`<Value ` + q + ` xsi:type="q:T" xsi:nil="true"/>`,
			`<Value ` + q + ` xsi:type="opc:ArrayOfAnyType"><anyType xsi:type="q:T">1</anyType></Value>`,
			`<Value ` + q + ` xsi:type="v:T"><q:a/></Value>`,
			`<Value ` + q + ` xsi:type="v:T"><a q:b="1"/></Value>`,
			`<Value xsi:type="v:T"><a ` + q + `/></Value>`,
			`<Value xsi:type="v:T"><a xmlns="` + uri + `"/></Value>`,
			`<Value ` + q + ` xsi:type="xsd:QName">q:a</Value>`,
		})
	}
	codes, got := writeValues(t, `<Value xmlns:q="`+good+`" xsi:type="q:T"><q:a xmlns="" xmlns:r="a b"/></Value>`,
		`<Value xmlns:q="%zz" xsi:type="v:T"><a/></Value>`) // not used, so not sent on
	for i, code := range codes {
		if code != "" || got[i] == nil {
			t.Errorf("value %d: %q", i, code)
		}
	}
	for _, uri := range []string{"%zz", "urn:a}b", "urn:\uFFFD"} {
		array := xmlda.NewArrayValue(xmlda.NewAnyArray([]xmlda.Value{xmlda.NewNil(xmlda.QName{Space: uri, Local: "T"})}))
		resp := decodeResponse[wire.ReadResponse](t, postSOAP(t, costHandler(t, array, Config{}), readRequestBody([]string{"A"})))
		if it := resp.RItemList.Items[0]; it.ResultID != xmlda.ErrFail || it.Value != nil {
			t.Errorf("%q: %+v, want E_FAIL and no value", uri, it)
		}
	}
}
