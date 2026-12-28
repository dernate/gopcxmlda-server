package server

import (
	"context"
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// oneProperty is a backend whose items have one property.
type oneProperty struct{ value xmlda.Value }

func (p oneProperty) GetProperties(_ context.Context, reqs []backend.PropertyRequest) ([]backend.Result[[]backend.Property], error) {
	out := make([]backend.Result[[]backend.Property], len(reqs))
	for i := range out {
		out[i].Value = []backend.Property{{ID: xmlda.PropValue, Value: p.value}}
	}
	return out, nil
}

// TestImpossibleLiterals: a value that is none of the type it names is refused
// whether the type is one the library understands or one it passes through.
// Which literals the types have is tested in package xmlda.
func TestImpossibleLiterals(t *testing.T) {
	const inArray = `<Value xmlns:p="` + xmlda.Namespace + `" xsi:type="p:ArrayOfAnyType"><anyType `
	for name, v := range map[string]string{
		"int":                `<Value xsi:type="xsd:int">abc</Value>`, // what the others are to be like
		"int in array":       inArray + `xsi:type="xsd:int">abc</anyType></Value>`,
		"hexBinary":          `<Value xsi:type="xsd:hexBinary">abc</Value>`,
		"hexBinary in array": inArray + `xsi:type="xsd:hexBinary">abc</anyType></Value>`,
		"element in a token": `<Value xsi:type="xsd:token"><a xmlns="urn:a"/></Value>`,
		"a year 0":           `<Value xsi:type="xsd:gYear">0000</Value>`,
	} {
		t.Run("Write "+name, func(t *testing.T) {
			r := newTestReader()
			r.Set(backend.ItemRef{ItemName: "A"}, xmlda.NewInt32(1))
			r.Set(backend.ItemRef{ItemName: "B"}, xmlda.NewInt32(1))
			w := &storingWriter{r: r}
			h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r, Writer: w}, Config{}, nil)
			raw := readBody(t, postSOAP(t, h, opElement("Write", `ReturnValuesOnReply="true"`, `<ItemList>`+
				writeItem("A", v)+writeItem("B", `<Value xsi:type="xsd:int">2</Value>`)+`</ItemList>`)))
			items := decodeResponseFrom[wire.WriteResponse](t, raw).RItemList.Items
			if items[0].ResultID != xmlda.ErrBadType || !items[1].ResultID.IsZero() || w.items != 1 {
				t.Errorf("%d items written, want only the second one, and E_BADTYPE for the first:\n%s", w.items, raw)
			}
		})
	}

	// A backend cannot decode such a value, but it can change the bytes of one.
	var element wire.ValueElement
	if err := wire.Decode([]byte(`<Value xmlns:xsi="`+wire.XSINamespace+`" xmlns:xsd="`+xmlda.XSDNamespace+
		`" xsi:type="xsd:hexBinary">abcd</Value>`), &element); err != nil {
		t.Fatal(err)
	}
	value := element.Value
	content, err := value.Raw()
	if err != nil {
		t.Fatal(err)
	}
	copy(content.InnerXML, "secr")
	for name, v := range map[string]xmlda.Value{"value": value, "array": xmlda.NewArrayValue(xmlda.NewAnyArray([]xmlda.Value{value}))} {
		for op, body := range map[string]string{
			"Read":          readRequestBody([]string{"A"}),
			"Subscribe":     opElement("Subscribe", `ReturnValuesOnReply="true"`, `<ItemList><Items ItemName="A"/></ItemList>`),
			"GetProperties": opElement("GetProperties", `ReturnAllProperties="true" ReturnPropertyValues="true"`, `<ItemIDs ItemName="A"/>`),
		} {
			log := &recordingLogger{}
			h, err := New(Deps{Backend: backend.Backend{Status: newTestStatus(), Properties: oneProperty{v},
				Reader: sampleReader{backend.ItemSample{Value: v, Quality: xmlda.NewGoodQuality()}}}, Logger: log}, Config{})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = h.Shutdown(context.Background()) })
			raw := readBody(t, postSOAP(t, h, body))
			if !strings.Contains(raw, `ResultID="opc:E_FAIL"`) || strings.Contains(raw, "secr") {
				t.Errorf("%s of a %s: want E_FAIL and no value:\n%s", op, name, raw)
			}
			if lines := strings.Join(log.Lines(), "\n"); !strings.Contains(lines, "hexBinary") || strings.Contains(lines, "secr") {
				t.Errorf("%s of a %s: want the type in the log, but not the value:\n%s", op, name, lines)
			}
		}
	}
}
