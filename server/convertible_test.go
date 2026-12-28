package server

import (
	"math"
	"testing"
	"time"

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
		xmlda.NewBool(true), xmlda.NewDuration("PT1S"), xmlda.NewDate(time.Unix(0, 0)), xmlda.NewArrayValue(xmlda.NewInt32Array([]int32{1})),
		xmlda.NewBytes([]byte{1}), xmlda.NewDateTime(time.Unix(0, 0)), xmlda.NewTime(time.Unix(0, 0)),
		xmlda.NewQNameValue(xmlda.QName{Space: "urn:v", Local: "a"}), decodedValue(t, "xsd:token", "1"), decodedValue(t, "v:int", "1"),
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
		"float", "double", "decimal", "string", "boolean", "dateTime", "date", "time", "duration", "base64Binary", "QName", "token", "anyType"} {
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
	// What a string converts to depends on what it says, and the next one
	// may say something else. A null says nothing about its type either.
	null := func(local string) xmlda.Value {
		return xmlda.NewNil(xmlda.QName{Space: xmlda.XSDNamespace, Local: local})
	}
	for _, tc := range []struct {
		value   xmlda.Value
		reqType string
		want    bool
	}{
		{xmlda.NewString("offline"), "int", true}, {xmlda.NewString("offline"), "boolean", true},
		{xmlda.NewString("1"), "dateTime", true}, {xmlda.NewString("1"), "date", true}, {xmlda.NewString("1"), "time", true},
		{xmlda.NewString("1"), "duration", true}, {xmlda.NewString("1"), "base64Binary", false}, {xmlda.NewString("1"), "nosuch", false},
		{null("double"), "int", true}, {null("double"), "date", false}, {null("date"), "string", true}, {null("date"), "int", false},
	} {
		if got := convertible(tc.value, reqTypeOf(tc.reqType)); got != tc.want {
			t.Errorf("%v %v as %v: convertible = %v, want %v", tc.value.TypeName(), tc.value, tc.reqType, got, tc.want)
		}
	}
}
