package wire

import (
	"encoding/xml"
	"fmt"
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/internal/valuecheck"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

const valueTag = `<Value xmlns:xsi="` + XSINamespace + `" xmlns:xsd="` + xmlda.XSDNamespace + `" xmlns:opc="` + xmlda.Namespace + `" xmlns:v="urn:v" xsi:type="%s">%s</Value>`

// TestCheckedValue_CannotBeChanged: a value is checked once, which is enough
// because writing into what Raw returned changes nothing about it.
func TestCheckedValue_CannotBeChanged(t *testing.T) {
	const year = `<opc:anyType xsi:type="xsd:gYear">2026</opc:anyType>`
	for name, tc := range map[string]struct {
		xsiType, content string
		sent             string
		raw              func(xmlda.Value) (xmlda.RawValue, error)
	}{
		"value":     {"xsd:gYear", "2026", ">2026<", xmlda.Value.Raw},
		"namespace": {"v:T", "<v:a/>", `"urn:v"`, xmlda.Value.Raw},
		"element": {"opc:ArrayOfAnyType", year + year, ">2026<", func(v xmlda.Value) (xmlda.RawValue, error) {
			return elementsOfAny(t, v)[1].Raw()
		}},
		"nested element": {"opc:ArrayOfAnyType", `<opc:anyType xsi:type="opc:ArrayOfAnyType">` + year + `</opc:anyType>`, ">2026<", func(v xmlda.Value) (xmlda.RawValue, error) {
			return elementsOfAny(t, elementsOfAny(t, v)[0])[0].Raw()
		}},
	} {
		t.Run(name, func(t *testing.T) {
			var v xmlda.Value
			if err := Decode(fmt.Appendf(nil, valueTag, tc.xsiType, tc.content), into(&v)); err != nil {
				t.Fatal(err)
			}
			if err := valuecheck.Check(&v); err != nil {
				t.Fatal(err)
			}
			encode := func() (sent string, checked int) {
				count := func(n int) { checked += n }
				valuecheck.Counter.Store(&count)
				defer valuecheck.Counter.Store(nil)
				var out strings.Builder
				if err := xml.NewEncoder(&out).EncodeElement(ItemValue{Value: &v}, xml.StartElement{Name: xml.Name{Local: "Items"}}); err != nil {
					t.Fatal(err)
				}
				return out.String(), checked
			}
			want, n := encode()
			if n != 0 || !strings.Contains(want, tc.sent) {
				t.Fatalf("%d bytes of a checked value were checked again, and it was written as %s", n, want)
			}
			raw, err := tc.raw(v)
			if err != nil {
				t.Fatal(err)
			}
			raw.InnerXML[0] = 'x'
			for prefix := range raw.Namespaces {
				raw.Namespaces[prefix] = "urn:other"
			}
			if got, n := encode(); n != 0 || got != want {
				t.Errorf("%d bytes were checked again, and after the change the value is written as\n%s\nnot\n%s", n, got, want)
			}
		})
	}
}

// TestCheckedValue_OtherContentIsCheckedAgain: what is made of a checked value
// does not count as checked.
func TestCheckedValue_OtherContentIsCheckedAgain(t *testing.T) {
	e := ValueElement{Value: xmlda.NewString("P1D")}
	if err := valuecheck.Check(&e.Value); err != nil || !isChecked(&e.Value) {
		t.Fatal("not checked, or", err)
	}
	if err := applyValueTypeQualifier(&e, xmlda.QName{Space: xmlda.XSDNamespace, Local: "duration"}); err != nil {
		t.Fatal(err)
	}
	if e.Value.Type() != xmlda.TypeDuration || isChecked(&e.Value) {
		t.Error("a string that became a duration still counts as checked, or became none")
	}
	v := xmlda.NewString("no duration")
	if err := valuecheck.Check(&v); err != nil {
		t.Fatal(err)
	}
	e.Value = v
	if applyValueTypeQualifier(&e, xmlda.QName{Space: xmlda.XSDNamespace, Local: "duration"}) == nil {
		t.Error("something that is no duration became one")
	}
	valuecheck.SetRaw(&v, xmlda.RawValue{TypeName: xmlda.QName{Space: xmlda.XSDNamespace, Local: "duration"}, InnerXML: []byte("no duration")})
	if isChecked(&v) || valuecheck.Check(&v) == nil {
		t.Error("a checked value that became another one still counts as checked")
	}
	if isChecked(&v) {
		t.Error("a value that did not pass counts as checked")
	}
	var decoded ValueElement
	if err := Decode(fmt.Appendf(nil, valueTag, "xsd:string", "x"), &decoded); err != nil || isChecked(&decoded.Value) {
		t.Errorf("a decoded value counts as checked, or %v", err)
	}
}

// isChecked reports whether a check of v, which has some content, does not look
// at that. If it does and v passes, v is checked afterwards; so it looks at a
// copy.
func isChecked(v *xmlda.Value) bool {
	read, value := 0, *v
	count := func(n int) { read += n }
	valuecheck.Counter.Store(&count)
	defer valuecheck.Counter.Store(nil)
	return valuecheck.Check(&value) == nil && read == 0
}

// elementsOfAny returns the elements of an ArrayOfAnyType.
func elementsOfAny(t *testing.T, v xmlda.Value) []xmlda.Value {
	t.Helper()
	array, err := v.Array()
	if err != nil {
		t.Fatal(err)
	}
	elems, err := array.Any()
	if err != nil {
		t.Fatal(err)
	}
	return elems
}

// TestLongLiteralsAreReadOnce: whatever the type, a check reads the content
// once, and the encoder writes at least what valuecheck.Size says.
func TestLongLiteralsAreReadOnce(t *testing.T) {
	digits := strings.Repeat("1", 1<<16)
	for _, v := range []xmlda.Value{
		xmlda.NewString(digits), xmlda.NewDecimalValue(xmlda.Decimal(digits)), duration("P" + digits + "D"), xmlda.NewQNameValue(xmlda.QName{Space: "urn:a", Local: "a" + digits}),
		xmlda.NewBytes([]byte(digits)), xmlda.NewArrayValue(xmlda.NewStringArray([]string{digits, ""})), xmlda.NewArrayValue(xmlda.NewInt32Array(make([]int32, 1000))),
		xmlda.NewArrayValue(xmlda.NewAnyArray([]xmlda.Value{xmlda.NewInt8(1), xmlda.NewString(digits)})), xmlda.NewBool(true), xmlda.NewInt32(1),
		decoded(t, "xsd:gYear", digits), decoded(t, "xsd:token", digits+"&amp;<!-- -->"), decoded(t, "opc:ArrayOfString", "<opc:string/>"),
	} {
		var read int64
		count := func(n int) { read += int64(n) }
		valuecheck.Counter.Store(&count)
		err := valuecheck.Check(&v)
		valuecheck.Counter.Store(nil)
		sent, content := valuecheck.Size(&v)
		if err != nil || read > content {
			t.Errorf("%s: %d bytes read of %d, %v", v.TypeName(), read, content, err)
		}
		var out strings.Builder
		start := xml.StartElement{Name: xml.Name{Local: "Value"}}
		if err := xml.NewEncoder(&out).EncodeElement(ValueElement{Value: v}, start); err != nil {
			t.Errorf("%s: %v", v.TypeName(), err)
		}
		inner := out.String()[strings.Index(out.String(), ">")+1:]
		if n := int64(len(inner)) - int64(len("</Value>")); n < sent {
			t.Errorf("%s: %d bytes written, less than the %d that were certain", v.TypeName(), n, sent)
		}
	}
}

func decoded(t *testing.T, xsiType, content string) xmlda.Value {
	t.Helper()
	var v xmlda.Value
	if err := Decode(fmt.Appendf(nil, valueTag, xsiType, content), into(&v)); err != nil {
		t.Fatal(err)
	}
	return v
}
