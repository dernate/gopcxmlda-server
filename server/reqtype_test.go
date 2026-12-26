package server

import (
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
