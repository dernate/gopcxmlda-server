package wire

import (
	"encoding/xml"
	"errors"
	"strings"
	"testing"
)

// A request with a markup declaration is refused as a whole, before any value
// of it is decoded (errMarkupDeclaration). The decoding of a value refuses one
// all the same, as a second line of defence: encoding/xml accepts it anywhere,
// and it must not be left out of a value unnoticed.
func TestValueDecoding_RefusesADirective(t *testing.T) {
	t.Run("textContent", func(t *testing.T) {
		d := xml.NewDecoder(strings.NewReader("<v>1<!x>2</v>"))
		if _, err := d.Token(); err != nil {
			t.Fatal(err)
		}
		if _, err := textContent(d); !errors.Is(err, errDirective) {
			t.Errorf("error %v, want errDirective", err)
		}
	})
	t.Run("textInArray", func(t *testing.T) {
		if err := textInArray(xml.Directive("x")); !errors.Is(err, errDirective) {
			t.Errorf("error %v, want errDirective", err)
		}
	})
}
