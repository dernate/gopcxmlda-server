package wire

import (
	"encoding/xml"
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/xmlda"
)

func marshalQuality(t *testing.T, q xmlda.OPCQuality) []byte {
	t.Helper()
	out, err := xml.Marshal(struct {
		XMLName xml.Name
		Quality QualityElement
	}{XMLName: xml.Name{Local: "root"}, Quality: QualityElement{q}})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return out
}

func unmarshalQuality(t *testing.T, doc []byte) xmlda.OPCQuality {
	t.Helper()
	var wrapper struct {
		Quality QualityElement `xml:"Quality"`
	}
	if err := Decode(doc, &wrapper); err != nil {
		t.Fatalf("Decode: %v\ndoc: %s", err, doc)
	}
	return wrapper.Quality.Quality
}

func TestOPCQuality_DefaultsAndRoundTrip(t *testing.T) {
	allQuality := []xmlda.QualityField{
		xmlda.QualityBad, xmlda.QualityBadConfigurationError, xmlda.QualityBadNotConnected, xmlda.QualityBadDeviceFailure,
		xmlda.QualityBadSensorFailure, xmlda.QualityBadLastKnownValue, xmlda.QualityBadCommFailure, xmlda.QualityBadOutOfService,
		xmlda.QualityBadWaitingForInitialData, xmlda.QualityUncertain, xmlda.QualityUncertainLastUsableValue,
		xmlda.QualityUncertainSensorNotAccurate, xmlda.QualityUncertainEUExceeded, xmlda.QualityUncertainSubNormal,
		xmlda.QualityGood, xmlda.QualityGoodLocalOverride,
	}
	allLimit := []xmlda.LimitField{xmlda.LimitNone, xmlda.LimitLow, xmlda.LimitHigh, xmlda.LimitConstant}

	for _, qf := range allQuality {
		for _, lf := range allLimit {
			q := xmlda.NewQuality(qf, lf, 7)
			doc := marshalQuality(t, q)
			got := unmarshalQuality(t, doc)
			if got.QualityField() != qf {
				t.Fatalf("QualityField: got %s, want %s", got.QualityField(), qf)
			}
			if got.LimitField() != lf {
				t.Fatalf("LimitField: got %s, want %s", got.LimitField(), lf)
			}
			if got.VendorField() != 7 {
				t.Fatalf("VendorField: got %d, want 7", got.VendorField())
			}
		}
	}
}

func TestOPCQuality_GoodOmitsAttributesOnEncode(t *testing.T) {
	doc := marshalQuality(t, xmlda.NewGoodQuality())
	s := string(doc)
	if strings.Contains(s, "QualityField=") {
		t.Fatalf("Good quality must omit QualityField attribute on encode, got: %s", s)
	}
	if strings.Contains(s, "LimitField=") {
		t.Fatalf("default (None) limit must omit LimitField attribute on encode, got: %s", s)
	}
	if strings.Contains(s, "VendorField=") {
		t.Fatalf("zero VendorField must be omitted on encode, got: %s", s)
	}
	got := unmarshalQuality(t, doc)
	if !got.IsGood() {
		t.Fatalf("expected IsGood() true for a Value with omitted QualityField")
	}
	if got.LimitField() != xmlda.LimitNone {
		t.Fatalf("expected default LimitField=none, got %s", got.LimitField())
	}
	if got.VendorField() != 0 {
		t.Fatalf("expected default VendorField=0, got %d", got.VendorField())
	}
}

func TestOPCQuality_RealFixtureShape(t *testing.T) {
	// testdata/responses/subscribe_680.response.xml:
	// <Quality LimitField="none" QualityField="good" VendorField="0" xsi:type="ns1:OPCQuality"/>
	doc := []byte(`<Quality xmlns:xsi="` + XSINamespace + `" xmlns:ns1="` + xmlda.Namespace + `" LimitField="none" QualityField="good" VendorField="0" xsi:type="ns1:OPCQuality"/>`)
	var wrapper struct {
		Quality QualityElement `xml:"Quality"`
	}
	if err := Decode(doc, &wrapper); err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if !wrapper.Quality.Quality.IsGood() {
		t.Fatalf("expected good quality")
	}
	if wrapper.Quality.Quality.LimitField() != xmlda.LimitNone {
		t.Fatalf("got %s, want none", wrapper.Quality.Quality.LimitField())
	}
	if wrapper.Quality.Quality.VendorField() != 0 {
		t.Fatalf("got %d, want 0", wrapper.Quality.Quality.VendorField())
	}
}

