package wire

import (
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/xmlda"
)

// derivedCases has for each type an array can have elements of the types of
// XML Schema derived from it by restriction, each with a literal of it, and one
// that is none but would be one of the element's type ("" if there is no such).
var derivedCases = map[string]map[string][2]string{
	"decimal": {"integer": {"1", "1.5"}, "nonPositiveInteger": {"-1", "1"}, "negativeInteger": {"-1", "0"}, "nonNegativeInteger": {"1", "-1"},
		"positiveInteger": {"1", "0"}, "long": {"1", "9223372036854775808"}, "int": {"1", "2147483648"}, "short": {"1", "32768"}, "byte": {"1", "128"},
		"unsignedLong": {"1", "-1"}, "unsignedInt": {"1", "4294967296"}, "unsignedShort": {"1", "65536"}, "unsignedByte": {"1", "256"}},
	"long":          {"int": {"1", "2147483648"}, "short": {"1", "32768"}, "byte": {"1", "128"}},
	"int":           {"short": {"1", "32768"}, "byte": {"1", "128"}},
	"short":         {"byte": {"1", "128"}},
	"unsignedLong":  {"unsignedInt": {"1", "4294967296"}, "unsignedShort": {"1", "65536"}, "unsignedByte": {"1", "256"}},
	"unsignedInt":   {"unsignedShort": {"1", "65536"}, "unsignedByte": {"1", "256"}},
	"unsignedShort": {"unsignedByte": {"1", "256"}},
	"string": {"normalizedString": {"a", ""}, "token": {"a", ""}, "language": {"de-DE", "a b"}, "NMTOKEN": {"1", "a b"}, "Name": {"a:b", "1"},
		"NCName": {"a", "a:b"}},
	"byte": nil, "unsignedByte": nil, "float": nil, "double": nil, "boolean": nil, "dateTime": nil,
}

// TestArrayElement_OfADerivedType: an xsi:type may name a type derived from the
// one the element is declared with (XML Schema Part 1, §3.3.4, cvc-elt 4.3), and
// then the content has to be a literal of that one.
func TestArrayElement_OfADerivedType(t *testing.T) {
	decode := func(elem, typ, literal string) (xmlda.Value, error) {
		attr := ""
		if typ != "" {
			attr = ` xsi:type="xsd:` + typ + `"`
		}
		name := strings.ToUpper(elem[:1]) + elem[1:]
		if elem == "byte" || elem == "unsignedByte" {
			name = "Byte"
		}
		req, err := decodeAttr(t, `<Write NS><ItemList><Items><Value xsi:type="ArrayOf`+name+`"><`+elem+attr+`>`+literal+`</`+elem+`></Value></Items></ItemList></Write>`, "", true)
		item := req.(*WriteRequest).ItemList.Items[0]
		if item.Value == nil {
			return xmlda.Value{}, err
		}
		return *item.Value, err
	}
	literals := map[string]string{"boolean": "1", "float": "1", "double": "1", "dateTime": "2026-01-01T00:00:00Z", "string": "a"}
	others := []string{"string", "boolean", "float", "double", "dateTime", "date", "time", "duration", "QName", "anyURI", "hexBinary", "base64Binary",
		"gYear", "anyType", "anySimpleType", "NMTOKENS", "ID", "IDREF", "ENTITY", "nosuch"}
	for name := range derivedCases {
		others = append(others, name)
	}
	for name := range derivedCases["decimal"] {
		others = append(others, name)
	}
	for name := range derivedCases["string"] {
		others = append(others, name)
	}
	for elem, derived := range derivedCases {
		if elem == "unsignedByte" {
			continue // there is no ArrayOfUnsignedByte
		}
		for typ, literal := range derived {
			got, err := decode(elem, typ, literal[0])
			want, wantErr := decode(elem, "", literal[0])
			if err != nil || wantErr != nil || !got.Equal(want) {
				t.Errorf("%s of type %s: got %v, %v; want %v, %v", elem, typ, got, err, want, wantErr)
			}
			if literal[1] == "" {
				continue
			}
			if _, err := decode(elem, "", literal[1]); err != nil {
				t.Errorf("%s: %q is refused, so it shows nothing: %v", elem, literal[1], err)
			}
			if _, err := decode(elem, typ, literal[1]); err == nil {
				t.Errorf("%s of type %s: %q is accepted", elem, typ, literal[1])
			}
		}
		for _, typ := range others {
			if _, ok := derived[typ]; ok || typ == elem {
				continue
			}
			literal := literals[elem]
			if literal == "" {
				literal = "1"
			}
			if _, err := decode(elem, typ, literal); err == nil {
				t.Errorf("%s of type %s, which is not derived from it, is accepted", elem, typ)
			}
		}
	}

	// The type says what of the whitespace belongs to the string.
	for typ, want := range map[string]string{"": " a\t\n b ", "normalizedString": " a   b ", "token": "a b"} {
		if got, err := decode("string", typ, " a\t\n b "); err != nil || !got.Equal(xmlda.NewArrayValue(xmlda.NewStringArray([]string{want}))) {
			t.Errorf("a string of type %q: %v, %v; want %q", typ, got, err, want)
		}
	}
	for typ, ok := range map[string]bool{"string": true, "token": true, "int": false} {
		_, err := decodeAttr(t, `<Write NS><ItemList><Items><Value xsi:type="ArrayOfString"><string xsi:nil="true" xsi:type="xsd:`+typ+`"/></Value></Items></ItemList></Write>`, "", true)
		if (err == nil) != ok {
			t.Errorf("nil of type %s: %v", typ, err)
		}
	}
}
