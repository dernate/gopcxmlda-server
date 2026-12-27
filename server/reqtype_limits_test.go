package server

import (
	"context"
	"net/http"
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
// again with every item's value. An over-long one is the request's
// condition, not the item's; the local names are the item's.
func TestWrite_ValueTypeNamespacesAreIdentifiers(t *testing.T) {
	long, fits := strings.Repeat("n", 65), strings.Repeat("n", 64)
	values := map[string]string{
		"xsi:type":              `<Value xsi:type="v:t">1</Value>`,
		"content prefix":        `<Value xsi:type="own:t"><v:inner/></Value>`,
		"QName value":           `<Value xsi:type="xsd:QName">v:t</Value>`,
		"array element type":    `<Value xsi:type="opc:ArrayOfAnyType"><anyType xsi:type="v:t">1</anyType></Value>`,
		"array element content": `<Value xsi:type="opc:ArrayOfAnyType"><anyType xsi:type="own:t"><v:inner/></anyType></Value>`,
	}
	for name, value := range values {
		t.Run(name, func(t *testing.T) {
			write := func(ns string, limit int) (*http.Response, *countingBackend) {
				w := &countingBackend{}
				// The value comes back from a store, as Write reads it back.
				store := newTestReader()
				h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: store,
					Writer: funcWriter(func(ctx context.Context, items []backend.WriteRequestItem) (writeResults, error) {
						store.Set(items[0].Ref, items[0].Value)
						return w.Write(ctx, items)
					})}, Config{MaxIdentifierLength: limit, MaxResponseBytes: -1, MaxBufferedBytes: -1}, nil)
				return postSOAP(t, h, opElement("Write",
					`ReturnValuesOnReply="true" xmlns:opc="`+xmlda.Namespace+`" xmlns:own="urn:own" xmlns:v="`+ns+`"`,
					`<ItemList><Items ItemName="A">`+value+`</Items></ItemList>`)), w
			}
			resp, w := write(long, 64)
			if f := decodeFault(t, resp); f == nil || f.Code.Local != "E_OUTOFMEMORY" || w.items != 0 {
				t.Errorf("over-long namespace: got %+v and %d items written, want E_OUTOFMEMORY and none", f, w.items)
			}
			for limit, ns := range map[int]string{64: fits, -1: strings.Repeat("n", 5000)} {
				resp, _ := write(ns, limit)
				// Not decoded: xmlda.Decode has a limit of its own.
				raw := readBody(t, resp)
				if resp.StatusCode != http.StatusOK || strings.Contains(raw, "ResultID") || !strings.Contains(raw, `="`+ns+`"`) {
					t.Errorf("namespace of %d bytes with a limit of %d: status %d, want the value back: %.1000s", len(ns), limit, resp.StatusCode, raw)
				}
			}
		})
	}
	t.Run("local names", func(t *testing.T) {
		for name, value := range map[string]string{
			"xsi:type":           `<Value xsi:type="v:` + long + `">1</Value>`,
			"content prefix":     `<Value xmlns:` + long + `="urn:x" xsi:type="v:t"><` + long + `:inner/></Value>`,
			"QName value":        `<Value xsi:type="xsd:QName">v:` + long + `</Value>`,
			"array element type": `<Value xsi:type="opc:ArrayOfAnyType"><anyType xsi:type="v:` + long + `">1</anyType></Value>`,
		} {
			for limit, want := range map[int]xmlda.ErrorCode{64: xmlda.ErrBadType, -1: {}} {
				be, _, store := newRWBackend(t)
				store.Set(backend.ItemRef{ItemName: "A"}, xmlda.NewInt32(0))
				h := newTestHandler(t, be, Config{MaxIdentifierLength: limit}, nil)
				got := decodeResponse[xmlda.WriteResponse](t, postSOAP(t, h, opElement("Write",
					`ReturnValuesOnReply="true" xmlns:opc="`+xmlda.Namespace+`" xmlns:v="urn:v"`,
					`<ItemList><Items ItemName="A">`+value+`</Items></ItemList>`))).RItemList.Items[0]
				if got.ResultID != want {
					t.Errorf("%s with a limit of %d: ResultID %v, want %v", name, limit, got.ResultID, want)
				}
			}
		}
	})
	t.Run("the content itself is not an identifier", func(t *testing.T) {
		w := &countingBackend{}
		h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: w, Writer: w}, Config{MaxIdentifierLength: 64}, nil)
		got := decodeResponse[xmlda.WriteResponse](t, postSOAP(t, h, writeRequestBody("A", "string", strings.Repeat("v", 5000), false)))
		if !got.RItemList.Items[0].ResultID.IsZero() || w.items != 1 {
			t.Errorf("a long value was refused: %+v", got.RItemList.Items[0])
		}
	})
}

// TestUndefinedTypeOfTheProtocol: a type of a vendor is passed through as it
// is, but one that OPC XML-DA does not define in its own namespace is no
// vendor's, and no reply with it is valid. It is an E_BADTYPE wherever a client
// names one, and is not written.
func TestUndefinedTypeOfTheProtocol(t *testing.T) {
	const (
		undefined = `xmlns:opc="` + xmlda.Namespace + `"`
		vendors   = `xmlns:opc="urn:vendor" xmlns:o="` + xmlda.Namespace + `"`
	)
	post := func(ns, op, attrs, item string) (string, *storingWriter) {
		r := newTestReader()
		r.Set(backend.ItemRef{ItemName: "A"}, xmlda.NewInt32(1))
		w := &storingWriter{r: r}
		h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r, Writer: w}, Config{}, nil)
		return readBody(t, postSOAP(t, h, opElement(op, attrs+" "+ns, `<ItemList>`+item+`</ItemList>`))), w
	}
	for name, value := range map[string]string{
		"simple":       `<Value xsi:type="opc:t">1</Value>`,
		"complex":      `<Value xsi:type="opc:t"><f:inner xmlns:f="urn:f"/></Value>`,
		"nil":          `<Value xsi:type="opc:t" xsi:nil="true"/>`,
		"no array":     `<Value xsi:type="opc:ArrayOfDuration"/>`,
		"in lowercase": `<Value xsi:type="opc:arrayOfInt"/>`,
	} {
		for ns, want := range map[string]xmlda.ErrorCode{undefined: xmlda.ErrBadType, vendors: {}} {
			for where, v := range map[string]string{
				"value":            value,
				"element of array": `<Value xmlns:p="` + xmlda.Namespace + `" xsi:type="p:ArrayOfAnyType">` + strings.NewReplacer("<Value", "<anyType", "</Value", "</anyType").Replace(value) + `</Value>`,
			} {
				raw, w := post(ns, "Write", `ReturnValuesOnReply="true"`, writeItem("A", v))
				got := decodeResponseFrom[xmlda.WriteResponse](t, raw).RItemList.Items[0].ResultID
				if got != want || (w.items != 0) != want.IsZero() {
					t.Errorf("%s as %s, %s: ResultID %v and %d items written, want %v", name, where, ns, got, w.items, want)
				}
			}
		}
	}
	for _, op := range []string{"Read", "Subscribe"} {
		if raw, _ := post(undefined, op, "", `<Items ItemName="A" ReqType="opc:t"/>`); !strings.Contains(raw, "E_BADTYPE") {
			t.Errorf("%s with such a ReqType: %s", op, raw)
		}
	}
}
