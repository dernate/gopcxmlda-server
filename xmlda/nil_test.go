package xmlda

import (
	"bytes"
	"encoding/xml"
	"testing"
)

// TestNewNil_OnTheWire pins <Value xsi:nil="true"/>, which the text of the
// specification requires for write-only items (pp. 49, 52) and for items
// without a value yet (p.60), with a type and without one.
func TestNewNil_OnTheWire(t *testing.T) {
	const xsd, xsi = ` xmlns:xsd="` + XSDNamespace + `"`, ` xmlns:xsi="` + XSINamespace + `"`
	unknown := NewNil(QName{XSDNamespace, "anyType"})
	for name, tc := range map[string]struct {
		value           Value
		alone, declared string // without and with the namespaces on an ancestor
	}{
		"typed": {NewNil(QName{XSDNamespace, "int"}),
			`<Value` + xsd + ` xsi:type="xsd:int"` + xsi + ` xsi:nil="true"></Value>`,
			`<Value i:type="s:int" i:nil="true"></Value>`},
		"typeless": {unknown,
			`<Value` + xsi + ` xsi:nil="true"></Value>`,
			`<Value i:nil="true"></Value>`},
	} {
		iv := ItemValue{ResultID: ErrWriteOnly, Value: &tc.value}
		for want, decls := range map[string]map[string]string{
			tc.alone:    nil,
			tc.declared: {XSINamespace: "i", XSDNamespace: "s", Namespace: "o"},
		} {
			var buf bytes.Buffer
			e := xml.NewEncoder(&buf)
			done := DeclareAncestorNamespaces(e, decls)
			err := e.EncodeElement(iv, xml.StartElement{Name: xml.Name{Local: "Items"}})
			done()
			if err != nil || !bytes.Contains(buf.Bytes(), []byte(want)) {
				t.Errorf("%s: got %s, %v; want %s", name, &buf, err, want)
			}
			doc := `<R xmlns:i="` + XSINamespace + `" xmlns:s="` + XSDNamespace + `" xmlns:o="` + Namespace + `">` + buf.String() + `</R>`
			var back struct{ Items ItemValue }
			if err := decodeFragment([]byte(doc), &back); err != nil || back.Items.DecodeErr != nil {
				t.Fatalf("%s: %v, %v", name, err, back.Items.DecodeErr)
			}
			if back.Items.Value == nil || !back.Items.Value.Equal(tc.value) || back.Items.ResultID != ErrWriteOnly {
				t.Errorf("%s: reads back as %+v", name, back.Items)
			}
		}
	}

	arr, err := xml.Marshal(NewArrayValue(NewAnyArray([]Value{NewInt32(1), unknown})))
	if err != nil || !bytes.Contains(arr, []byte(`<anyType`+xsi+` xsi:nil="true"></anyType>`)) {
		t.Errorf("in an array: %s, %v", arr, err)
	}
}
