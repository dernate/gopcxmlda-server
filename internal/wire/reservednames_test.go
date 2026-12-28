package wire

import (
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestReservedPrefix_FoundByFuzzing is the input with which a fuzz target found
// that the prefix xml could be bound to another namespace.
func TestReservedPrefix_FoundByFuzzing(t *testing.T) {
	const found = `<W xmlns:xml="0"><m xmlns:xml="0"><own:ResultProbe xmlns:own="urn:probe" xmlns:xml="0" ID="xml:0"><xml:0/></own:ResultProbe></m></W>`
	if _, err := NewDocument([]byte(found)); err == nil {
		t.Errorf("accepted: %s", found)
	}
	// The same with a name that is one.
	const doc = `<a xmlns="0" xmlns:xsi="` + XSINamespace + `" xmlns:xsd="` + xmlda.XSDNamespace + `" xmlns:xml="0">` +
		`<Value xmlns="` + xmlda.Namespace + `" xmlns:xml="0" xsi:type="xsd:QName">xml:a</Value></a>`
	var got struct{ Value ValueElement }
	err := Decode([]byte(doc), &got)
	if err == nil || !strings.Contains(err.Error(), `"xml"`) || got.Value.Value.IsValid() {
		t.Errorf("got %v, %v; want an error about the prefix", got.Value.Value, err)
	}
	if text := ClientErrorText(err); !strings.Contains(text, "xml") || strings.Contains(text, "xmlda") {
		t.Errorf("the client is told %q", text)
	}
}

// TestReservedNames_AreQuotedShortened: the text goes into a fault.
func TestReservedNames_AreQuotedShortened(t *testing.T) {
	long := strings.Repeat("n", 20_000)
	for _, declaration := range []string{`xmlns:xml="` + long + `"`, `xmlns:` + long + `="` + xmlNamespace + `"`} {
		_, err := NewDocumentWithLimits([]byte(`<a `+declaration+`/>`), DocumentLimits{})
		if err == nil || len(err.Error()) > 1000 {
			t.Errorf("%.40s: an error of the right length is wanted: %.300v", declaration, err)
		}
	}
}
