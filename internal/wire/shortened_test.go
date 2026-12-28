package wire

import (
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestRefusedLiterals_AreQuotedShortened: the text of an error goes back to the
// client or into the log, and neither needs all of a literal that can have
// megabytes.
func TestRefusedLiterals_AreQuotedShortened(t *testing.T) {
	const size, most = 20_000, 2_000
	nines, xs := strings.Repeat("9", size), strings.Repeat("x", size)
	check := func(name string, err error) {
		t.Helper()
		if err == nil {
			t.Errorf("%s: accepted", name)
			return
		}
		if n, c := len(err.Error()), len(ClientErrorText(err)); n > most || c > most {
			t.Errorf("%s: the error has %d bytes, and what the client gets %d", name, n, c)
		}
	}
	write := func(content string) string {
		return `<Write NS><ItemList><Items ` + content + `</Items></ItemList></Write>`
	}
	for _, typ := range []xmlda.ScalarType{xmlda.TypeBoolean, xmlda.TypeFloat, xmlda.TypeDouble, xmlda.TypeDecimal, xmlda.TypeLong, xmlda.TypeInt,
		xmlda.TypeShort, xmlda.TypeByte, xmlda.TypeUnsignedLong, xmlda.TypeUnsignedInt, xmlda.TypeUnsignedShort, xmlda.TypeUnsignedByte,
		xmlda.TypeBase64Binary, xmlda.TypeDateTime, xmlda.TypeTime, xmlda.TypeDate, xmlda.TypeDuration, xmlda.TypeQName} {
		literals := []string{xs, "%" + xs}
		switch typ {
		case xmlda.TypeDecimal, xmlda.TypeQName, xmlda.TypeBase64Binary:
			literals = literals[1:]
		case xmlda.TypeDuration, xmlda.TypeTime, xmlda.TypeBoolean:
		case xmlda.TypeDateTime:
			literals = append(literals, nines+"-01-01T00:00:00Z")
		case xmlda.TypeDate:
			literals = append(literals, nines+"-01-01")
		default:
			literals = append(literals, nines, "-"+nines)
		}
		for _, literal := range literals {
			_, err := decodeAttr(t, write(`><Value xsi:type="xsd:`+string(typ)+`">`+literal+`</Value>`), "", true)
			check(string(typ)+" "+literal[:1], err)
			_, err = decodeAttr(t, write(`><Value xsi:type="ArrayOfAnyType"><anyType xsi:type="xsd:`+string(typ)+`">`+literal+`</anyType></Value>`), "", true)
			check("element of type "+string(typ)+" "+literal[:1], err)
		}
	}
	_, err := decodeAttr(t, write(`ValueTypeQualifier="xsd:duration"><Value xsi:type="xsd:string">`+xs+`</Value>`), "", true)
	check("qualified duration", err)
	for _, place := range attrPlaces {
		for _, attr := range strings.Fields(place.booleans + " " + place.times + " " + place.ints + " " + place.others) {
			for _, literal := range []string{xs + ":", "%" + xs, nines, nines + "-01-01T00:00:00Z"} {
				if attr == "BrowseFilter" {
					continue
				}
				if _, err := decodeAttr(t, place.doc, attr+`="`+literal+`"`, place.item); err != nil || !strings.HasPrefix(literal, "9") {
					check(attr+" "+literal[:1], err)
				}
			}
		}
	}
}

// TestDecimalErrors_AreQuotedShortened is about the two of package xmlda.
func TestDecimalErrors_AreQuotedShortened(t *testing.T) {
	long := strings.Repeat("9", 100_000)
	if _, err := xmlda.NewDecimal(long + "x"); err == nil || len(err.Error()) > 1000 {
		t.Errorf("NewDecimal: %.100v", err)
	}
	_, err := xmlda.Decimal(long).Float64()
	var num *strconv.NumError
	if !errors.Is(err, strconv.ErrRange) || !errors.As(err, &num) || len(err.Error()) > 1000 {
		t.Errorf("Float64: an error of %d bytes, %v; want a *strconv.NumError with ErrRange", len(err.Error()), errors.Is(err, strconv.ErrRange))
	}
	if _, err := xmlda.Decimal("x").Float64(); err == nil || err.Error() != `xmlda: Decimal "x": strconv.ParseFloat: parsing "x": invalid syntax` {
		t.Errorf("a short one is quoted as ever: %v", err)
	}
}
