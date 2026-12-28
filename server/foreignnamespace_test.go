package server

import (
	"context"
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestForeignElements_AreNotTheProtocols: the schema has every element in the
// namespace of OPC XML-DA (elementFormDefault="qualified", Appendix B, p.85).
// One of another namespace was taken for it if only the local name was the
// same, and a Write wrote what another vocabulary calls a Value.
// It is skipped now, like any other element the schema does not have there.
func TestForeignElements_AreNotTheProtocols(t *testing.T) {
	const (
		intItems = `<Items ItemName="A"><Value xsi:type="xsd:int">99</Value></Items>`
		echo     = `ClientRequestHandle="crh"`
		vendor   = `ReturnValuesOnReply="true"`
	)
	list := func(items string) string { return `<ItemList>` + items + `</ItemList>` }
	for name, tc := range map[string]struct {
		op, attrs, inner string
		foreign          string // the element to move to another namespace, "" for the operation
		own, want        string // in the reply before and after that
	}{
		"GetStatus":                     {"GetStatus", echo, "", "", `<Status `, "E_NOTSUPPORTED"},
		"SubscriptionCancel":            {"SubscriptionCancel", `ServerSubHandle="x"`, "", "", "SubscriptionCancelResponse", "E_NOTSUPPORTED"},
		"Read":                          {"Read", "", list(intItems), "", `<RItemList`, "E_NOTSUPPORTED"},
		"Write":                         {"Write", vendor, list(intItems), "", `<RItemList`, "E_NOTSUPPORTED"},
		"Subscribe":                     {"Subscribe", vendor, list(intItems), "", `<RItemList`, "E_NOTSUPPORTED"},
		"SubscriptionPolledRefresh":     {"SubscriptionPolledRefresh", "", "<ServerSubHandles>HANDLE</ServerSubHandles>", "", "SubscriptionPolledRefreshResponse", "E_NOTSUPPORTED"},
		"Browse":                        {"Browse", "", "", "", "<Elements", "E_NOTSUPPORTED"},
		"GetProperties":                 {"GetProperties", "", `<ItemIDs ItemName="A"/>`, "", "<PropertyLists", "E_NOTSUPPORTED"},
		"Read ItemList":                 {"Read", "", list(intItems), "ItemList", `<RItemList`, "E_FAIL"},
		"Read Items":                    {"Read", "", list(intItems), "Items", `<RItemList`, "E_FAIL"},
		"Read Options":                  {"Read", "", `<Options ` + echo + `/>` + list(intItems), "Options", echo, "<RItemList"},
		"Write ItemList":                {"Write", vendor, list(intItems), "ItemList", `<RItemList`, "E_FAIL"},
		"Write Items":                   {"Write", vendor, list(intItems), "Items", `<RItemList`, "E_FAIL"},
		"Write Value":                   {"Write", vendor, list(intItems), "Value", `>99</Value>`, `ResultID="opc:E_BADTYPE"`},
		"Write Options":                 {"Write", vendor, `<Options ` + echo + `/>` + list(intItems), "Options", echo, "<RItemList"},
		"Write array element":           {"Write", vendor, list(`<Items ItemName="A"><Value xmlns:o="` + xmlda.Namespace + `" xsi:type="o:ArrayOfInt"><int>99</int></Value></Items>`), "int", `ArrayOfInt`, `ResultID="opc:E_BADTYPE"`},
		"Write element of any type":     {"Write", vendor, list(`<Items ItemName="A"><Value xmlns:o="` + xmlda.Namespace + `" xsi:type="o:ArrayOfAnyType"><anyType xsi:type="xsd:int">99</anyType></Value></Items>`), "anyType", `ArrayOfAnyType`, `ResultID="opc:E_BADTYPE"`},
		"Write Quality":                 {"Write", vendor, list(`<Items ItemName="A"><Value xsi:type="xsd:int">99</Value><Quality QualityField="uncertain"/></Items>`), "Quality", `uncertain`, `>99</Value>`},
		"Subscribe ItemList":            {"Subscribe", vendor, list(intItems), "ItemList", `<RItemList`, "E_FAIL"},
		"Subscribe Items":               {"Subscribe", vendor, list(intItems), "Items", `<RItemList`, "E_FAIL"},
		"Subscribe Options":             {"Subscribe", vendor, `<Options ` + echo + `/>` + list(intItems), "Options", echo, "<RItemList"},
		"PolledRefresh ServerSubHandle": {"SubscriptionPolledRefresh", "", "<ServerSubHandles>HANDLE</ServerSubHandles>", "ServerSubHandles", "SubscriptionPolledRefreshResponse", "E_NOSUBSCRIPTION"},
		"PolledRefresh Options":         {"SubscriptionPolledRefresh", "", `<Options ` + echo + `/><ServerSubHandles>HANDLE</ServerSubHandles>`, "Options", echo, "SubscriptionPolledRefreshResponse"},
		"Browse PropertyNames":          {"Browse", "", "<PropertyNames>description</PropertyNames>", "PropertyNames", "<Properties", "<Elements"},
		"GetProperties ItemIDs":         {"GetProperties", "", `<ItemIDs ItemName="A"/>`, "ItemIDs", "<PropertyLists", "GetPropertiesResponse"},
		"GetProperties PropertyNames":   {"GetProperties", "", `<ItemIDs ItemName="A"/><PropertyNames>description</PropertyNames>`, "PropertyNames", "<Properties", "<PropertyLists"},
	} {
		t.Run(name, func(t *testing.T) {
			for _, ns := range []string{xmlda.Namespace, "urn:other", ""} {
				r, ref := newTestReader(), backend.ItemRef{ItemName: "A"}
				r.Set(ref, xmlda.NewInt32(1))
				w := &storingWriter{r: r}
				be := newPropertyHandler(t, namedProperties).backend
				be.Reader, be.Writer = r, w
				h := newTestHandler(t, be, Config{}, nil)
				handle := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, subscribeRequestBody("A", "", true))).ServerSubHandle

				body := opElement(tc.op, tc.attrs, strings.ReplaceAll(tc.inner, "HANDLE", handle))
				if tc.foreign == "" {
					body = strings.Replace(body, `xmlns="`+xmlda.Namespace+`"`, `xmlns="`+ns+`"`, 1)
				} else if ns == "" {
					// Its children have none either then.
					body = strings.Replace(body, "<"+tc.foreign, `<`+tc.foreign+` xmlns=""`, 1)
				} else {
					body = strings.NewReplacer("<"+tc.foreign+" ", "<f:"+tc.foreign+` xmlns:f="`+ns+`" `,
						"<"+tc.foreign+">", "<f:"+tc.foreign+` xmlns:f="`+ns+`">`, "</"+tc.foreign, "</f:"+tc.foreign).Replace(body)
				}
				raw := readBody(t, postSOAP(t, h, body))
				// Below the operation, an element without a namespace is taken
				// for the protocol's: NothinRandom/pyopcxmlda sends such a Value.
				own := ns == xmlda.Namespace || ns == "" && tc.foreign != ""
				if has := strings.Contains(raw, tc.own); has != own {
					t.Errorf("namespace %q: %s in the reply: %v\n%s\n%s", ns, tc.own, has, body, raw)
				}
				if !own && !strings.Contains(raw, tc.want) {
					t.Errorf("namespace %q: want %s in %s", ns, tc.want, raw)
				}
				if !own && tc.foreign != "Options" && tc.foreign != "Quality" && w.items != 0 {
					t.Errorf("namespace %q: %d items were written", ns, w.items)
				}
			}
		})
	}
}

