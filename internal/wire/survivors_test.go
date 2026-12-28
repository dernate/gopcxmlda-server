package wire

import (
	"bytes"
	"encoding/xml"
	"errors"
	"testing"

	"github.com/dernate/gopcxmlda-server/xmlda"
)

// The namespaces of the protocols are exempt from MaxNamespaceLength by their
// exact name. One that only begins like one of them is not.
func TestNamespaceLimit_ExemptionIsByExactName(t *testing.T) {
	for ns := range protocolNamespaces {
		limits := DocumentLimits{MaxNamespaceLength: 8}
		ok := `<a xmlns:p="` + ns + `"/>`
		if ns != xmlNamespace && ns != "http://www.w3.org/2000/xmlns/" { // reserved, see declarations
			if _, err := NewDocumentWithLimits([]byte(ok), limits); err != nil {
				t.Errorf("%s: %v", ns, err)
			}
		}
		var tooLong *NamespaceTooLongError
		if _, err := NewDocumentWithLimits([]byte(`<a xmlns:p="`+ns+`/more"/>`), limits); !errors.As(err, &tooLong) {
			t.Errorf("%s/more: %v, want a *NamespaceTooLongError", ns, err)
		}
	}
}

// A missing string is marked with the prefix an enclosing element has bound to
// the XML Schema instance namespace, whatever that prefix is. Writing "xsi"
// regardless would leave it undeclared.
func TestEncode_NilUsesTheAncestorsXSIPrefix(t *testing.T) {
	s := "a"
	for name, v := range map[string]xmlda.Value{
		"a missing string": xmlda.NewArrayValue(xmlda.NewNullableStringArray([]*string{&s, nil})),
		"a nil value":      xmlda.NewNil(xmlda.QName{Space: xmlda.XSDNamespace, Local: "int"}),
	} {
		var buf bytes.Buffer
		e := xml.NewEncoder(&buf)
		undo := DeclareAncestorNamespaces(e, map[string]string{xmlda.Namespace: "o", xmlda.XSDNamespace: "s", XSINamespace: "i"})
		err := e.EncodeElement(ValueElement{Value: v}, xml.StartElement{Name: xml.Name{Local: "Value"}})
		undo()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		doc := `<R xmlns="` + xmlda.Namespace + `" xmlns:o="` + xmlda.Namespace + `" xmlns:s="` + xmlda.XSDNamespace +
			`" xmlns:i="` + XSINamespace + `">` + buf.String() + `</R>`
		d, nils := xml.NewDecoder(bytes.NewReader([]byte(doc))), 0
		for {
			tok, err := d.Token()
			if tok == nil {
				break
			}
			if err != nil {
				t.Fatalf("%s: %v in %s", name, err, doc)
			}
			if se, ok := tok.(xml.StartElement); ok {
				for _, a := range se.Attr {
					if a.Name.Local == "nil" {
						if a.Name.Space != XSINamespace {
							t.Errorf("%s: nil is in namespace %q: %s", name, a.Name.Space, doc)
						}
						nils++
					}
				}
			}
		}
		if nils != 1 {
			t.Errorf("%s: %d nil attributes, want 1: %s", name, nils, doc)
		}
	}
}
