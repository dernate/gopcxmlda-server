package xmlda_test

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/dernate/gopcxmlda-server/xmlda"
)

// FuzzConvertLiteral: a string from a client can be converted to each type or
// is refused; what comes out converts to text which converts to it again.
func FuzzConvertLiteral(f *testing.F) {
	raw, err := os.ReadFile("../testdata/literals.json")
	if err != nil {
		f.Fatal(err)
	}
	var byType map[string]struct{ Valid, Invalid []string }
	if err := json.Unmarshal(raw, &byType); err != nil {
		f.Fatal(err)
	}
	for _, l := range byType {
		for _, s := range append(l.Valid, l.Invalid...) {
			f.Add(s)
		}
	}
	types := []xmlda.ScalarType{
		xmlda.TypeString, xmlda.TypeBoolean, xmlda.TypeFloat, xmlda.TypeDouble, xmlda.TypeDecimal,
		xmlda.TypeLong, xmlda.TypeInt, xmlda.TypeShort, xmlda.TypeByte,
		xmlda.TypeUnsignedLong, xmlda.TypeUnsignedInt, xmlda.TypeUnsignedShort, xmlda.TypeUnsignedByte,
		xmlda.TypeBase64Binary, xmlda.TypeDateTime, xmlda.TypeTime, xmlda.TypeDate, xmlda.TypeDuration, xmlda.TypeQName,
	}
	f.Fuzz(func(t *testing.T, s string) {
		for _, typ := range types {
			v, err := xmlda.NewString(s).ConvertTo(typ)
			if err != nil {
				continue
			}
			text, err := v.ConvertTo(xmlda.TypeString)
			if err != nil {
				t.Fatalf("%q as %s is %v, which has no text: %v", s, typ, v, err)
			}
			again, err := text.ConvertTo(typ)
			if err != nil {
				t.Fatalf("%q as %s: its text %v is refused: %v", s, typ, text, err)
			}
			words, err := text.StringValue()
			if err != nil {
				t.Fatalf("%q as %s: the text of %v: %v", s, typ, v, err)
			}
			// Whatever the text says, it says again.
			if retext, err := again.ConvertTo(xmlda.TypeString); err != nil || !retext.Equal(text) {
				t.Fatalf("%q as %s: written %q, read and written again %v, %v", s, typ, words, retext, err)
			}
			// The value is the same, too, but for NaN, which is unequal to
			// itself, and for a time, which is written with milliseconds.
			if words != "NaN" && typ != xmlda.TypeDateTime && typ != xmlda.TypeTime && typ != xmlda.TypeDate && !again.Equal(v) {
				t.Fatalf("%q as %s: %v became %v, though both are written %q", s, typ, v, again, words)
			}
		}
	})
}
