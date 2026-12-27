package server

import (
	"context"
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestRepeatedElements_AreNotDropped: the schema has <Options> and <ItemList>
// once in a request (Appendix B, pp.85-90), and <Value> and <Quality> once in
// an item. The last one of several used to be taken: a Write reported success
// without a word about the items of the first list.
func TestRepeatedElements_AreNotDropped(t *testing.T) {
	list := func(name string) string { return `<ItemList>` + writeItem(name, intValue) + `</ItemList>` }
	const quality = `<Quality QualityField="good"/>`
	for name, tc := range map[string]struct{ body, want string }{
		"Read":      {opElement("Read", "", list("A")+list("B")), "more than one &lt;ItemList&gt;"},
		"Write":     {opElement("Write", `ReturnValuesOnReply="false"`, list("A")+list("B")), "more than one &lt;ItemList&gt;"},
		"Subscribe": {opElement("Subscribe", `ReturnValuesOnReply="false"`, list("A")+list("B")), "more than one &lt;ItemList&gt;"},
		"Options":   {opElement("Write", `ReturnValuesOnReply="false"`, `<Options/><Options/>`+list("A")), "more than one &lt;Options&gt;"},
		"Options of a refresh": {opElement("SubscriptionPolledRefresh", "", `<Options/><Options/><ServerSubHandles>x</ServerSubHandles>`),
			"more than one &lt;Options&gt;"},
		"Value":   {opElement("Write", `ReturnValuesOnReply="false"`, `<ItemList>`+writeItem("A", intValue+intValue)+`</ItemList>`), `ResultID="opc:E_BADTYPE"`},
		"Quality": {opElement("Write", `ReturnValuesOnReply="false"`, `<ItemList>`+writeItem("A", intValue+quality+quality)+`</ItemList>`), `ResultID="opc:E_BADTYPE"`},
	} {
		t.Run(name, func(t *testing.T) {
			r, w := newTestReader(), &countingWriter{}
			for _, n := range []string{"A", "B"} {
				r.Set(backend.ItemRef{ItemName: n}, xmlda.NewInt32(1))
			}
			h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r, Writer: w}, Config{}, nil)
			raw := readBody(t, postSOAP(t, h, tc.body))
			if !strings.Contains(raw, tc.want) {
				t.Errorf("want %s in %s", tc.want, raw)
			}
			if fault := strings.Contains(raw, "Fault>"); fault == strings.Contains(tc.want, "ResultID") {
				t.Errorf("a SOAP fault: %v: %s", fault, raw)
			}
			if w.items != 0 {
				t.Errorf("%d items were written", w.items)
			}
		})
	}
}

// countingWriter counts the items it is asked to write.
type countingWriter struct{ items int }

func (w *countingWriter) Write(_ context.Context, items []backend.WriteRequestItem) ([]backend.Result[backend.WriteOutcome], error) {
	w.items += len(items)
	return make([]backend.Result[backend.WriteOutcome], len(items)), nil
}
