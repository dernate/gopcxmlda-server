package server

import (
	"math"
	"testing"

	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestConvertible_AgreesWithCoercion: Subscribe rejects an item for its
// ReqType if, and only if, a value of the item's type can never be
// converted. That is what coerceToReqType and coercionError call E_BADTYPE
// for the present value; E_RANGE is about this one value only.
func TestConvertible_AgreesWithCoercion(t *testing.T) {
	values := []xmlda.Value{
		xmlda.NewInt32(0), xmlda.NewInt32(math.MinInt32), xmlda.NewUint64(math.MaxUint64), xmlda.NewInt8(-1),
		xmlda.NewFloat32(-1.5), xmlda.NewFloat64(1e300), xmlda.NewFloat64(math.NaN()), xmlda.NewFloat64(math.Inf(1)),
		xmlda.NewString("1"), xmlda.NewBool(true),
	}
	for _, text := range []string{"0.5", "123456789012345678901234567890"} {
		d, err := xmlda.NewDecimal(text)
		if err != nil {
			t.Fatal(err)
		}
		values = append(values, xmlda.NewDecimalValue(d))
	}
	reqTypes := []xmlda.QName{{}, {Space: "urn:v", Local: "int"}, {Space: xmlda.Namespace, Local: "ArrayOfInt"}, {Space: xmlda.XSDNamespace, Local: "nosuch"}}
	for _, local := range []string{"byte", "unsignedByte", "short", "unsignedShort", "int", "unsignedInt", "long", "unsignedLong",
		"float", "double", "decimal", "string", "boolean", "dateTime", "anyType"} {
		reqTypes = append(reqTypes, xmlda.QName{Space: xmlda.XSDNamespace, Local: local})
	}
	for _, v := range values {
		for _, reqType := range reqTypes {
			_, ok := coerceToReqType(v, &reqType)
			want := ok || coercionError(v, reqType) == xmlda.ErrRange
			if got := convertible(v, &reqType); got != want {
				t.Errorf("%v %v as %v: convertible = %v, but the conversion says %v (%v)", v.Type(), v, reqType, got, ok, coercionError(v, reqType))
			}
		}
	}
}
