package xmlda

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// readLiterals returns testdata/literals.json: for each type that is passed
// through, contents of an element of that type, as they are in the document,
// that XML Schema allows and that it does not. Package internal/schemacheck
// compares the same table with what xmllint says.
func readLiterals(t *testing.T) map[string]struct{ Valid, Invalid []string } {
	t.Helper()
	data, err := os.ReadFile("../testdata/literals.json")
	if err != nil {
		t.Fatal(err)
	}
	var table map[string]struct{ Valid, Invalid []string }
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
