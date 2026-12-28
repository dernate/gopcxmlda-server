package server

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/internal/lexical"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestWrite_DeclaredPrefixIsAName: xmlns:1a="..." is an attribute for XML, but not a
// declaration ("'xmlns:' NCName", Namespaces in XML 1.0 §3), and Python's
// ElementTree refuses the whole reply. Such a value was stored, and so every
// client that read the item afterwards got it.
func TestWrite_DeclaredPrefixIsAName(t *testing.T) {
	prefixes := map[string]bool{"1a": false, "-a": false, ".a": false, "\u00b7a": false, "\u0300a": false,
		"_": true, "a.b": true, "a\u00b7": true, "é": true, "xml1": true}
	contents := map[string]string{
		"declared inside":              `<Value xsi:type="v:T"><c xmlns:%[1]s="urn:x"/></Value>`,
		"declared inside, anyType":     `<Value xsi:type="xsd:anyType"><c xmlns:%[1]s="urn:x"/></Value>`,
		"declared on Value for a type": `<Value xmlns:%[1]s="urn:x" xsi:type="v:T"><c xsi:type="%[1]s:b"/></Value>`,
	}
	for prefix, ok := range prefixes {
		for name, content := range contents {
			if ok && name != "declared inside, anyType" {
				continue // a type of a vendor's own makes the reply invalid by the schema
			}
			t.Run(fmt.Sprintf("%s/%q", name, prefix), func(t *testing.T) {
				r, ref := newTestReader(), backend.ItemRef{ItemName: "A"}
				r.Set(ref, xmlda.NewInt32(7))
				h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r, Writer: &testWriter{r}}, Config{}, nil)
				written := decodeResponse[wire.WriteResponse](t, postSOAP(t, h, strings.Replace(
					writeBody("false", "", `<Items ItemName="A">`+fmt.Sprintf(content, prefix)+`</Items>`), "<Write ", `<Write xmlns:v="urn:v" `, 1)))
				want := xmlda.ErrBadType
				if ok {
					want = xmlda.ErrorCode{}
				}
				if got := written.RItemList.Items[0].ResultID; got != want {
					t.Errorf("Write: %v, want %v", got, want)
				}
				raw := readBody(t, postSOAP(t, h, readRequestBody([]string{"A"})))
				if strings.Contains(raw, ">7<") == ok {
					t.Errorf("then the item is %s", raw)
				}
				if strings.Contains(raw, ":"+prefix+"=") != ok {
					t.Errorf("declaration sent back, want %v: %s", ok, raw)
				}
				strictlyParsed(t, raw)
			})
		}
	}
}

// strictlyParsed reports an error if a parser that knows namespaces refuses doc
// for the name of a prefix it declares.
func strictlyParsed(t *testing.T, doc string) {
	t.Helper()
	d := xml.NewDecoder(strings.NewReader(doc))
	for {
		tok, err := d.RawToken()
		if errors.Is(err, io.EOF) {
			return
		}
		if err != nil {
			t.Fatalf("%v: %s", err, doc)
		}
		if el, ok := tok.(xml.StartElement); ok {
			for _, a := range el.Attr {
				if a.Name.Space == "xmlns" && !lexical.IsNCName(a.Name.Local) {
					t.Errorf("%q is declared as a prefix: %s", a.Name.Local, doc)
				}
			}
		}
	}
}