// TestForeignAttributes_AreNotTheProtocols: the attributes of the schema have
// no namespace. One that names another vocabulary is not one of them, but one
// that is qualified with the namespace of OPC XML-DA is taken for what it
// says.
func TestForeignAttributes_AreNotTheProtocols(t *testing.T) {
	for name, tc := range map[string]struct {
		op, attrs, inner string
		own              string // in the reply if the attributes with p: count
	}{
		"GetStatus":                 {"GetStatus", `p:ClientRequestHandle="crh"`, "", `"crh"`},
		"Read":                      {"Read", "", `<Options p:ClientRequestHandle="crh"/><ItemList><Items ItemName="A"/></ItemList>`, `"crh"`},
		"Read ItemName":             {"Read", "", `<Options ReturnItemName="true"/><ItemList><Items p:ItemName="A"/></ItemList>`, `ItemName="A"`},
		"Write":                     {"Write", `p:ReturnValuesOnReply="true"`, `<ItemList><Items ItemName="A"><Value xsi:type="xsd:int">99</Value></Items></ItemList>`, ">99<"},
		"Subscribe":                 {"Subscribe", `p:ReturnValuesOnReply="true"`, `<ItemList><Items ItemName="A"/></ItemList>`, ">1<"},
		"SubscriptionPolledRefresh": {"SubscriptionPolledRefresh", `p:HoldTime="tomorrow"`, `<ServerSubHandles>HANDLE</ServerSubHandles>`, "HoldTime"},
		"SubscriptionCancel":        {"SubscriptionCancel", `ServerSubHandle="HANDLE" p:ClientRequestHandle="crh"`, "", `"crh"`},
		"Browse":                    {"Browse", `p:ReturnAllProperties="true"`, "", "<Properties"},
		"GetProperties":             {"GetProperties", `p:ReturnAllProperties="true"`, `<ItemIDs ItemName="A"/>`, "<Properties"},
	} {
		t.Run(name, func(t *testing.T) {
			for _, ns := range []string{xmlda.Namespace, "urn:other"} {
				r := newTestReader()
				r.Set(backend.ItemRef{ItemName: "A"}, xmlda.NewInt32(1))
				be := newPropertyHandler(t, namedProperties).backend
				be.Reader, be.Writer = r, &storingWriter{r: r}
				h := newTestHandler(t, be, Config{}, nil)
				handle := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, subscribeRequestBody("A", "", true))).ServerSubHandle
				raw := readBody(t, postSOAP(t, h, opElement(tc.op, `xmlns:p="`+ns+`" `+strings.ReplaceAll(tc.attrs, "HANDLE", handle), strings.ReplaceAll(tc.inner, "HANDLE", handle))))
				if own := strings.Contains(raw, tc.own); own != (ns == xmlda.Namespace) {
					t.Errorf("namespace %q: %s in the reply: %v\n%s", ns, tc.own, own, raw)
				}
			}
		})
	}
}

// storingWriter writes into a testReader and counts the items.
type storingWriter struct {
	r     *testReader
	items int
}

func (w *storingWriter) Write(_ context.Context, items []backend.WriteRequestItem) ([]backend.Result[backend.WriteOutcome], error) {
	for _, it := range items {
		q := xmlda.NewGoodQuality()
		if it.Quality != nil {
			q = *it.Quality
		}
		w.r.Set(it.Ref, it.Value)
		w.r.mu.Lock()
		w.r.quality[it.Ref] = q
		w.r.mu.Unlock()
	}
	w.items += len(items)
	return make([]backend.Result[backend.WriteOutcome], len(items)), nil
}
