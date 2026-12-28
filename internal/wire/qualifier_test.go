package wire

import (
	"encoding/xml"
	"strings"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestItemValue_TransmitsWithQualifier pins the form of §2.7.1 p.24: "time,
// and date are transmitted as dateTime while duration is transmitted as a
// string. A ValueTypeQualifier attribute is included when values of this
// type are transmitted between client and server."
func TestItemValue_TransmitsWithQualifier(t *testing.T) {
	at := time.Date(2026, 3, 14, 15, 9, 26, 500_000_000, time.UTC)
	east := time.FixedZone("", 2*60*60)
	for _, tc := range []struct {
		value                    xmlda.Value
		xsiType, text, qualifier string
	}{
		{xmlda.NewTime(at), "dateTime", "1899-12-30T15:09:26.5Z", "time"},
		{xmlda.NewTime(at.In(east)), "dateTime", "1899-12-30T17:09:26.5+02:00", "time"},
		{xmlda.NewTime(at.In(xmlda.NoTimezone)), "dateTime", "1899-12-30T15:09:26.5", "time"},
		{xmlda.NewDate(at), "dateTime", "2026-03-14T00:00:00Z", "date"},
		{xmlda.NewDate(at.In(east)), "dateTime", "2026-03-14T00:00:00+02:00", "date"},
		{xmlda.NewDate(at.In(xmlda.NoTimezone)), "dateTime", "2026-03-14T00:00:00", "date"},
		{duration("P1DT2H"), "string", "P1DT2H", "duration"},
		{xmlda.NewNil(xmlda.QName{Space: xmlda.XSDNamespace, Local: "time"}), "dateTime", "", "time"},
		{xmlda.NewNil(xmlda.QName{Space: xmlda.XSDNamespace, Local: "duration"}), "string", "", "duration"},
		// The types themselves have no qualifier.
		{xmlda.NewDateTime(at), "dateTime", "2026-03-14T15:09:26.500Z", ""},
		{xmlda.NewString("P1D"), "string", "P1D", ""},
	} {
		out, err := xml.Marshal(ItemValue{ItemName: "A", Value: &tc.value})
		if err != nil {
			t.Errorf("%s: %v", tc.value.TypeName(), err)
			continue
		}
		got := string(out)
		if !strings.Contains(got, `xsi:type="xsd:`+tc.xsiType+`"`) || tc.text != "" && !strings.Contains(got, ">"+tc.text+"</Value>") {
			t.Errorf("%s: not sent as the %s %q: %s", tc.value.TypeName(), tc.xsiType, tc.text, got)
		}
		if want := `ValueTypeQualifier="xsd:` + tc.qualifier + `"`; strings.Contains(got, "ValueTypeQualifier") != (tc.qualifier != "") ||
			tc.qualifier != "" && !strings.Contains(got, want) {
			t.Errorf("%s: want the qualifier %q: %s", tc.value.TypeName(), tc.qualifier, got)
		}

		var back ItemValue
		if err := decodeFragment(out, &back); err != nil || back.DecodeErr != nil || back.Value == nil {
			t.Errorf("%s: decoding: %v, %+v", got, err, back)
			continue
		}
		if back.Value.TypeName() != tc.value.TypeName() || back.Value.IsNil() != tc.value.IsNil() ||
			!tc.value.IsNil() && sentAs(t, *back.Value) != sentAs(t, tc.value) {
			t.Errorf("%s: came back as %+v", got, *back.Value)
		}
	}
	bad := duration("garbage")
	if out, err := xml.Marshal(ItemValue{Value: &bad}); err == nil {
		t.Errorf("an invalid duration was sent: %s", out)
	}
}

// TestDirectForm_WhereThereIsNoQualifier: neither an ItemProperty nor an
// array element has a ValueTypeQualifier (Appendix B), so the type has to be
// named by the xsi:type.
func TestDirectForm_WhereThereIsNoQualifier(t *testing.T) {
	d := xmlda.NewDate(time.Date(2026, 3, 14, 0, 0, 0, 0, xmlda.NoTimezone))
	array := xmlda.NewArrayValue(xmlda.NewAnyArray([]xmlda.Value{d, duration("P1D")}))
	for name, v := range map[string]any{
		"property": ItemProperty{Name: xmlda.QName{Space: xmlda.Namespace, Local: "value"}, Value: &d},
		"array":    ItemValue{Value: &array},
	} {
		out, err := xml.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if got := string(out); !strings.Contains(got, `"xsd:date"`) || !strings.Contains(got, ">2026-03-14</") || strings.Contains(got, "ValueTypeQualifier") {
			t.Errorf("%s: %s", name, got)
		}
	}
}

// TestValueTypeQualifier_BothFormsAreEqual: a subscription must not see a
// change because a client used the other form, or another made-up date.
func TestValueTypeQualifier_BothFormsAreEqual(t *testing.T) {
	for name, forms := range map[string][]string{
		"time": {
			`><Value xsi:type="xsd:time">10:00:00+02:00</Value>`,
			` ValueTypeQualifier="xsd:time"><Value xsi:type="xsd:dateTime">0001-01-01T10:00:00+02:00</Value>`,
			` ValueTypeQualifier="xsd:time"><Value xsi:type="xsd:dateTime">2026-03-14T10:00:00+02:00</Value>`,
		},
		"date": {
			`><Value xsi:type="xsd:date">2026-03-14</Value>`,
			` ValueTypeQualifier="xsd:date"><Value xsi:type="xsd:dateTime">2026-03-14T00:00:00</Value>`,
			` ValueTypeQualifier="xsd:date"><Value xsi:type="xsd:dateTime">2026-03-14T12:30:00</Value>`,
		},
		"duration": {
			`><Value xsi:type="xsd:duration">P1D</Value>`,
			` ValueTypeQualifier="xsd:duration"><Value xsi:type="xsd:string">P1D</Value>`,
		},
	} {
		var first xmlda.Value
		for i, form := range forms {
			var iv ItemValue
			doc := `<Items xmlns:xsi="` + XSINamespace + `" xmlns:xsd="` + xmlda.XSDNamespace + `"` + form + `</Items>`
			if err := decodeFragment([]byte(doc), &iv); err != nil || iv.DecodeErr != nil {
				t.Fatalf("%s: %v, %v", form, err, iv.DecodeErr)
			}
			if i == 0 {
				first = *iv.Value
			} else if string(iv.Value.Type()) != name || !iv.Value.Equal(first) {
				t.Errorf("%s: got %+v, want %+v", form, *iv.Value, first)
			}
		}
	}
}

// TestValueTypeQualifier_IgnoredForOtherTypes: "For all values of types
// other than time, date and duration, this attribute will be missing or if
// not missing, then ignored" (§3.1.5 p.31).
func TestValueTypeQualifier_IgnoredForOtherTypes(t *testing.T) {
	for _, qualifier := range []string{"", "nowhere:int", "xsd:time", "a:b:c"} {
		var iv ItemValue
		doc := `<Items xmlns:xsi="` + XSINamespace + `" xmlns:xsd="` + xmlda.XSDNamespace + `" ValueTypeQualifier="` + qualifier +
			`"><Value xsi:type="xsd:int">5</Value></Items>`
		if err := decodeFragment([]byte(doc), &iv); err != nil || iv.DecodeErr != nil || iv.Value == nil || !iv.Value.Equal(xmlda.NewInt32(5)) {
			t.Errorf("qualifier %q: %v, %+v", qualifier, err, iv)
		}
	}
}

// sentAs is the literal that is sent for v, a scalar.
func sentAs(t *testing.T, v xmlda.Value) string {
	t.Helper()
	val, err := scalarOf(&v)
	if err != nil {
		t.Fatal(err)
	}
	text, err := formatScalar(v.Type(), val)
	if err != nil {
		t.Fatal(err)
	}
	return text
}

// TestValueTypeQualifier_ThatDoesNotFit: a qualifier for another type than the
// value was transmitted as leaves the value as it is.
func TestValueTypeQualifier_ThatDoesNotFit(t *testing.T) {
	for _, tc := range []struct {
		value     xmlda.Value
		qualifier string
	}{
		{xmlda.NewInt32(1), "duration"},
		{xmlda.NewInt32(1), "time"},
		{xmlda.NewString("12:00:00Z"), "date"},
	} {
		e := ValueElement{Value: tc.value}
		if err := applyValueTypeQualifier(&e, xmlda.QName{Space: xmlda.XSDNamespace, Local: tc.qualifier}); err != nil || !e.Value.Equal(tc.value) {
			t.Errorf("%s as %s: %+v, %v", tc.value.TypeName(), tc.qualifier, e.Value, err)
		}
	}
	e := ValueElement{Value: duration("not a duration")}
	if out, err := xml.Marshal(e); err == nil {
		t.Errorf("sent %s", out)
	}
}

func TestScalarValue_UnknownType(t *testing.T) {
	if v, err := scalarValue(xmlda.TypeInt, struct{}{}); err == nil {
		t.Errorf("got %+v", v)
	}
	array := xmlda.NewArrayValue(xmlda.NewInt32Array(nil))
	if v, err := scalarOf(&array); err == nil {
		t.Errorf("got %+v", v)
	}
}
