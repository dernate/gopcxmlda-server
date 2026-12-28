package wire

import (
	"reflect"
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/xmlda"
)

// attrPlaces are the elements of requests with their attributes that are no
// strings, by type. What is at @ is the attribute.
var attrPlaces = []struct {
	doc                           string
	item                          bool // the item is refused, and not the request
	booleans, times, ints, others string
}{
	{doc: `<Read NS><Options @/></Read>`, booleans: "ReturnErrorText ReturnDiagnosticInfo ReturnItemTime ReturnItemPath ReturnItemName", times: "RequestDeadline"},
	{doc: `<Read NS><ItemList @><Items ItemName="A"/></ItemList></Read>`, ints: "MaxAge", others: "ReqType"},
	{doc: `<Read NS><ItemList><Items ItemName="A" @/></ItemList></Read>`, item: true, ints: "MaxAge", others: "ReqType"},
	{doc: `<Write NS @/>`, booleans: "ReturnValuesOnReply"},
	{doc: `<Write NS><ItemList><Items @><Value xsi:type="xsd:string">P1D</Value></Items></ItemList></Write>`, item: true, times: "Timestamp", others: "ResultID ValueTypeQualifier"},
	{doc: `<Write NS><ItemList><Items><Value @>P1D</Value></Items></ItemList></Write>`, item: true, others: "xsi:type"},
	{doc: `<Write NS><ItemList><Items><Quality @/></Items></ItemList></Write>`, item: true, ints: "VendorField", others: "QualityField LimitField"},
	{doc: `<Subscribe NS @/>`, booleans: "ReturnValuesOnReply", ints: "SubscriptionPingRate"},
	{doc: `<Subscribe NS><ItemList @><Items ItemName="A"/></ItemList></Subscribe>`, booleans: "EnableBuffering", ints: "RequestedSamplingRate", others: "Deadband ReqType"},
	{doc: `<Subscribe NS><ItemList><Items ItemName="A" @/></ItemList></Subscribe>`, item: true, booleans: "EnableBuffering", ints: "RequestedSamplingRate", others: "Deadband ReqType"},
	{doc: `<SubscriptionPolledRefresh NS @/>`, booleans: "ReturnAllItems", times: "HoldTime", ints: "WaitTime"},
	{doc: `<Browse NS @/>`, booleans: "ReturnAllProperties ReturnPropertyValues ReturnErrorText", ints: "MaxElementsReturned"},
	{doc: `<GetProperties NS @/>`, booleans: "ReturnAllProperties ReturnPropertyValues ReturnErrorText"},
}

// decodeAttr decodes doc with the attribute at @, and returns the request and
// the error, be it one of the request or of its item.
func decodeAttr(t *testing.T, doc, attr string, ofItem bool) (any, error) {
	t.Helper()
	const ns = `xmlns="` + xmlda.Namespace + `" xmlns:xsi="` + XSINamespace + `" xmlns:xsd="` + xmlda.XSDNamespace + `"`
	doc = strings.Replace(strings.Replace(doc, "NS", ns, 1), "@", attr, 1)
	var req any
	switch name, _, _ := strings.Cut(doc[1:], " "); name {
	case "Read":
		req = &ReadRequest{}
	case "Write":
		req = &WriteRequest{}
	case "Subscribe":
		req = &SubscribeRequest{}
	case "SubscriptionPolledRefresh":
		req = &SubscriptionPolledRefreshRequest{}
	case "Browse":
		req = &BrowseRequest{}
	case "GetProperties":
		req = &GetPropertiesRequest{}
	}
	err := Decode([]byte(doc), req)
	if !ofItem {
		return req, err
	}
	if err != nil {
		t.Errorf("%s: the request is refused for one item: %v", doc, err)
		return req, err
	}
	switch req := req.(type) {
	case *ReadRequest:
		return req, req.ItemList.Items[0].DecodeErr
	case *WriteRequest:
		return req, req.ItemList.Items[0].DecodeErr
	case *SubscribeRequest:
		return req, req.ItemList.Items[0].DecodeErr
	}
	return req, nil
}

