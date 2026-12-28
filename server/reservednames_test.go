package server

import (
	"context"
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/internal/soap"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestRequest_ReservedNamesAreNotRedeclared: xml and xmlns, and the namespaces
// they stand for, belong together and to nobody else (Namespaces in XML 1.0 §3,
// "Reserved Prefixes and Namespace Names"). A request in which that is not so is
// refused as a whole, wherever the declaration is and whether or not it is used,
// and the backend is not asked for anything.
func TestRequest_ReservedNamesAreNotRedeclared(t *testing.T) {
	const xmlNS, xmlnsNS = "http://www.w3.org/XML/1998/namespace", "http://www.w3.org/2000/xmlns/"
	calls := 0
	be := backend.Backend{Status: newTestStatus(),
		Reader: funcReader(func(_ context.Context, items []backend.ReadRequestItem) (readResults, error) {
			calls++
			return make(readResults, len(items)), nil
		}),
		Writer: funcWriter(func(_ context.Context, items []backend.WriteRequestItem) (writeResults, error) {
			calls++
			return make(writeResults, len(items)), nil
		}),
		Properties: funcProperties(func(reqs []backend.PropertyRequest) []backend.Result[[]backend.Property] {
			calls++
			return make([]backend.Result[[]backend.Property], len(reqs))
		}),
		Browser: &testBrowser{},
	}
	h := newTestHandler(t, be, Config{}, nil)
	head := `<e:Envelope xmlns:e="` + soap.NS11 + `" xmlns:o="` + xmlda.Namespace + `" xmlns:xsd="` + xmlda.XSDNamespace + `" xmlns:xsi="` + wire.XSINamespace + `" xmlns:v="urn:v" `
	write := func(items string) string { return `<o:Write><o:ItemList>` + items + `</o:ItemList></o:Write>` }
	value := func(value string) string {
		return write(`<o:Items ItemName="B"><o:Value xsi:type="xsd:int">1</o:Value></o:Items><o:Items ItemName="A">` + value + `</o:Items>`)
	}
	// The declaration goes to @, and P is a prefix that it declares.
	bodies := map[string]string{
		"GetStatus":                 `<o:GetStatus @/>`,
		"Read":                      `<o:Read><o:ItemList @><o:Items ItemName="A"/></o:ItemList></o:Read>`,
		"Read, type":                `<o:Read><o:ItemList><o:Items ItemName="A" ReqType="P:int" @/></o:ItemList></o:Read>`,
		"Read, options":             `<o:Read><o:Options @/><o:ItemList><o:Items ItemName="A"/></o:ItemList></o:Read>`,
		"Browse":                    `<o:Browse><o:PropertyNames @>P:a</o:PropertyNames></o:Browse>`,
		"GetProperties":             `<o:GetProperties><o:ItemIDs ItemName="A"/><o:PropertyNames @>P:a</o:PropertyNames></o:GetProperties>`,
		"Subscribe":                 `<o:Subscribe><o:ItemList><o:Items ItemName="A" ReqType="P:int" @/></o:ItemList></o:Subscribe>`,
		"SubscriptionPolledRefresh": `<o:SubscriptionPolledRefresh><o:ServerSubHandles @>x</o:ServerSubHandles></o:SubscriptionPolledRefresh>`,
		"SubscriptionCancel":        `<o:SubscriptionCancel ServerSubHandle="x" @/>`,
		"Write":                     `<o:Write @><o:ItemList><o:Items ItemName="A"><o:Value xsi:type="xsd:int">1</o:Value></o:Items></o:ItemList></o:Write>`,
		"Write, result code":        write(`<o:Items ItemName="A" ResultID="P:a" @><o:Value xsi:type="xsd:int">1</o:Value></o:Items>`),
		"Write, type":               value(`<o:Value xsi:type="P:T" @>1</o:Value>`),
		"Write, type outside":       strings.Replace(value(`<o:Value xsi:type="P:T">1</o:Value>`), "<o:ItemList", "<o:ItemList @", 1),
		"Write, QName":              value(`<o:Value xsi:type="xsd:QName" @>P:a</o:Value>`),
		"Write, type in an array":   value(`<o:Value xsi:type="o:ArrayOfAnyType"><o:anyType xsi:type="P:T" @>1</o:anyType></o:Value>`),
		"Write, element name":       value(`<o:Value xsi:type="v:T" @><P:a/></o:Value>`),
		"Write, attribute name":     value(`<o:Value xsi:type="v:T"><a P:b="1" @/></o:Value>`),
		"Write, not used":           value(`<o:Value xsi:type="v:T"><a @/></o:Value>`),
		"unknown element":           `<o:GetStatus/><v:x @/>`,
	}
	post := func(attrs, body, declaration, prefix string) string {
		doc := strings.NewReplacer("@", declaration, "P:", prefix).Replace(head + attrs + `><e:Body>` + body + `</e:Body></e:Envelope>`)
		return readBody(t, postSOAP(t, h, doc))
	}
	for _, tc := range []struct{ declaration, prefix string }{
		{`xmlns:xml="urn:x"`, "xml:"},
		{`xmlns:xml=""`, "xml:"},
		{`xmlns:xml=" ` + xmlNS + `"`, "xml:"},
		{`xmlns:xml="` + xmlnsNS + `"`, "xml:"},
		{`xmlns:p="` + xmlNS + `"`, "p:"},
		{`xmlns="` + xmlNS + `"`, ""},
		{`xmlns:xmlns="urn:x"`, "xmlns:"},
		{`xmlns:xmlns="` + xmlnsNS + `"`, "xmlns:"},
		{`xmlns:p="` + xmlnsNS + `"`, "p:"},
		{`xmlns:p="http://www.w3.org/2000/xmlns&#x2F;"`, "p:"},
		{`xmlns="` + xmlnsNS + `"`, ""},
	} {
		for name, body := range bodies {
			calls = 0
			raw := post("", body, tc.declaration, tc.prefix)
			if !strings.Contains(raw, "Fault>") || !strings.Contains(raw, "malformed request") || !strings.Contains(raw, ":Client<") || calls != 0 {
				t.Errorf("%s with %s: %d calls of the backend, want a fault and none:\n%.600s", name, tc.declaration, calls, raw)
			}
		}
		if raw := post(tc.declaration, bodies["GetStatus"], "", ""); !strings.Contains(raw, "malformed request") {
			t.Errorf("Envelope with %s: %.600s", tc.declaration, raw)
		}
	}
	// "It MAY, but need not, be declared", and a longer name is another one.
	for _, tc := range []struct{ declaration, prefix string }{
		{`xmlns:xml="` + xmlNS + `"`, "xml:"},
		{`xmlns:xml="http://www.w3.org/XML/1998/name&#x73;pace"`, "xml:"},
		{`xmlns:xmlx="urn:x"`, "xmlx:"},
		{`xmlns:p="` + xmlNS + `x"`, "p:"},
		{`xmlns:XML="urn:x"`, "XML:"},
	} {
		for name, body := range bodies {
			if raw := post("", body, tc.declaration, tc.prefix); strings.Contains(raw, "malformed request") {
				t.Errorf("%s with %s is refused: %.600s", name, tc.declaration, raw)
			}
		}
	}
}
