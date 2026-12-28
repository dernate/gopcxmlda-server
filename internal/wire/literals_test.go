package wire

import (
	"errors"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestLiterals_ValidOnesAreAccepted: literals that are valid according to
// XML Schema Part 2 but were rejected.
func TestLiterals_ValidOnesAreAccepted(t *testing.T) {
	midnight := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		typ, literal string
		want         xmlda.Value
	}{
		{"unsignedByte", "+5", xmlda.NewUint8(5)},
		{"unsignedInt", "-0", xmlda.NewUint32(0)},
		{"unsignedLong", "+18446744073709551615", xmlda.NewUint64(18446744073709551615)},
		{"time", "24:00:00Z", xmlda.NewTime(midnight)},
		{"time", "24:00:00.0", xmlda.NewTime(midnight.In(xmlda.NoTimezone))},
	} {
		got, err := decodeLiteral(tc.typ, tc.literal)
		if err != nil || !got.Equal(tc.want) {
			t.Errorf("%s %q: %v, %v; want %v", tc.typ, tc.literal, got, err, tc.want)
		}
	}
	for _, tc := range []struct{ typ, literal string }{
		{"unsignedInt", "++5"}, {"unsignedInt", "+-5"}, {"unsignedInt", "+"},
		{"time", "24:00:01"}, {"time", "24:30:00Z"}, {"time", "T10:00:00"},
	} {
		var item *ItemDecodeError
		if got, err := decodeLiteral(tc.typ, tc.literal); !errors.As(err, &item) || item.Code != xmlda.ErrBadType {
			t.Errorf("%s %q: %v, %v; want E_BADTYPE", tc.typ, tc.literal, got, err)
		}
	}
}

// decodeLiteral decodes literal as the value of an item.
func decodeLiteral(typ, literal string) (xmlda.Value, error) {
	var iv ItemValue
	err := decodeFragment([]byte(`<Items xmlns:xsd="`+xmlda.XSDNamespace+`" xmlns:xsi="`+XSINamespace+`"><Value xsi:type="xsd:`+
		typ+`">`+literal+`</Value></Items>`), &iv)
	if err != nil || iv.DecodeErr != nil {
		return xmlda.Value{}, errors.Join(err, iv.DecodeErr)
	}
	return *iv.Value, nil
}
