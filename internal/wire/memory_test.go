package wire

import (
	"encoding/xml"
	"io"
	"runtime"
	"testing"

	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestWriteArray_DoesNotCopy: the accessors of an Array return copies, which
// the encoder has no use for. With them, a string took 48 bytes and an element
// of an ArrayOfAnyType 584; what is left, 24 and 352, is for encoding/xml (32 and
// 528 with the race detector).
func TestWriteArray_DoesNotCopy(t *testing.T) {
	const n = 20000
	texts, values := make([]string, n), make([]xmlda.Value, n)
	for i := range n {
		texts[i], values[i] = "text", xmlda.NewFloat64(float64(i))
	}
	for name, tc := range map[string]struct {
		array xmlda.Array
		most  uint64 // bytes for each element
	}{
		"string":  {xmlda.NewStringArray(texts), 44},
		"anyType": {xmlda.NewAnyArray(values), 560},
	} {
		v := ValueElement{Value: xmlda.NewArrayValue(tc.array)}
		least := ^uint64(0) // other goroutines may allocate, too
		for range 3 {
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			if err := xml.NewEncoder(io.Discard).EncodeElement(v, xml.StartElement{Name: xml.Name{Local: "Value"}}); err != nil {
				t.Fatal(err)
			}
			runtime.ReadMemStats(&after)
			least = min(least, (after.TotalAlloc-before.TotalAlloc)/n)
		}
		if t.Logf("%s: %d bytes", name, least); least > tc.most {
			t.Errorf("%s: %d bytes allocated for each element, want at most %d", name, least, tc.most)
		}
	}
}
