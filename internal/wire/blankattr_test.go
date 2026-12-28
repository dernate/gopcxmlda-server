package wire

import (
	"encoding/xml"
	"reflect"
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/xmlda"
)

// decodeAs decodes the operation element of a request into a new T.
func decodeAs[T any](t *testing.T, doc string) *T {
	t.Helper()
	var out T
	if err := Decode([]byte(doc), &out); err != nil {
		t.Errorf("%s: %v", doc, err)
	}
	return &out
}

// TestBlankAttributes_CountAsMissing pins §3.1.2 p.28 for every optional
// attribute of every request that is no string: "Servers and clients should
// support null parameters by intelligently ignoring them", and "by default,
// null and "" have the same meaning". A blank attribute must decode like a
// missing one, neither failing the request nor hiding a default.
func TestBlankAttributes_CountAsMissing(t *testing.T) {
	const ns = ` xmlns="` + xmlda.Namespace + `" xmlns:xsi="` + XSINamespace + `" xmlns:xsd="` + xmlda.XSDNamespace + `"`
	const params = `MaxAge Deadband RequestedSamplingRate EnableBuffering`
	const options = `ReturnErrorText ReturnDiagnosticInfo ReturnItemTime ReturnItemPath ReturnItemName RequestDeadline`
	const browseFlags = `ReturnAllProperties ReturnPropertyValues ReturnErrorText`
	for name, tc := range map[string]struct {
		attrs  string // the names of the attributes to put at @
		doc    string
		decode func(t *testing.T, doc string) any
	}{
		"options": {options, `<Read` + ns + `><Options @/></Read>`,
			func(t *testing.T, doc string) any { return decodeAs[ReadRequest](t, doc) }},
		"read list": {params, `<Read` + ns + `><ItemList @><Items ItemName="A"/></ItemList></Read>`,
			func(t *testing.T, doc string) any { return decodeAs[ReadRequest](t, doc) }},
		"read item": {params, `<Read` + ns + `><ItemList MaxAge="5"><Items ItemName="A" @/></ItemList></Read>`,
			func(t *testing.T, doc string) any { return decodeAs[ReadRequest](t, doc) }},
		"write": {"ReturnValuesOnReply", `<Write` + ns + ` @/>`,
			func(t *testing.T, doc string) any { return decodeAs[WriteRequest](t, doc) }},
		"write item": {"Timestamp ResultID ValueTypeQualifier",
			`<Write` + ns + `><ItemList><Items @><Value xsi:type="xsd:string">a</Value></Items></ItemList></Write>`,
			func(t *testing.T, doc string) any { return decodeAs[WriteRequest](t, doc) }},
		"write quality": {"QualityField LimitField VendorField",
			`<Write` + ns + `><ItemList><Items><Quality @/></Items></ItemList></Write>`,
			func(t *testing.T, doc string) any { return decodeAs[WriteRequest](t, doc) }},
		"subscribe": {"ReturnValuesOnReply SubscriptionPingRate", `<Subscribe` + ns + ` @/>`,
			func(t *testing.T, doc string) any { return decodeAs[SubscribeRequest](t, doc) }},
		"subscribe list": {params, `<Subscribe` + ns + `><ItemList @><Items ItemName="A"/></ItemList></Subscribe>`,
			func(t *testing.T, doc string) any { return decodeAs[SubscribeRequest](t, doc) }},
		"subscribe item": {params, `<Subscribe` + ns + `><ItemList><Items ItemName="A" @/></ItemList></Subscribe>`,
			func(t *testing.T, doc string) any { return decodeAs[SubscribeRequest](t, doc) }},
		"refresh": {"HoldTime WaitTime ReturnAllItems", `<SubscriptionPolledRefresh` + ns + ` @/>`,
			func(t *testing.T, doc string) any { return decodeAs[SubscriptionPolledRefreshRequest](t, doc) }},
		"browse": {"MaxElementsReturned BrowseFilter " + browseFlags, `<Browse` + ns + ` @/>`,
			func(t *testing.T, doc string) any { return decodeAs[BrowseRequest](t, doc) }},
		"properties": {browseFlags, `<GetProperties` + ns + ` @/>`,
			func(t *testing.T, doc string) any { return decodeAs[GetPropertiesRequest](t, doc) }},
	} {
		missing := tc.decode(t, strings.Replace(tc.doc, "@", "", 1))
		for _, attr := range strings.Fields(tc.attrs) {
			for _, blank := range []string{"", "  "} {
				got := tc.decode(t, strings.Replace(tc.doc, "@", attr+`="`+blank+`"`, 1))
				if !reflect.DeepEqual(got, missing) {
					t.Errorf("%s: %s=%q decodes to %+v, want what a missing one does: %+v", name, attr, blank, got, missing)
				}
			}
		}
	}
}

// TestRequestedLocaleID pins that a request for the invariant locale can be
// told from one for the default: "XML-DA clients that wish to use the
// default locale for the server must not specify any value for the LocaleID.
// [...] Clients that specify the invariant locale (i.e. an empty string) are
// requesting that results be returned in a culture insensitive format"
// (§2.4 p.11).
func TestRequestedLocaleID(t *testing.T) {
	type localized interface {
		RequestedLocaleID() (string, bool)
	}
	for name, decode := range map[string]func(attr string) localized{
		"GetStatus":     func(attr string) localized { return decodeAs[GetStatusRequest](t, `<GetStatus `+attr+`/>`) },
		"Browse":        func(attr string) localized { return decodeAs[BrowseRequest](t, `<Browse `+attr+`/>`) },
		"GetProperties": func(attr string) localized { return decodeAs[GetPropertiesRequest](t, `<GetProperties `+attr+`/>`) },
		"Options":       func(attr string) localized { return decodeAs[RequestOptions](t, `<Options `+attr+`/>`) },
	} {
		for _, tc := range []struct {
			attr, id string
			ok       bool
		}{
			{``, "", false},
			{`LocaleID=""`, "", true},
			{`LocaleID="de-DE"`, "de-DE", true},
		} {
			got := decode(tc.attr)
			if id, ok := got.RequestedLocaleID(); id != tc.id || ok != tc.ok {
				t.Errorf("%s %s: got %q, %v; want %q, %v", name, tc.attr, id, ok, tc.id, tc.ok)
			}
		}
	}
	if id, ok := (RequestOptions{LocaleID: "en"}).RequestedLocaleID(); id != "en" || !ok {
		t.Errorf("a locale set by the caller: %q, %v", id, ok)
	}
	out, err := xml.Marshal(RequestOptions{})
	if err != nil || strings.Contains(string(out), "LocaleID") {
		t.Errorf("a LocaleID was sent that nobody set: %s, %v", out, err)
	}
}
