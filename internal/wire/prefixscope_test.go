package wire

import (
	"testing"

	"github.com/dernate/gopcxmlda-server/xmlda"
)

// scopedItems is a list of items below one root, the shape every request
// of this protocol has.
type scopedItems struct {
	Items []ItemValue `xml:"Items"`
}

// TestPrefixScope_AncestorDeclarations pins that a prefix used in an
// attribute VALUE is resolved the way Namespaces in XML 1.0 §6.1 says: the
// declaration on the nearest enclosing element applies, and only inside
// that element.
func TestPrefixScope_AncestorDeclarations(t *testing.T) {
	const doc = `<Wrap xmlns:xsi="` + XSINamespace + `" xmlns:p="` + xmlda.XSDNamespace + `">` +
		`<Items ItemName="outer"><Value xsi:type="p:int">1</Value></Items>` +
		`<Items ItemName="rebound" xmlns:p="urn:vendor"><Value xsi:type="p:int">2</Value></Items>` +
		`<Items ItemName="outer again"><Value xsi:type="p:int">3</Value></Items>` +
		`<Items ItemName="declares q" xmlns:q="` + xmlda.XSDNamespace + `"><Value xsi:type="q:int">4</Value></Items>` +
		`<Items ItemName="q out of scope"><Value xsi:type="q:int">5</Value></Items>` +
		`<Items ItemName="p unbound" xmlns:p=""><Value xsi:type="p:int">6</Value></Items>` +
		`</Wrap>`
	var got scopedItems
	if err := decodeFragment([]byte(doc), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	want := []xmlda.QName{
		{Space: xmlda.XSDNamespace, Local: "int"}, {Space: "urn:vendor", Local: "int"}, {Space: xmlda.XSDNamespace, Local: "int"}, {Space: xmlda.XSDNamespace, Local: "int"}, {}, {},
	}
	if len(got.Items) != len(want) {
		t.Fatalf("got %d items, want %d", len(got.Items), len(want))
	}
	for i, it := range got.Items {
		if want[i].IsZero() {
			if ItemResultIDFor(it.DecodeErr) != xmlda.ErrBadType || it.DecodeErr == nil {
				t.Errorf("%s: DecodeErr = %v, want E_BADTYPE", it.ItemName, it.DecodeErr)
			}
			continue
		}
		if it.DecodeErr != nil || it.Value == nil {
			t.Errorf("%s: not decoded: %v", it.ItemName, it.DecodeErr)
			continue
		}
		if it.Value.TypeName() != want[i] {
			t.Errorf("%s: type %v, want %v", it.ItemName, it.Value.TypeName(), want[i])
		}
	}
}
