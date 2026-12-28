package server

import (
	"context"
	"net/http"
	"runtime"
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestSubscribe_ReqTypeCannotPinMemory: a subscription stores its items'
// ReqType, for as long as the ping rate the client chose allows. The last
// two cases have a short type name that is a piece of a long attribute
// value; keeping the piece must not keep the whole.
func TestSubscribe_ReqTypeCannotPinMemory(t *testing.T) {
	// Far beyond any limit on a name, and the bound is a fourth of what four
	// requests would leave if each kept one. The time goes with the size.
	const size = 64 << 10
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
				grown := int64(liveHeap()) - int64(before)
				t.Log("grown", grown, "of", size)
				if grown > size {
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
				// Not decoded: wire.Decode has a limit of its own.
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
				got := decodeResponse[wire.WriteResponse](t, postSOAP(t, h, opElement("Write",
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
		got := decodeResponse[wire.WriteResponse](t, postSOAP(t, h, writeRequestBody("A", "string", strings.Repeat("v", 5000), false)))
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
				got := decodeResponseFrom[wire.WriteResponse](t, raw).RItemList.Items[0].ResultID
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

// TestTypesOfValues has the types a client can name for a value: those of the
// tables in §2.7.1 (pp. 23-24) and §2.7.3 (pp. 24-25), OPCQuality, which the
// quality property has (§3.1.10), those of a vendor, and the other built-in
// types of XML Schema: "Servers may support values of a type other than those
// specified above" (p.24). Like a vendor's, they come back as they were
// written. Any other name in the namespace of XML Schema or of OPC XML-DA is an
// E_BADTYPE, as the type of a Value and as a ReqType, whether the item has a
// value to convert or not.
func TestTypesOfValues(t *testing.T) {
	const xsd, opc = xmlda.XSDNamespace, xmlda.Namespace
	type names = map[string]string // name, literal
	array := func(elem, literal string) string {
		return `<` + elem + ` xmlns="` + opc + `">` + literal + `</` + elem + `>`
	}
	const xsiInt = `<anyType xmlns="` + opc + `" xmlns:x="` + xsd + `" xsi:type="x:int">1</anyType>`
	for _, tc := range []struct {
		space   string
		defined bool
		names   names
	}{
		{xsd, true, names{"string": "a", "boolean": "true", "float": "1.5", "double": "1.5", "decimal": "1.5", "long": "1", "int": "1",
			"short": "1", "byte": "1", "unsignedLong": "1", "unsignedInt": "1", "unsignedShort": "1", "unsignedByte": "1",
			"base64Binary": "AQ==", "dateTime": "2026-01-01T00:00:00Z", "time": "00:00:00Z", "date": "2026-01-01Z", "duration": "PT1S",
			"QName": "t:a", "anyType": "a"}},
		{opc, true, names{"ArrayOfByte": array("byte", "1"), "ArrayOfShort": array("short", "1"), "ArrayOfUnsignedShort": array("unsignedShort", "1"),
			"ArrayOfInt": array("int", "1"), "ArrayOfUnsignedInt": array("unsignedInt", "1"), "ArrayOfLong": array("long", "1"),
			"ArrayOfUnsignedLong": array("unsignedLong", "1"), "ArrayOfFloat": array("float", "1"), "ArrayOfDecimal": array("decimal", "1"),
			"ArrayOfDouble": array("double", "1"), "ArrayOfBoolean": array("boolean", "true"), "ArrayOfString": array("string", "a"),
			"ArrayOfDateTime": array("dateTime", "2026-01-01T00:00:00Z"), "ArrayOfAnyType": xsiInt, "OPCQuality": ""}},
		{"urn:vendor", true, names{"nosuch": "1", "int": "1", "hexBinary": "01", "ArrayOfNothing": ""}},
		{xsd, true, otherBuiltInTypes},
		// The last ones are of XML Schema 1.1, which came after the protocol.
		{xsd, false, names{"nosuch": "1", "Int": "1", "ArrayOfInt": "", "OPCQuality": "", "Integer": "1", "hexbinary": "01",
			"dateTimeStamp": "2026-01-01T00:00:00Z", "dayTimeDuration": "PT1S", "yearMonthDuration": "P1Y", "anyAtomicType": "1"}},
		// Defined, but no message can have a valid value of them, or it depends
		// on the rest of the message whether it is one.
		{xsd, false, names{"NOTATION": "t:a", "ENTITY": "a", "ENTITIES": "a b", "ID": "a", "IDREF": "a", "IDREFS": "a b"}},
		{opc, false, names{"nosuch": "1", "int": "1", "ArrayOfUnsignedByte": array("unsignedByte", "1"), "ArrayOfDuration": "", "ItemValue": ""}},
	} {
		want := xmlda.ErrBadType
		if tc.defined {
			want = xmlda.ErrorCode{}
		}
		for local, literal := range tc.names {
			t.Run(tc.space+" "+local, func(t *testing.T) {
				ns := `xmlns:t="` + tc.space + `"`
				inArray := `<Value xmlns:p="` + opc + `" xsi:type="p:ArrayOfAnyType"><anyType xsi:type="t:` + local + `">` + literal + `</anyType></Value>`
				for form, v := range map[string]string{
					"value": `<Value xsi:type="t:` + local + `">` + literal + `</Value>`,
					"nil":   `<Value xsi:type="t:` + local + `" xsi:nil="true"/>`,
					"array": inArray,
				} {
					r := newTestReader()
					r.Set(backend.ItemRef{ItemName: "A"}, xmlda.NewInt32(1))
					w := &storingWriter{r: r}
					h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r, Writer: w}, Config{}, nil)
					raw := readBody(t, postSOAP(t, h, opElement("Write", `ReturnValuesOnReply="true" `+ns, `<ItemList>`+writeItem("A", v)+`</ItemList>`)))
					got := decodeResponseFrom[wire.WriteResponse](t, raw).RItemList.Items[0].ResultID
					if got != want || (w.items != 0) != tc.defined {
						t.Errorf("Write of a %s: ResultID %v and %d items written, want %v", form, got, w.items, want)
					}
					if otherBuiltInTypes[local] == "" || tc.space != xsd || form != "value" {
						continue
					}
					sent := `<Value xsi:type="xsd:` + local + `">` + literal + `</Value>`
					if read := readBody(t, postSOAP(t, h, readRequestBody([]string{"A"}))); !strings.Contains(raw, sent) || !strings.Contains(read, sent) {
						t.Errorf("want %s in the reply to the Write and the Read: %s\n%s", sent, raw, read)
					}
				}
				if tc.defined {
					return // what converts to what is tested elsewhere
				}
				// Only in an array: a nil value by itself is not sent, nor is its type.
				own := backend.ItemSample{Quality: xmlda.NewGoodQuality(),
					Value: xmlda.NewArrayValue(xmlda.NewAnyArray([]xmlda.Value{xmlda.NewNil(xmlda.QName{Space: tc.space, Local: local})}))}
				h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: sampleReader{own}}, Config{}, nil)
				if raw := readBody(t, postSOAP(t, h, readRequestBody([]string{"A"}))); !strings.Contains(raw, `ResultID="opc:E_FAIL"`) {
					t.Errorf("Read of a backend's value of that type: %s", raw)
				}
				bad := xmlda.NewQuality(xmlda.QualityBad, xmlda.LimitNone, 0)
				for state, sample := range map[string]backend.ItemSample{
					"a value":           {Value: xmlda.NewInt32(1), Quality: xmlda.NewGoodQuality()},
					"no value":          {Value: xmlda.NewNil(xmlda.NewInt32(0).TypeName()), Quality: bad},
					"no value or type":  {Value: xmlda.NewNil(xmlda.QName{Space: xsd, Local: "anyType"}), Quality: bad},
					"an unset value":    {Quality: bad},
					"a value of string": {Value: xmlda.NewString("1"), Quality: xmlda.NewGoodQuality()},
				} {
					h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: sampleReader{sample}}, Config{}, nil)
					for _, op := range []string{"Read", "Subscribe"} {
						raw := readBody(t, postSOAP(t, h, opElement(op, ns, `<ItemList><Items ItemName="A" ReqType="t:`+local+`"/></ItemList>`)))
						if !strings.Contains(raw, `ResultID="opc:E_BADTYPE"`) || h.subs.Count() != 0 {
							t.Errorf("%s with that ReqType of an item with %s: %s", op, state, raw)
						}
					}
				}
			})
		}
	}
}

// otherBuiltInTypes are the built-in types of XML Schema that the table in
// §2.7.1 does not have, each with a literal of it, as far as there are values
// of them.
var otherBuiltInTypes = map[string]string{
	"anySimpleType": "1", "gYearMonth": "2026-01", "gYear": "2026", "gMonthDay": "--01-01", "gDay": "---01", "gMonth": "--01",
	"hexBinary": "01", "anyURI": "urn:a", "normalizedString": " a  b ", "token": "a", "language": "de",
	"NMTOKEN": "a", "NMTOKENS": "a b", "Name": "a", "NCName": "a",
	"integer": "123456789012345678901234567890", "nonPositiveInteger": "-1", "negativeInteger": "-1", "nonNegativeInteger": "1", "positiveInteger": "+01",
}
