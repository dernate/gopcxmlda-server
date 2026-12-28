package xmlda

import (
	"encoding/xml"
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/internal/valuecheck"
)

// TestEveryValueIsWritten: a Value has no exported field and no method of
// encoding/xml. A structure that has one in it, instead of a ValueElement, is
// written with an empty <Value/> and without an error. So each structure of a
// message that has a value is here.
func TestEveryValueIsWritten(t *testing.T) {
	quality := NewQuality(QualityUncertain, LimitLow, 7)
	date, err := NewString("2026-03-14").ConvertTo(TypeDate)
	if err != nil {
		t.Fatal(err)
	}
	for name, v := range map[string]struct {
		value             Value
		inItem, inElement string
	}{
		"int":     {NewInt32(42), `xsi:type="xsd:int"`, `>42</`},
		"array":   {NewArrayValue(NewStringArray([]string{"x"})), `xsi:type="opc:ArrayOfString"`, `<string>x</string>`},
		"date":    {date, `ValueTypeQualifier="xsd:date"`, `>2026-03-14`},
		"vendor":  {decoded(t, "v:T", `<a>x</a>`), `xsi:type="ext:T"`, `<a>x</a>`},
		"quality": {NewQualityValue(quality), `xsi:type="opc:OPCQuality"`, `LimitField="low"`},
	} {
		iv := ItemValue{ItemName: "A", Value: &v.value, Quality: &quality}
		for where, structure := range map[string]any{
			"ItemValue":                              iv,
			"ItemValueList":                          ItemValueList{Items: []ItemValue{iv}},
			"WriteRequest":                           WriteRequest{ItemList: WriteItemList{Items: []ItemValue{iv}}},
			"ReadResponse":                           ReadResponse{RItemList: ItemValueList{Items: []ItemValue{iv}}},
			"SubscribeItemValue":                     SubscribeItemValue{ItemValue: iv},
			"SubscribeReplyItemList":                 SubscribeReplyItemList{Items: []SubscribeItemValue{{ItemValue: iv}}},
			"SubscriptionPolledRefreshReplyItemList": SubscriptionPolledRefreshReplyItemList{Items: []ItemValue{iv}},
			"ItemProperty":                           ItemProperty{Name: QName{Namespace, "value"}, Value: &v.value},
			"BrowseElement":                          BrowseElement{Properties: []ItemProperty{{Name: QName{Namespace, "value"}, Value: &v.value}}},
			"PropertyReplyList":                      PropertyReplyList{Properties: []ItemProperty{{Name: QName{Namespace, "value"}, Value: &v.value}}},
		} {
			out, err := xmlMarshalNamed(t, "Items", structure)
			if err != nil {
				t.Errorf("%s in %s: %v", name, where, err)
				continue
			}
			want := []string{v.inItem, v.inElement}
			if strings.Contains(where, "Property") || where == "BrowseElement" {
				want[0] = strings.Replace(want[0], "ValueTypeQualifier", "xsi:type", 1)
			} else {
				want = append(want, `QualityField="uncertain" LimitField="low" VendorField="7"`)
			}
			for _, part := range want {
				if !strings.Contains(string(out), part) {
					t.Errorf("%s in %s: no %s in %s", name, where, part, out)
				}
			}
		}
	}
}

// TestNoUncheckedValueIsWritten: whatever way a value takes into a message, one
// that CheckEncodable refuses does not get there.
func TestNoUncheckedValueIsWritten(t *testing.T) {
	text, duration := NewString("\x01"), NewDuration("P1")
	year := NewInt32(1)
	valuecheck.SetRaw(&year, RawValue{TypeName: QName{XSDNamespace, "gYear"}, InnerXML: []byte("x")})
	for _, v := range []Value{{}, text, duration, year, NewQualityValue(NewQuality("BAD", "", 0)),
		NewNil(QName{Space: "urn:v"}), NewArrayValue(NewAnyArray([]Value{NewInt32(1), year}))} {
		for where, structure := range map[string]any{
			"ValueElement": ValueElement{Value: v},
			"ItemValue":    ItemValue{Value: &v},
			"ItemProperty": ItemProperty{Name: QName{Namespace, "value"}, Value: &v},
		} {
			if out, err := xml.Marshal(structure); err == nil {
				t.Errorf("%s has %s", where, out)
			}
		}
	}
	bad := NewQuality(QualityGood, "None", 0)
	if out, err := xml.Marshal(ItemValue{Quality: &bad}); err == nil {
		t.Errorf("sent %s", out)
	}
}
