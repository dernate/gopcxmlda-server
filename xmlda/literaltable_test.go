package xmlda

import (
	"encoding/json"
	"maps"
	"os"
	"slices"
	"testing"
)

// TestLiteralTable_HasEveryType: testdata/literals.json has literals for each
// type of XML Schema that a value can have. Packages wire and
// internal/schemacheck go through what it has.
func TestLiteralTable_HasEveryType(t *testing.T) {
	data, err := os.ReadFile("../testdata/literals.json")
	if err != nil {
		t.Fatal(err)
	}
	var table map[string]struct{ Valid, Invalid []string }
	if err := json.Unmarshal(data, &table); err != nil {
		t.Fatal(err)
	}
	names := slices.Collect(maps.Keys(otherBuiltInTypes))
	for _, st := range scalarTypesByQName {
		names = append(names, string(st))
	}
	for _, name := range names {
		if rows := table[name]; name != "anyType" && min(len(rows.Valid), len(rows.Invalid)) < 6 {
			t.Errorf("%s needs at least 6 valid and 6 invalid literals", name)
		}
	}
}
