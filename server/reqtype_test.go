package server

import (
	"math"
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// reqTypeOutcome is what one item of a Read or a Subscribe came back as.
type reqTypeOutcome struct {
	typeName xmlda.QName
	resultID xmlda.ErrorCode
}

// requestWithReqType asks for item "x" in both operations that take a
// ReqType. The elements are prefixed and the request declares no default
// namespace, which is where an unprefixed QName has nothing to resolve to.
func requestWithReqType(t *testing.T, h *Handler, listAttr, itemAttr string) map[string]reqTypeOutcome {
	t.Helper()
	open := func(op string) string {
		return `<d:` + op + ` xmlns:d="` + xmlda.Namespace + `" xmlns:xsd="` + xmlda.XSDNamespace + `" xmlns:v="urn:v"` +
			map[string]string{"Subscribe": ` ReturnValuesOnReply="true"`}[op] + `>`
	}
	list := `<d:ItemList ` + listAttr + `><d:Items ItemName="x" ` + itemAttr + `/></d:ItemList>`
	outcome := func(iv xmlda.ItemValue) reqTypeOutcome {
		out := reqTypeOutcome{resultID: iv.ResultID}
		if iv.Value != nil {
			out.typeName = iv.Value.TypeName()
		}
		return out
	}
	read := decodeResponse[xmlda.ReadResponse](t, postSOAP(t, h,
		soapEnvelopeOpen+open("Read")+list+`</d:Read>`+soapEnvelopeClose))
	sub := decodeResponse[xmlda.SubscribeResponse](t, postSOAP(t, h,
		soapEnvelopeOpen+open("Subscribe")+list+`</d:Subscribe>`+soapEnvelopeClose))
	if len(read.RItemList.Items) != 1 || len(sub.RItemList.Items) != 1 {
		t.Fatalf("got %d and %d items, want one each", len(read.RItemList.Items), len(sub.RItemList.Items))
	}
	return map[string]reqTypeOutcome{
		"Read":      outcome(read.RItemList.Items[0]),
		"Subscribe": outcome(sub.RItemList.Items[0].ItemValue),
	}
}

// TestReqType_BlankMeansCanonical pins §3.1.3 p.29: "A Blank or missing or
// 'anyType' ReqType will indicate to the server to use the canonical data
// type." Blank and missing differ in one respect. §3.1.1 p.27 lets only
// "omitted lower level attributes" inherit, so a blank one on the item
// overrides the list — as §3.1.2 spells out for ItemPath="".
func TestReqType_BlankMeansCanonical(t *testing.T) {
	be, _, reader := newMinimalBackend()
	reader.Set(backend.ItemRef{ItemName: "x"}, xmlda.NewInt32(1))
	h := newTestHandler(t, be, Config{}, clock.Real{})

	canonical, double := xmlda.QName{Space: xmlda.XSDNamespace, Local: "int"}, xmlda.QName{Space: xmlda.XSDNamespace, Local: "double"}
	for _, tc := range []struct {
		list, item string
		want       xmlda.QName
	}{
		{``, `ReqType=""`, canonical},
		{``, `ReqType="  "`, canonical},
		{`ReqType=""`, ``, canonical},
		{`ReqType="xsd:double"`, ``, double},
		{`ReqType="xsd:double"`, `ReqType=""`, canonical},
		{`ReqType="xsd:double"`, `ReqType="xsd:anyType"`, canonical},
		{`ReqType=""`, `ReqType="xsd:double"`, double},
	} {
		for op, got := range requestWithReqType(t, h, tc.list, tc.item) {
			if !got.resultID.IsZero() || got.typeName != tc.want {
				t.Errorf("%s, list %q, item %q: got type %v, ResultID %v; want type %v",
					op, tc.list, tc.item, got.typeName, got.resultID, tc.want)
			}
		}
	}
}

// TestReqType_ItemsOwnType pins that asking for the type an item already
// has succeeds whatever that type is: nothing has to be converted.
func TestReqType_ItemsOwnType(t *testing.T) {
	var vendor struct {
		Value xmlda.Value `xml:"Value"`
	}
	if err := xmlda.Decode([]byte(`<W xmlns:xsi="`+xmlda.XSINamespace+`"><Value xmlns:v="urn:v" xsi:type="v:T"><a/></Value></W>`), &vendor); err != nil {
		t.Fatal(err)
	}
	for reqType, v := range map[string]xmlda.Value{
		"d:ArrayOfInt":     xmlda.NewArrayValue(xmlda.NewInt32Array([]int32{1, 2})),
		"d:ArrayOfString":  xmlda.NewArrayValue(xmlda.NewStringArray([]string{"a"})),
		"d:ArrayOfAnyType": xmlda.NewArrayValue(xmlda.NewAnyArray([]xmlda.Value{xmlda.NewInt32(1)})),
		"d:OPCQuality":     xmlda.NewQualityValue(xmlda.NewGoodQuality()),
		"v:T":              vendor.Value,
		"xsd:string":       xmlda.NewString("s"),
		"xsd:dateTime":     xmlda.NewDateTime(testEpoch),
	} {
		be, _, reader := newMinimalBackend()
		reader.Set(backend.ItemRef{ItemName: "x"}, v)
		h := newTestHandler(t, be, Config{}, clock.Real{})
		for op, got := range requestWithReqType(t, h, "", `ReqType="`+reqType+`"`) {
			if !got.resultID.IsZero() || got.typeName != v.TypeName() {
				t.Errorf("%s with ReqType=%q: got type %v, ResultID %v", op, reqType, got.typeName, got.resultID)
			}
		}
		// The same local name in another namespace is another type.
		wrong := map[bool]string{true: "xsd:T", false: "v:" + reqType[strings.Index(reqType, ":")+1:]}[reqType == "v:T"]
		for op, got := range requestWithReqType(t, h, "", `ReqType="`+wrong+`"`) {
			if got.resultID != xmlda.ErrBadType {
				t.Errorf("%s with ReqType=%q on a %s: ResultID %v, want E_BADTYPE", op, wrong, reqType, got.resultID)
			}
		}
	}
}

// TestReqType_OutOfRange pins the difference between the two codes §3.3.2
// p. 50 lists for a Read: E_RANGE if the types convert but this value does
// not fit ("The value was out of range", §3.1.9 p. 38), E_BADTYPE if the
// types do not convert at all.
func TestReqType_OutOfRange(t *testing.T) {
	for _, tc := range []struct {
		value   xmlda.Value
		reqType string
		want    xmlda.ErrorCode
	}{
		{xmlda.NewInt32(300), "xsd:byte", xmlda.ErrRange},
		{xmlda.NewInt32(-1), "xsd:unsignedInt", xmlda.ErrRange},
		{xmlda.NewFloat64(1e300), "xsd:float", xmlda.ErrRange},
		{xmlda.NewFloat64(math.NaN()), "xsd:int", xmlda.ErrRange},
		{xmlda.NewDecimalValue("9223372036854775808"), "xsd:long", xmlda.ErrRange},
		{xmlda.NewInt32(1), "xsd:string", xmlda.ErrBadType},
		{xmlda.NewString("300"), "xsd:byte", xmlda.ErrBadType},
		{xmlda.NewArrayValue(xmlda.NewInt32Array([]int32{300})), "xsd:byte", xmlda.ErrBadType},
	} {
		be, _, reader := newMinimalBackend()
		reader.Set(backend.ItemRef{ItemName: "x"}, tc.value)
		h := newTestHandler(t, be, Config{}, clock.Real{})
		for op, got := range requestWithReqType(t, h, "", `ReqType="`+tc.reqType+`"`) {
			if got.resultID != tc.want || !got.typeName.IsZero() {
				t.Errorf("%s of a %s as %s: ResultID %v, value of type %v; want %v and no value",
					op, tc.value.TypeName(), tc.reqType, got.resultID, got.typeName, tc.want)
			}
		}
	}
}

// TestWrite_LiteralOutOfRange is the same distinction for a Write, whose
// codes are listed on p. 55.
func TestWrite_LiteralOutOfRange(t *testing.T) {
	be, _, reader := newRWBackend(t)
	reader.Set(backend.ItemRef{ItemName: "x"}, xmlda.NewInt32(1))
	h := newTestHandler(t, be, Config{}, clock.Real{})
	for _, tc := range []struct {
		xsiType, literal string
		want             xmlda.ErrorCode
	}{
		{"byte", "300", xmlda.ErrRange},
		{"unsignedLong", "18446744073709551616", xmlda.ErrRange},
		{"byte", "three", xmlda.ErrBadType},
		{"unsignedInt", "-1", xmlda.ErrRange},
		{"unsignedInt", "-x", xmlda.ErrBadType},
	} {
		got := decodeResponse[xmlda.WriteResponse](t, postSOAP(t, h, writeRequestBody("x", tc.xsiType, tc.literal, false)))
		if id := got.RItemList.Items[0].ResultID; id != tc.want {
			t.Errorf("writing %q as %s: ResultID %v, want %v", tc.literal, tc.xsiType, id, tc.want)
		}
	}
}

// TestReqType_DecimalToIntegerIsExact pins that a decimal beyond 2^53 does
// not take the way through float64, which cannot represent it.
func TestReqType_DecimalToIntegerIsExact(t *testing.T) {
	for _, tc := range []struct {
		decimal, target string
		want            xmlda.Value
	}{
		{"9007199254740993", "long", xmlda.NewInt64(9007199254740993)},
		{"-9007199254740993.75", "long", xmlda.NewInt64(-9007199254740993)},
		{"+9223372036854775807", "long", xmlda.NewInt64(math.MaxInt64)},
		{"-9223372036854775808", "long", xmlda.NewInt64(math.MinInt64)},
		{"18446744073709551615.", "unsignedLong", xmlda.NewUint64(math.MaxUint64)},
		{"0009007199254740993", "unsignedLong", xmlda.NewUint64(9007199254740993)},
		{"2.7", "int", xmlda.NewInt32(2)},
		{".5", "byte", xmlda.NewInt8(0)},
	} {
		got, ok := coerceToReqType(xmlda.NewDecimalValue(xmlda.Decimal(tc.decimal)), reqTypeOf(tc.target))
		if !ok || !got.Equal(tc.want) {
			t.Errorf("%s as %s: got %+v, %v; want %+v", tc.decimal, tc.target, got, ok, tc.want)
		}
	}
	for _, tc := range [][2]string{
		{"9223372036854775808", "long"}, {"-9223372036854775809", "long"}, {"18446744073709551616", "unsignedLong"},
		{"9007199254740993", "int"}, {"-9007199254740993", "unsignedLong"},
	} {
		if got, ok := coerceToReqType(xmlda.NewDecimalValue(xmlda.Decimal(tc[0])), reqTypeOf(tc[1])); ok {
			t.Errorf("%s as %s: got %+v, want a failure", tc[0], tc[1], got)
		}
	}
}

// TestUnqualifiedQNameValue_StaysInItsNamespace pins that a QName without
// a namespace can be sent. Saying so takes xmlns="", which must not move
// the <Value> element itself out of the response's namespace.
func TestUnqualifiedQNameValue_StaysInItsNamespace(t *testing.T) {
	be, _, reader := newMinimalBackend()
	bare := xmlda.NewQNameValue(xmlda.QName{Local: "foo"})
	reader.Set(backend.ItemRef{ItemName: "scalar"}, bare)
	reader.Set(backend.ItemRef{ItemName: "array"}, xmlda.NewArrayValue(xmlda.NewAnyArray([]xmlda.Value{bare})))
	h := newTestHandler(t, be, Config{}, clock.Real{})
	raw := readBody(t, postSOAP(t, h, readRequestBody([]string{"scalar", "array"})))
	checkWellFormed(t, []byte(raw))
	got := decodeResponseFrom[xmlda.ReadResponse](t, raw)
	if v := got.RItemList.Items[0].Value; v == nil || !v.Equal(bare) {
		t.Errorf("the QName came back as %+v:\n%s", v, raw)
	}
}
