package wire

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/xmlda"
)

// literals are contents of an element of some type, as they are in the
// document: those that XML Schema allows and those that it does not.
// Unsupported are among the former, but beyond the range of the Go type.
// Tolerated are not among them, but accepted from a client; see
// toleratedLiterals.
type literals struct{ Valid, Invalid, Unsupported, Tolerated []string }

// readLiterals returns testdata/literals.json, which has them for each type of
// XML Schema that a value can have. Package internal/schemacheck compares the
// same table with what xmllint says.
func readLiterals(t *testing.T) map[string]literals {
	t.Helper()
	data, err := os.ReadFile("../../testdata/literals.json")
	if err != nil {
		t.Fatal(err)
	}
	var table map[string]literals
	if err := json.Unmarshal(data, &table); err != nil {
		t.Fatal(err)
	}
	return table
}

func TestLiteralsOfPassedThroughTypes(t *testing.T) {
	table := readLiterals(t)
	const ns = `xmlns="` + xmlda.Namespace + `" xmlns:p="` + xmlda.Namespace + `" xmlns:xsd="` + xmlda.XSDNamespace + `" xmlns:xsi="` + XSINamespace + `"`
	for name, rows := range table {
		if _, ok := understoodTypes[xmlda.ScalarType(name)]; ok {
			continue // see TestLiteralsOfUnderstoodTypes
		}
		t.Run(name, func(t *testing.T) {
			if v := xmlda.NewNil(xmlda.QName{Space: xmlda.XSDNamespace, Local: name}); v.Kind() != xmlda.KindUnknown || v.CheckEncodable() != nil {
				t.Error("is not passed through")
			}
			try := func(literal string, want bool) {
				var v, a xmlda.Value
				err := Decode([]byte(`<Value `+ns+` xsi:type="xsd:`+name+`">`+literal+`</Value>`), into(&v))
				if (err == nil) != want {
					t.Errorf("%q: %v, valid should be %v", literal, err, want)
				}
				arrayErr := Decode([]byte(`<Value `+ns+` xsi:type="p:ArrayOfAnyType"><anyType xsi:type="xsd:`+name+`">`+
					literal+`</anyType></Value>`), into(&a))
				if (arrayErr == nil) != want {
					t.Errorf("%q in an array: %v, valid should be %v", literal, arrayErr, want)
				}
				if err != nil {
					if text := strings.TrimSpace(literal); len(text) > 2 && strings.Contains(err.Error(), text) {
						t.Errorf("%q: the error contains the value, which must not end up in a log: %v", literal, err)
					}
					return
				}
				if raw, err := v.Raw(); err != nil || string(raw.InnerXML) != literal {
					t.Errorf("%q became %q, %v", literal, raw.InnerXML, err)
				}
				if err := v.CheckEncodable(); err != nil {
					t.Errorf("%q: %v", literal, err)
				}
			}
			for _, literal := range rows.Valid {
				try(literal, true)
			}
			for _, literal := range rows.Invalid {
				try(literal, false)
			}
		})
	}
}

// TestLiteralsOfUnderstoodTypes: what a client sends for one of these types is
// accepted only if it is a literal of it, wherever a value can have the type.
func TestLiteralsOfUnderstoodTypes(t *testing.T) {
	table := readLiterals(t)
	// Package xmlda has a test that the table has every type.
	for name, rows := range table {
		st := xmlda.ScalarType(name)
		if xmlda.NewNil(xmlda.QName{Space: xmlda.XSDNamespace, Local: name}).Kind() != xmlda.KindScalar {
			continue // see TestLiteralsOfPassedThroughTypes
		}
		if _, ok := understoodTypes[st]; !ok {
			t.Errorf("%s has no check for its literals", name)
		}
		decode := func(xsiType, content string) (v xmlda.Value, err error) {
			err = Decode(fmt.Appendf(nil, valueTag, xsiType, content), into(&v))
			return v, err
		}
		try := func(literal string, want bool) {
			v, err := decode("xsd:"+name, literal)
			if (err == nil) != want {
				t.Errorf("%s %q: %v, accepted should be %v", name, literal, err, want)
			}
			forms := map[string]string{"opc:ArrayOfAnyType": `<opc:anyType xsi:type="xsd:` + name + `">` + literal + `</opc:anyType>`}
			array := xmlda.QName{Space: xmlda.Namespace, Local: "ArrayOf" + strings.ToUpper(name[:1]) + name[1:]}
			if xmlda.NewNil(array).Kind() == xmlda.KindArray {
				forms["opc:"+array.Local] = "<opc:" + name + ">" + literal + "</opc:" + name + ">"
			}
			for xsiType, content := range forms {
				if _, err := decode(xsiType, content); (err == nil) != want {
					t.Errorf("%s %q in %s: %v, accepted should be %v", name, literal, xsiType, err, want)
				}
			}
			// The type may also be in the ValueTypeQualifier alone.
			var iv ItemValue
			_ = Decode([]byte(`<Items xmlns:xsi="`+XSINamespace+`" xmlns:xsd="`+xmlda.XSDNamespace+
				`" ValueTypeQualifier="xsd:`+name+`"><Value xmlns="`+xmlda.Namespace+`">`+literal+`</Value></Items>`), &iv)
			if (iv.DecodeErr == nil) != want || (iv.Value != nil) != want {
				t.Errorf("%s %q by its qualifier: %v, accepted should be %v", name, literal, iv.DecodeErr, want)
			}
			if err == nil {
				if err := v.CheckEncodable(); err != nil {
					t.Errorf("%s %q: %v", name, literal, err)
				}
			}
		}
		for _, literal := range slices.Concat(rows.Valid, rows.Tolerated) {
			try(literal, true)
		}
		for _, literal := range slices.Concat(rows.Invalid, rows.Unsupported) {
			try(literal, false)
		}
	}
}

