package xmlda

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
)

// literals are contents of an element of some type, as they are in the
// document: those that XML Schema allows and those that it does not. Tolerated
// are among the latter, but are accepted (toleratedLiterals); Unsupported are
// among the former, but beyond the range of the Go type.
type literals struct{ Valid, Invalid, Tolerated, Unsupported []string }

// readLiterals returns testdata/literals.json, which has them for each type of
// XML Schema that a value can have. Package internal/schemacheck compares the
// same table with what xmllint says.
func readLiterals(t *testing.T) map[string]literals {
	t.Helper()
	data, err := os.ReadFile("../testdata/literals.json")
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
	for name := range otherBuiltInTypes {
		if rows := table[name]; name != "anyType" && min(len(rows.Valid), len(rows.Invalid)) < 6 {
			t.Errorf("%s needs at least 6 valid and 6 invalid literals", name)
		}
	}
	const ns = `xmlns="` + Namespace + `" xmlns:p="` + Namespace + `" xmlns:xsd="` + XSDNamespace + `" xmlns:xsi="` + XSINamespace + `"`
	for name, rows := range table {
		if _, ok := understoodTypes[ScalarType(name)]; ok {
			continue // see TestLiteralsOfUnderstoodTypes
		}
		t.Run(name, func(t *testing.T) {
			if _, ok := otherBuiltInTypes[name]; !ok {
				t.Error("is not passed through")
			}
			try := func(literal string, want bool) {
				var v, a Value
				err := Decode([]byte(`<Value `+ns+` xsi:type="xsd:`+name+`">`+literal+`</Value>`), &v)
				if (err == nil) != want {
					t.Errorf("%q: %v, valid should be %v", literal, err, want)
				}
				arrayErr := Decode([]byte(`<Value `+ns+` xsi:type="p:ArrayOfAnyType"><anyType xsi:type="xsd:`+name+`">`+
					literal+`</anyType></Value>`), &a)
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
	for _, st := range scalarTypesByQName {
		rows, name := table[string(st)], string(st)
		if min(len(rows.Valid), len(rows.Invalid)) < 6 {
			t.Errorf("%s needs at least 6 valid and 6 invalid literals", name)
		}
		if _, ok := understoodTypes[st]; !ok {
			t.Errorf("%s has no check for its literals", name)
		}
		if len(rows.Tolerated) == 0 && len(toleratedLiterals[st]) > 0 {
			t.Errorf("%s has tolerated literals that the table does not have", name)
		}
		decode := func(xsiType, content string) (v Value, err error) {
			err = Decode(fmt.Appendf(nil, valueTag, xsiType, content), &v)
			return v, err
		}
		try := func(literal string, want bool) {
			v, err := decode("xsd:"+name, literal)
			if (err == nil) != want {
				t.Errorf("%s %q: %v, accepted should be %v", name, literal, err, want)
			}
			forms := map[string]string{"opc:ArrayOfAnyType": `<opc:anyType xsi:type="xsd:` + name + `">` + literal + `</opc:anyType>`}
			array := QName{Namespace, "ArrayOf" + strings.ToUpper(name[:1]) + name[1:]}
			if _, ok := arrayElemTypesByQName[array]; ok {
				forms["opc:"+array.Local] = "<opc:" + name + ">" + literal + "</opc:" + name + ">"
			}
			for xsiType, content := range forms {
				if _, err := decode(xsiType, content); (err == nil) != want {
					t.Errorf("%s %q in %s: %v, accepted should be %v", name, literal, xsiType, err, want)
				}
			}
			// The type may also be in the ValueTypeQualifier alone.
			var iv ItemValue
			_ = Decode([]byte(`<Items xmlns:xsi="`+XSINamespace+`" xmlns:xsd="`+XSDNamespace+
				`" ValueTypeQualifier="xsd:`+name+`"><Value xmlns="`+Namespace+`">`+literal+`</Value></Items>`), &iv)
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

// TestToleratedLiterals: they are taken for what they stand for, and only as a
// value from a client: a string of a backend converts to another type only if
// it is a literal of it.
func TestToleratedLiterals(t *testing.T) {
	for st, forms := range toleratedLiterals {
		for form, literal := range forms {
			got, want := decoded(t, "xsd:"+string(st), form), decoded(t, "xsd:"+string(st), literal)
			if fmt.Sprint(got.scalar) != fmt.Sprint(want.scalar) { // NaN is not equal to itself
				t.Errorf("%s %s is %v, want %v", st, form, got, want)
			}
			if understoodTypes[st](form) || !understoodTypes[st](literal) {
				t.Errorf("%s %s need not be tolerated, or %s is no literal", st, form, literal)
			}
			if _, err := NewString(form).ConvertTo(st); err == nil {
				t.Errorf("the string %s was converted to %s", form, st)
			}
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
		"TRUE": "error", "yes": "error", "2": "error", "\u00a0true": "error"} {
		for name, tag := range map[string]string{"value": `<Value xsi:type="xsd:int"%s/>`, "string": `<Value xsi:type="opc:ArrayOfString"><opc:string%s/></Value>`} {
			if name == "value" && want == "value" {
				tag = `<Value xsi:type="xsd:int"%s>5</Value>`
			}
			doc := strings.Replace(fmt.Sprintf(tag, ` xsi:nil="`+raw+`"`), "<Value", `<Value xmlns:xsi="`+XSINamespace+
				`" xmlns:xsd="`+XSDNamespace+`" xmlns:opc="`+Namespace+`"`, 1)
			var v Value
			err := Decode([]byte(doc), &v)
			got := "value"
			if elems, _ := v.array.data.([]*string); err != nil {
				got = "error"
			} else if v.isNil || len(elems) == 1 && elems[0] == nil {
				got = "nil"
			}
			if got != want {
				t.Errorf("%s with xsi:nil=%q: %s (%v), want %s", name, raw, got, err, want)
			}
		}
	}
}