// TestRequestAttributes_OnlyLiterals: an attribute that is no literal of its
// type is refused, as "z" is, and not guessed at. Go's parsers take T for true
// and 10_5 for 105, and a zone of 23:59, which there is not, would shift a
// deadline by a day.
func TestRequestAttributes_OnlyLiterals(t *testing.T) {
	booleans := []string{"T", "t", "F", "f", "yes", "on", "2", "01", "tru", "\u00a0true", "true\u2003", "\u00a0", "TRÜE"}
	times := []string{"2026-01-01", "2026-01-01Z", "2026-01-01T12:00:00,5Z", "2026-01-01T1:00:00Z", "2026-01-01T12:00Z",
		"2026-01-01T12:00:00+14:01", "2026-01-01T12:00:00+23:59", "2026-01-01T12:00:00-15:00", "2026-01-01T12:00:00+12:60",
		"0000-01-01T00:00:00Z", "2026-02-29T00:00:00Z", "2026-01-01 12:00:00Z", "2026-01-01t12:00:00z", "\u00a02026-01-01T12:00:00Z", "\u00a0"}
	ints := []string{"1_0", "0x10", "1.0", "1e3", "\u00a01", "1\u2003", "\u0661", "\u00a0"}
	others := map[string][]string{
		"Deadband":           {"1_0", "0x1p-2", "1,5", "10%", "+INFINITE", "\u00a01", "\u00a0"},
		"ReqType":            {"\u00a0xsd:int", "xsd:int\u2003", "xsd: int", "xsd:in t", "xsd:", ":int", "xsd:int:int", "\u00a0"},
		"ValueTypeQualifier": {"\u00a0xsd:duration", "xsd: duration", "xsd:"},
		"ResultID":           {"\u00a0xsd:a", "xsd:a b", "xsd:"},
		"xsi:type":           {"\u00a0xsd:duration", "xsd: duration", "xsd:"},
		"QualityField":       {"\u00a0good", " good ", "GOOD"},
		"LimitField":         {"\u00a0none", " none ", "NONE"},
	}
	for _, place := range attrPlaces {
		refused := func(attrs string, literals []string) {
			t.Helper()
			for _, attr := range strings.Fields(attrs) {
				for _, literal := range append(literals, "z:z") {
					if _, err := decodeAttr(t, place.doc, attr+`="`+literal+`"`, place.item); err == nil {
						t.Errorf("%s with %s=%q is accepted", place.doc, attr, literal)
					}
				}
			}
		}
		refused(place.booleans, booleans)
		refused(place.times, times)
		refused(place.ints, ints)
		for attr := range strings.FieldsSeq(place.others) {
			refused(attr, others[attr])
		}
	}
}

// TestRequestAttributes_Accepted has the literals of XML Schema, and the
// spellings that are accepted for them (toleratedLiterals), each with the one it
// has to mean the same as.
func TestRequestAttributes_Accepted(t *testing.T) {
	booleans := map[string]string{"1": "true", " true\t": "true", "True": "true", "TRUE": "true", "tRUE": "true",
		"0": "false", "False": "false", "FALSE": "false", "&#10;false": "false"}
	times := map[string]string{" 2026-01-01T12:00:00Z ": "2026-01-01T12:00:00Z", "2026-01-01T12:00:00": "2026-01-01T12:00:00Z",
		"2026-01-01T12:00:00.000": "2026-01-01T12:00:00Z", "2026-01-01T24:00:00Z": "2026-01-02T00:00:00Z"}
	ints := map[string]string{"+5": "5", " 5 ": "5", "005": "5", "-0": "0"}
	others := map[string]map[string]string{
		"Deadband":           {" 5 ": "5", "+5.": "5", ".5E1": "5", "inf": "INF", "Infinity": "INF", "-Infinity": "-INF"},
		"ReqType":            {" xsd:int ": "xsd:int"},
		"ValueTypeQualifier": {" xsd:duration ": "xsd:duration"},
		"ResultID":           {" xsd:a ": "xsd:a"},
		"xsi:type":           {" xsd:duration ": "xsd:duration"},
	}
	for _, place := range attrPlaces {
		same := func(attrs string, literals map[string]string) {
			t.Helper()
			for _, attr := range strings.Fields(attrs) {
				for literal, canonical := range literals {
					got, err := decodeAttr(t, place.doc, attr+`="`+literal+`"`, place.item)
					want, wantErr := decodeAttr(t, place.doc, attr+`="`+canonical+`"`, place.item)
					if err != nil || wantErr != nil || !reflect.DeepEqual(got, want) {
						t.Errorf("%s with %s=%q: %+v, %v; want what %q is: %+v, %v", place.doc, attr, literal, got, err, canonical, want, wantErr)
					}
				}
			}
		}
		same(place.booleans, booleans)
		same(place.times, times)
		same(place.ints, ints)
		for attr := range strings.FieldsSeq(place.others) {
			same(attr, others[attr])
		}
	}
}

// TestBrowseFilter_IsPassedOnAsItIs: the server refuses one that does not exist
// with E_INVALIDFILTER (§3.8.2, p.74), and that includes one with blanks, which
// belong to a string.
func TestBrowseFilter_IsPassedOnAsItIs(t *testing.T) {
	for _, filter := range []string{" item", "item\u00a0", "\u00a0", "z"} {
		req, err := decodeAttr(t, `<Browse NS @/>`, `BrowseFilter="`+filter+`"`, false)
		if err != nil || string(req.(*BrowseRequest).BrowseFilter) != filter {
			t.Errorf("%q: got %+v, %v", filter, req, err)
		}
	}
}

// TestPropertyNames_OnlyLiterals: they are elements, but QNames like ReqType.
func TestPropertyNames_OnlyLiterals(t *testing.T) {
	const doc = `<GetProperties NS xmlns:v="urn:v"><PropertyNames @>NAME</PropertyNames></GetProperties>`
	for name, ok := range map[string]bool{" v:a\n": true, "a": true, " ": true, "\u00a0v:a": false, "v:a\u2003": false, "\u00a0": false, "v:a b": false} {
		if _, err := decodeAttr(t, strings.Replace(doc, "NAME", name, 1), "", false); (err == nil) != ok {
			t.Errorf("%q: %v", name, err)
		}
	}
}