// TestQualityValue_RoundTrip covers KindQuality, the Value shape added so
// a backend can serve standard item property 3.
//
// §3.1.10 p.40 declares that property's data type as OPCQuality — the one
// complex type this protocol puts in a <Value> position. Before
// KindQuality it decoded as KindUnknown (opaque bytes, round-trippable
// but not inspectable) and could not be constructed at all, so a backend
// could serve every standard property except that one.
func TestQualityValue_RoundTrip(t *testing.T) {
	q := xmlda.NewQuality(xmlda.QualityUncertain, xmlda.LimitHigh, 7)
	v := xmlda.NewQualityValue(q)

	if v.Kind() != xmlda.KindQuality {
		t.Fatalf("Kind() = %v, want quality", v.Kind())
	}
	if !v.IsValid() {
		t.Error("IsValid() = false: a constructed quality value must carry its declared type")
	}
	if got := v.TypeName(); got != (xmlda.QName{Space: xmlda.Namespace, Local: "OPCQuality"}) {
		t.Errorf("TypeName() = %+v, want opc:OPCQuality", got)
	}

	out, err := xml.Marshal(struct {
		XMLName xml.Name
		Value   ValueElement
	}{XMLName: xml.Name{Local: "root"}, Value: ValueElement{Value: v}})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	wire := string(out)

	// The duplicate-attribute trap: QualityElement writes its own
	// xsi:type, so ValueElement must not add one as well. encoding/xml
	// happily emits the same attribute twice, and the result is not
	// well-formed XML — a class of defect this repository has shipped
	// before.
	if n := strings.Count(wire, "xsi:type="); n != 1 {
		t.Errorf("found %d xsi:type attributes, want exactly 1: %s", n, wire)
	}
	for _, want := range []string{
		`xsi:type="opc:OPCQuality"`,
		`QualityField="uncertain"`,
		`LimitField="high"`,
		`VendorField="7"`,
	} {
		if !strings.Contains(wire, want) {
			t.Errorf("missing %s in: %s", want, wire)
		}
	}

	// Decoded back out of the document it was written into, so the
	// prefix bindings the encoder emitted are the ones resolving the
	// xsi:type — the round trip a peer actually performs.
	var wrapper struct {
		Value ValueElement `xml:"Value"`
	}
	if err := Decode(out, &wrapper); err != nil {
		t.Fatalf("Decode: %v", err)
	}
	back := wrapper.Value.Value
	if back.Kind() != xmlda.KindQuality {
		t.Fatalf("decoded Kind() = %v, want quality", back.Kind())
	}
	gotQ, err := back.Quality()
	if err != nil {
		t.Fatalf("Quality(): %v", err)
	}
	if gotQ.QualityField() != xmlda.QualityUncertain || gotQ.LimitField() != xmlda.LimitHigh || gotQ.VendorField() != 7 {
		t.Errorf("decoded %v/%v/%d, want uncertain/high/7",
			gotQ.QualityField(), gotQ.LimitField(), gotQ.VendorField())
	}
	if !v.Equal(back) {
		t.Error("Equal() = false across a round trip")
	}
}

// TestQualityValue_EqualIgnoresAttributePresence pins that Equal compares
// what a quality MEANS, not how it was spelled: OPCQuality keeps an absent
// attribute distinguishable from a present one, and the schema's defaults make an omitted QualityField
// mean "good".
func TestQualityValue_EqualIgnoresAttributePresence(t *testing.T) {
	explicit := xmlda.NewQualityValue(xmlda.NewQuality(xmlda.QualityGood, xmlda.LimitNone, 0))

	// A peer that relies on the schema defaults sends no attributes at all.
	var bare xmlda.Value
	doc := `<Value xmlns:xsi="` + XSINamespace + `" xmlns:opc="` + xmlda.Namespace +
		`" xsi:type="opc:OPCQuality"/>`
	if err := Decode([]byte(doc), into(&bare)); err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if bare.Kind() != xmlda.KindQuality {
		t.Fatalf("Kind() = %v, want quality", bare.Kind())
	}
	if !explicit.Equal(bare) {
		t.Error("an explicit good/none/0 quality and an attribute-less one compare unequal, " +
			"but the schema's defaults make them the same quality")
	}
}