// TestToleratedLiterals: they become the value that they are another spelling
// of, and are sent as its literal. That is about what a client sends: a string
// of the backend converts to another type only if it is a literal of it.
func TestToleratedLiterals(t *testing.T) {
	table := readLiterals(t)
	for _, st := range []xmlda.ScalarType{xmlda.TypeBoolean, xmlda.TypeFloat, xmlda.TypeDouble} {
		rows := table[string(st)].Tolerated
		if len(rows) < 6 {
			t.Errorf("%s has no tolerated literals", st)
		}
		for _, form := range rows {
			var want string
			switch text := strings.ToLower(strings.TrimSpace(form)); {
			case st == xmlda.TypeBoolean:
				want = text
			case text == "nan":
				want = "NaN"
			case text[0] == '-':
				want = "-INF"
			default:
				want = "INF"
			}
			v := decoded(t, "xsd:"+string(st), form)
			if out := encodeInResponse(t, v); !strings.Contains(out, ">"+want+"<") {
				t.Errorf("%s %q is sent as %s, want %s", st, form, out, want)
			}
			if _, err := xmlda.NewString(form).ConvertTo(st); err == nil {
				t.Errorf("the string %q was converted to %s", form, st)
			}
		}
	}
	for st, rows := range table {
		if _, ok := toleratedLiterals[xmlda.ScalarType(st)]; ok != (len(rows.Tolerated) > 0) {
			t.Errorf("%s: the table and toleratedLiterals do not agree whether anything is tolerated", st)
		}
	}
}

// TestTimestampIsALiteral: the backend gets it like the value.
func TestTimestampIsALiteral(t *testing.T) {
	rows := readLiterals(t)["dateTime"]
	try := func(literal string, want bool) {
		if strings.ContainsAny(literal, "<") || strings.TrimSpace(literal) == "" {
			return // no attribute, or a blank one, which is a missing one
		}
		var iv ItemValue
		err := Decode([]byte(`<Items Timestamp="`+literal+`"/>`), &iv)
		if err != nil || (iv.Timestamp != nil) != want || (iv.DecodeErr == nil) != want {
			t.Errorf("%q: %v, %v, accepted should be %v", literal, iv.Timestamp, iv.DecodeErr, want)
		}
	}
	for _, literal := range rows.Valid {
		try(literal, true)
	}
	for _, literal := range slices.Concat(rows.Invalid, rows.Unsupported) {
		try(literal, false)
	}
}

// TestNilIsABoolean: something that is no boolean must not decide whether there
// is a value.
func TestNilIsABoolean(t *testing.T) {
	for raw, want := range map[string]string{"true": "nil", "1": "nil", " true ": "nil", "false": "value", "0": "value", "": "value",
		"TRUE": "nil", "False": "value", "T": "error", "yes": "error", "2": "error", "\u00a0true": "error"} {
		for name, tag := range map[string]string{"value": `<Value xsi:type="xsd:int"%s/>`, "string": `<Value xsi:type="opc:ArrayOfString"><opc:string%s/></Value>`} {
			if name == "value" && want == "value" {
				tag = `<Value xsi:type="xsd:int"%s>5</Value>`
			}
			doc := strings.Replace(fmt.Sprintf(tag, ` xsi:nil="`+raw+`"`), "<Value", `<Value xmlns:xsi="`+XSINamespace+
				`" xmlns:xsd="`+xmlda.XSDNamespace+`" xmlns:opc="`+xmlda.Namespace+`"`, 1)
			var v xmlda.Value
			err := Decode([]byte(doc), into(&v))
			got := "value"
			array, _ := v.Array()
			elems, _ := array.NullableStrings()
			if err != nil {
				got = "error"
			} else if v.IsNil() || len(elems) == 1 && elems[0] == nil {
				got = "nil"
			}
			if got != want {
				t.Errorf("%s with xsi:nil=%q: %s (%v), want %s", name, raw, got, err, want)
			}
		}
	}
}
