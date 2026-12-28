package server

import (
	"context"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

var valueStart = regexp.MustCompile(`<(?:\w+:)?Value\b[^>]*>`)

// TestNilValue_IsLeftOut: the schema (Appendix B) has no form for a Value that
// is nil: the element is not nillable, and an empty one is not valid for most
// types. It is optional, though, so in no reply does a nil value have one.
func TestNilValue_IsLeftOut(t *testing.T) {
	xsd := func(local string) xmlda.QName { return xmlda.QName{Space: xmlda.XSDNamespace, Local: local} }
	for name, null := range map[string]xmlda.Value{
		"int":                xmlda.NewNil(xsd("int")),
		"string":             xmlda.NewNil(xsd("string")),
		"no type":            xmlda.NewNil(xsd("anyType")),
		"array":              xmlda.NewNil(xmlda.QName{Space: xmlda.Namespace, Local: "ArrayOfInt"}),
		"a vendor's":         xmlda.NewNil(xmlda.QName{Space: "urn:v", Local: "T"}),
		"an impossible type": xmlda.NewNil(xmlda.QName{Space: "urn:\x01", Local: "no name"}),
		"never constructed":  {},
	} {
		for _, quality := range []xmlda.QualityField{xmlda.QualityGood, xmlda.QualityUncertain, xmlda.QualityBad, xmlda.QualityBadLastKnownValue} {
			t.Run(name+"/"+string(quality), func(t *testing.T) {
				null, fake := null, clocktest.New(testEpoch)
				props := []backend.Property{{ID: xmlda.PropValue, Value: null}}
				be := backend.Backend{Status: newTestStatus(),
					Reader: funcReader(func(_ context.Context, items []backend.ReadRequestItem) (readResults, error) {
						out := make(readResults, len(items))
						for i := range out {
							out[i].Value = backend.ItemSample{Value: null, Quality: xmlda.NewQuality(quality, xmlda.LimitNone, 0), Timestamp: testEpoch}
						}
						return out, nil
					}),
					Writer: funcWriter(func(_ context.Context, items []backend.WriteRequestItem) (writeResults, error) {
						return make(writeResults, len(items)), nil
					}),
					Properties: funcProperties(func([]backend.PropertyRequest) []backend.Result[[]backend.Property] {
						return []backend.Result[[]backend.Property]{{Value: props}}
					}),
					Browser: &testBrowser{result: backend.BrowseResult{Elements: []backend.BrowseElement{
						{Name: "A", IsItem: true, Ref: &backend.ItemRef{ItemName: "A"}, Properties: props}}}}}
				h := newTestHandler(t, be, Config{ReapInterval: time.Hour}, fake)

				const item = `<ItemList><Items ItemName="A" ClientItemHandle="A"/></ItemList>`
				subscribe := readBody(t, postSOAP(t, h, opElement("Subscribe", `ReturnValuesOnReply="true"`, item)))
				handle := decodeResponseFrom[wire.SubscribeResponse](t, subscribe).ServerSubHandle
				refresh := func(all string) string {
					return readBody(t, postSOAP(t, h, opElement("SubscriptionPolledRefresh", `ReturnAllItems="`+all+`"`,
						`<ServerSubHandles>`+handle+`</ServerSubHandles>`)))
				}
				const all = `ReturnAllProperties="true" ReturnPropertyValues="true"`
				for op, raw := range map[string]string{
					"Read":          readBody(t, postSOAP(t, h, opElement("Read", "", item))),
					"Write":         readBody(t, postSOAP(t, h, writeBody("true", "", writeItem("A", intValue)))),
					"Subscribe":     subscribe,
					"PolledRefresh": refresh("true"),
					"GetProperties": readBody(t, postSOAP(t, h, opElement("GetProperties", all, `<ItemIDs ItemName="A"/>`))),
					"Browse":        readBody(t, postSOAP(t, h, opElement("Browse", all, ""))),
				} {
					if v := valueStart.FindString(raw); v != "" || strings.Contains(raw, "nil=") {
						t.Errorf("%s: a Value for a nil one:\n%s", op, raw)
					}
					if strings.Contains(raw, "Fault") || strings.Contains(raw, "E_") {
						t.Errorf("%s: a nil value is no error:\n%s", op, raw)
					}
				}
			})
		}
	}
}
