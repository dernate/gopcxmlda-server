package wire

import (
	"testing"

	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestQualifiedDuration_MayHaveWhitespace: a duration sent as a string with a
// ValueTypeQualifier (§2.7.1, p.24) is the same literal as one that is sent as
// an xsd:duration, whose whitespace is collapsed (XML Schema Part 2, §4.3.6).
func TestQualifiedDuration_MayHaveWhitespace(t *testing.T) {
	want, err := xmlda.NewDuration("P1D")
	if err != nil {
		t.Fatal(err)
	}
	for text, ok := range map[string]bool{"P1D": true, " P1D\n": true, "\u00a0P1D": false, "P1 D": false, " ": false} {
		for _, value := range []string{` ValueTypeQualifier="xsd:duration"><Value xsi:type="xsd:string">`, `><Value xsi:type="xsd:duration">`} {
			req, err := decodeAttr(t, `<Write NS><ItemList><Items`+value+text+`</Value></Items></ItemList></Write>`, "", true)
			if (err == nil) != ok {
				t.Errorf("%s%q: %v", value, text, err)
			} else if got := req.(*WriteRequest).ItemList.Items[0].Value; ok && !got.Equal(want) {
				t.Errorf("%s%q: got %v, want %v", value, text, got, want)
			}
		}
	}
}
