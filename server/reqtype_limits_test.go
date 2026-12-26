package server

import (
	"runtime"
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestSubscribe_ReqTypeCannotPinMemory: a subscription stores its items'
// ReqType, for as long as the ping rate the client chose allows. The last
// two cases have a short type name that is a piece of a long attribute
// value; keeping the piece must not keep the whole.
func TestSubscribe_ReqTypeCannotPinMemory(t *testing.T) {
	const size = 256 << 10
	big := strings.Repeat("x", size)
	reqTypes := map[string]string{
		"local name":     `ReqType="xsd:` + big + `"`,
		"namespace":      `xmlns:v="` + big + `" ReqType="v:t"`,
		"prefix":         `xmlns:` + big + `="` + xmlda.XSDNamespace + `" ReqType="` + big + `:int"`,
		"leading spaces": `ReqType="` + strings.Repeat(" ", size) + `xsd:int"`,
	}
	for name, attr := range reqTypes {
		for level, body := range map[string]string{
			"request": opElement("Subscribe", `ReturnValuesOnReply="false" SubscriptionPingRate="2147483647" `+attr, `<ItemList><Items ItemName="A"/></ItemList>`),
			"list":    opElement("Subscribe", `ReturnValuesOnReply="false" SubscriptionPingRate="2147483647"`, `<ItemList `+attr+`><Items ItemName="A"/></ItemList>`),
			"item":    opElement("Subscribe", `ReturnValuesOnReply="false" SubscriptionPingRate="2147483647"`, `<ItemList><Items ItemName="A" `+attr+`/></ItemList>`),
		} {
			t.Run(name+"/"+level, func(t *testing.T) {
				h := newTestHandler(t, amplifyingBackend(), Config{}, nil)
				before := liveHeap()
				for range 4 {
					_ = postSOAP(t, h, body)
				}
				if grown := int64(liveHeap()) - int64(before); grown > size {
					t.Errorf("4 requests left %d bytes on the heap (%d subscriptions)", grown, h.subs.Count())
				}
				runtime.KeepAlive(h)
			})
		}
	}
}

func liveHeap() uint64 {
	runtime.GC()
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.HeapAlloc
}

// TestWrite_ValueTypeNamespacesAreIdentifiers: the namespaces a <Value>
// refers to can be declared once, on an ancestor, and are written out
// again with every item's value.
func TestWrite_ValueTypeNamespacesAreIdentifiers(t *testing.T) {
	long, fits := strings.Repeat("n", 65), strings.Repeat("n", 64)
	values := map[string]string{
		"xsi:type":              `<Value xsi:type="v:t">1</Value>`,
		"content prefix":        `<Value xsi:type="opc:t"><v:inner/></Value>`,
		"QName value":           `<Value xsi:type="xsd:QName">v:t</Value>`,
		"array element type":    `<Value xsi:type="opc:ArrayOfAnyType"><anyType xsi:type="v:t">1</anyType></Value>`,
		"array element content": `<Value xsi:type="opc:ArrayOfAnyType"><anyType xsi:type="opc:t"><v:inner/></anyType></Value>`,
	}
	for name, value := range values {
		t.Run(name, func(t *testing.T) {
			write := func(ns string) xmlda.ItemValue {
				h := newTestHandler(t, amplifyingBackend(), Config{MaxIdentifierLength: 64, MaxResponseBytes: -1}, nil)
				return decodeResponse[xmlda.WriteResponse](t, postSOAP(t, h, opElement("Write",
					`ReturnValuesOnReply="true" xmlns:opc="`+xmlda.Namespace+`" xmlns:v="`+ns+`"`,
					`<ItemList><Items ItemName="A">`+value+`</Items></ItemList>`))).RItemList.Items[0]
			}
			if got := write(long); got.ResultID != xmlda.ErrBadType || got.Value != nil {
				t.Errorf("over-long namespace: ResultID %v, Value %v; want E_BADTYPE and none", got.ResultID, got.Value)
			}
			if got := write(fits); !got.ResultID.IsZero() {
				t.Errorf("namespace at the limit: ResultID %v, want none", got.ResultID)
			}
		})
	}
	t.Run("the content itself is not an identifier", func(t *testing.T) {
		w := &countingBackend{}
		h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: w, Writer: w}, Config{MaxIdentifierLength: 64}, nil)
		got := decodeResponse[xmlda.WriteResponse](t, postSOAP(t, h, writeRequestBody("A", "string", strings.Repeat("v", 5000), false)))
		if !got.RItemList.Items[0].ResultID.IsZero() || w.items != 1 {
			t.Errorf("a long value was refused: %+v", got.RItemList.Items[0])
		}
	})
}