// TestOPCQuality_OnlyDefinedValues pins that a quality outside the
// enumerations of §3.1.5 p.30 is neither accepted nor sent, and that a blank
// attribute is the same as a missing one (§3.1.2 p.28).
func TestOPCQuality_OnlyDefinedValues(t *testing.T) {
	for attrs, want := range map[string]any{
		``: xmlda.NewGoodQuality(),
		`QualityField="" LimitField=" " VendorField=""`:                              xmlda.NewGoodQuality(),
		`QualityField="badLastKnownValue" LimitField="constant" VendorField=" 255 "`: xmlda.NewQuality(xmlda.QualityBadLastKnownValue, xmlda.LimitConstant, 255),
		`QualityField="BAD"`:      xmlda.ErrBadType,
		`QualityField="badStuff"`: xmlda.ErrBadType,
		`LimitField="medium"`:     xmlda.ErrBadType,
		`VendorField="x"`:         xmlda.ErrBadType,
		`VendorField="256"`:       xmlda.ErrRange,
		`VendorField="-1"`:        xmlda.ErrRange,
	} {
		var iv ItemValue
		if err := decodeFragment([]byte(`<Items ItemName="A"><Quality `+attrs+`/><DiagnosticInfo>after</DiagnosticInfo></Items>`), &iv); err != nil {
			t.Fatal(err)
		}
		if code, ok := want.(xmlda.ErrorCode); ok {
			if ItemResultIDFor(iv.DecodeErr) != code || iv.Quality != nil {
				t.Errorf("%s: %v, %+v; want %v", attrs, iv.DecodeErr, iv.Quality, code)
			}
		} else if iv.DecodeErr != nil || iv.Quality == nil || !xmlda.NewQualityValue(*iv.Quality).Equal(xmlda.NewQualityValue(want.(xmlda.OPCQuality))) {
			t.Errorf("%s: %v, %+v; want %+v", attrs, iv.DecodeErr, iv.Quality, want)
		}
		if iv.DiagnosticInfo == nil || *iv.DiagnosticInfo != "after" {
			t.Errorf("%s: lost the element after the quality", attrs)
		}
	}

	for _, q := range []xmlda.OPCQuality{xmlda.NewQuality("BAD", xmlda.LimitNone, 0), xmlda.NewQuality(xmlda.QualityGood, "None", 0)} {
		if out, err := xml.Marshal(QualityElement{q}); err == nil || q.CheckEncodable() == nil {
			t.Errorf("sent an undefined quality: %s", out)
		}
	}
	out, err := xml.Marshal(QualityElement{xmlda.NewQuality("", "", 0)})
	if err != nil || strings.Contains(string(out), "Field") {
		t.Errorf("the default quality: %s, %v", out, err)
	}
}

// TestOPCQuality_SaysWhatWasSet pins which attributes are sent: those that
// were set, even to their default. An application that names good and none
// gets them named.
func TestOPCQuality_SaysWhatWasSet(t *testing.T) {
	for _, tc := range []struct {
		q        xmlda.OPCQuality
		q1, l, v bool
	}{
		{xmlda.NewGoodQuality(), false, false, false},
		{xmlda.NewQuality("", "", 0), false, false, false},
		{xmlda.NewQuality(xmlda.QualityGood, xmlda.LimitNone, 0), true, true, false},
		{xmlda.NewQuality(xmlda.QualityGood, "", 0), true, false, false},
		{xmlda.NewQuality("", xmlda.LimitNone, 1), false, true, true},
		{xmlda.NewQuality(xmlda.QualityBad, xmlda.LimitLow, 255), true, true, true},
	} {
		doc := marshalQuality(t, tc.q)
		for attr, want := range map[string]bool{"QualityField=": tc.q1, "LimitField=": tc.l, "VendorField=": tc.v} {
			if strings.Contains(string(doc), attr) != want {
				t.Errorf("%s in %s: want %v", attr, doc, want)
			}
		}
		if got := unmarshalQuality(t, doc); got != tc.q {
			t.Errorf("%s came back as %+v, was %+v", doc, got, tc.q)
		}
	}
}
