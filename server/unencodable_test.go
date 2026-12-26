package server

import (
	"context"
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// unencodableValues are values a backend can construct without an error
// although no response can carry them.
func unencodableValues() map[string]xmlda.Value {
	return map[string]xmlda.Value{
		"duration": xmlda.NewDuration("secret-garbage"),
		"decimal":  xmlda.NewDecimalValue("secret-garbage"),
		"empty decimal in an array": xmlda.NewArrayValue(xmlda.NewDecimalArray(
			[]xmlda.Decimal{"1.5", ""})),
		"nested value never constructed": xmlda.NewArrayValue(xmlda.NewAnyArray(
			[]xmlda.Value{xmlda.NewInt32(1), {}})),
		"year 0":          xmlda.NewDateTime(testEpoch.AddDate(-2024, 0, 0)),
		"year 0 in array": xmlda.NewArrayValue(xmlda.NewAnyArray([]xmlda.Value{xmlda.NewDate(testEpoch.AddDate(-2024, 0, 0))})),
		"QName":           xmlda.NewQNameValue(xmlda.QName{Space: "urn:v", Local: "secret garbage"}),
		"quality":         xmlda.NewQualityValue(xmlda.NewQuality("BAD", xmlda.LimitNone, 0)),
		"nil of no type":  xmlda.NewNil(xmlda.QName{Space: "urn:v", Local: "no name"}),
	}
}

// overridingWriter reports the same value back for every written item.
type overridingWriter struct{ value xmlda.Value }

func (w overridingWriter) Write(_ context.Context, items []backend.WriteRequestItem) ([]backend.Result[backend.WriteOutcome], error) {
	out := make([]backend.Result[backend.WriteOutcome], len(items))
	for i, it := range items {
		if it.Ref.ItemName == "bad" {
			out[i].Value.Value = &w.value
		}
	}
	return out, nil
}

// TestUnencodableBackendValue_CostsOnlyItsItem pins that a value the
// backend should not have returned is that one item's condition. It used to
// fail the encoding of the whole response — a fault, which per §2.6 p. 21
// says that the operation "fails entirely" — or, for a decimal, to go out
// as it was and make the response invalid.
func TestUnencodableBackendValue_CostsOnlyItsItem(t *testing.T) {
	for name, bad := range unencodableValues() {
		t.Run(name, func(t *testing.T) {
			be, _, reader := newRWBackend(t)
			reader.Set(backend.ItemRef{ItemName: "good"}, xmlda.NewInt32(7))
			reader.Set(backend.ItemRef{ItemName: "bad"}, bad)
			be.Writer = overridingWriter{bad}
			props := []backend.Property{
				{ID: xmlda.PropValue, Value: bad},
				{ID: xmlda.PropDescription, Value: xmlda.NewString("fine")},
			}
			be.Properties = &testProperties{props: map[backend.ItemRef][]backend.Property{{ItemName: "good"}: props}}
			be.Browser = &testBrowser{result: backend.BrowseResult{Elements: []backend.BrowseElement{
				{Name: "good", IsItem: true, Ref: &backend.ItemRef{ItemName: "good"}, Properties: props},
			}}}
			log := &recordingLogger{}
			h := newTestHandler(t, be, Config{}, clock.Real{})
			h.log = log

			check := func(op string, items []xmlda.ItemValue, errs xmlda.Errors) {
				t.Helper()
				if len(items) != 2 {
					t.Fatalf("%s: got %d items, want 2", op, len(items))
				}
				got := itemByHandle(t, items, "bad")
				if got.ResultID != xmlda.ErrFail || got.Value != nil {
					t.Errorf("%s: the bad item has ResultID %v and value %v, want E_FAIL and none", op, got.ResultID, got.Value)
				}
				if got.Quality == nil || !got.Quality.IsBad() {
					t.Errorf("%s: the bad item has quality %+v, want bad", op, got.Quality)
				}
				if got.DiagnosticInfo == nil || *got.DiagnosticInfo == "" || strings.Contains(*got.DiagnosticInfo, "secret") {
					t.Errorf("%s: DiagnosticInfo = %v, want the reason without the value", op, got.DiagnosticInfo)
				}
				if good := itemByHandle(t, items, "good"); !good.ResultID.IsZero() || good.Value == nil {
					t.Errorf("%s: the good item was lost: %+v", op, good)
				}
				if len(errs) != 1 || errs[0].ID != xmlda.ErrFail {
					t.Errorf("%s: Errors = %+v, want one entry for E_FAIL", op, errs)
				}
			}
			request := func(op, attrs, item string) string {
				return soapEnvelopeOpen + `<` + op + ` xmlns="` + xmlda.Namespace + `" xmlns:xsd="` + xmlda.XSDNamespace +
					`" xmlns:xsi="` + xmlda.XSINamespace + `" ` + attrs + `><Options ReturnDiagnosticInfo="true"/><ItemList>` +
					strings.ReplaceAll(item, "NAME", "good") + strings.ReplaceAll(item, "NAME", "bad") +
					`</ItemList></` + op + `>` + soapEnvelopeClose
			}
			const plainItem = `<Items ItemName="NAME" ClientItemHandle="NAME"/>`

			read := decodeResponse[xmlda.ReadResponse](t, postSOAP(t, h, request("Read", "", plainItem)))
			check("Read", read.RItemList.Items, read.Errors)

			write := decodeResponse[xmlda.WriteResponse](t, postSOAP(t, h, request("Write", `ReturnValuesOnReply="true"`,
				`<Items ItemName="NAME" ClientItemHandle="NAME"><Value xsi:type="xsd:int">1</Value></Items>`)))
			// Here the bad item was written, and a value that cannot be
			// shown does not change that.
			if len(write.RItemList.Items) != 2 || len(write.Errors) != 0 {
				t.Fatalf("Write: %d items and Errors %+v, want 2 and none", len(write.RItemList.Items), write.Errors)
			}
			if got := itemByHandle(t, write.RItemList.Items, "bad"); !got.ResultID.IsZero() || got.Value != nil ||
				got.Quality == nil || !got.Quality.IsBad() ||
				deref(got.DiagnosticInfo) == "" || strings.Contains(deref(got.DiagnosticInfo), "secret") {
				t.Errorf("Write: got %+v for the bad item, want the result of the write, no value, and the reason", got)
			}
			if good := itemByHandle(t, write.RItemList.Items, "good"); !good.ResultID.IsZero() || good.Value == nil {
				t.Errorf("Write: the good item was lost: %+v", good)
			}

			sub := decodeResponse[xmlda.SubscribeResponse](t, postSOAP(t, h, request("Subscribe", `ReturnValuesOnReply="true"`, plainItem)))
			var subItems []xmlda.ItemValue
			for _, it := range sub.RItemList.Items {
				subItems = append(subItems, it.ItemValue)
			}
			check("Subscribe", subItems, sub.Errors)

			refresh := decodeResponse[xmlda.SubscriptionPolledRefreshResponse](t, postSOAP(t, h,
				strings.Replace(polledRefreshRequestBody(sub.ServerSubHandle, "", 0, true),
					`<ServerSubHandles>`, `<Options ReturnDiagnosticInfo="true"/><ServerSubHandles>`, 1)))
			if len(refresh.RItemList) != 1 {
				t.Fatalf("SubscriptionPolledRefresh: got %d lists, want 1", len(refresh.RItemList))
			}
			check("SubscriptionPolledRefresh", refresh.RItemList[0].Items, refresh.Errors)

			checkProperties := func(op string, got []xmlda.ItemProperty) {
				t.Helper()
				if len(got) != 2 {
					t.Fatalf("%s: got %d properties, want 2", op, len(got))
				}
				if got[0].ResultID != xmlda.ErrFail || got[0].Value != nil {
					t.Errorf("%s: the bad property has ResultID %v and value %v, want E_FAIL and none", op, got[0].ResultID, got[0].Value)
				}
				if !got[1].ResultID.IsZero() || got[1].Value == nil {
					t.Errorf("%s: the good property was lost: %+v", op, got[1])
				}
			}
			gp := decodeResponse[xmlda.GetPropertiesResponse](t, postSOAP(t, h, soapEnvelopeOpen+`<GetProperties xmlns="`+xmlda.Namespace+
				`" ReturnAllProperties="true" ReturnPropertyValues="true"><ItemIDs ItemName="good"/></GetProperties>`+soapEnvelopeClose))
			checkProperties("GetProperties", gp.PropertyLists[0].Properties)
			browse := decodeResponse[xmlda.BrowseResponse](t, postSOAP(t, h, soapEnvelopeOpen+`<Browse xmlns="`+xmlda.Namespace+
				`" ReturnAllProperties="true" ReturnPropertyValues="true" ReturnErrorText="true"/>`+soapEnvelopeClose))
			checkProperties("Browse", browse.Elements[0].Properties)
			if len(browse.Errors) != 1 || browse.Errors[0].ID != xmlda.ErrFail {
				t.Errorf("Browse: Errors = %+v, want one entry for E_FAIL", browse.Errors)
			}

			// Logged for the operator, who needs to know the item — but
			// never its value (telemetry.Logger's rule).
			logged := strings.Join(log.Lines(), "\n")
			if n := strings.Count(logged, "cannot be encoded"); n != 6 {
				t.Errorf("got %d log entries, want one per operation:\n%s", n, logged)
			}
			if !strings.Contains(logged, "bad") || strings.Contains(logged, "secret") {
				t.Errorf("the log does not name the item, or shows its value:\n%s", logged)
			}
		})
	}
}
