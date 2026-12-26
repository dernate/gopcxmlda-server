package server

import (
	"context"
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// sampleReader returns the same sample for every item.
type sampleReader struct{ sample backend.ItemSample }

func (r sampleReader) Read(_ context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	out := make([]backend.Result[backend.ItemSample], len(items))
	for i := range out {
		out[i].Value = r.sample
	}
	return out, nil
}

// readAndSubscribe returns the item as Read and Subscribe report it, with
// all options on.
func readAndSubscribe(t *testing.T, h *Handler) map[string]xmlda.ItemValue {
	t.Helper()
	request := func(op string) string {
		return soapEnvelopeOpen + `<` + op + ` xmlns="` + xmlda.Namespace + `" ReturnValuesOnReply="true">` +
			`<Options ReturnItemTime="true" ReturnDiagnosticInfo="true"/><ItemList><Items ItemName="x"/></ItemList></` + op + `>` + soapEnvelopeClose
	}
	return map[string]xmlda.ItemValue{
		"Read":      decodeResponse[xmlda.ReadResponse](t, postSOAP(t, h, request("Read"))).RItemList.Items[0],
		"Subscribe": decodeResponse[xmlda.SubscribeResponse](t, postSOAP(t, h, request("Subscribe"))).RItemList.Items[0].ItemValue,
	}
}

// TestBadQuality_ReturnsOnlyALastKnownValue pins §3.1.5 p.32: "The server
// will NOT return a value if the quality is Bad", except that "if available
// return 'Last Known Value'", for which the "QualityField =
// 'badLastKnownValue'". The Timestamp goes with the value (p.33).
func TestBadQuality_ReturnsOnlyALastKnownValue(t *testing.T) {
	for field, want := range map[xmlda.QualityField]bool{
		xmlda.QualityGood:              true,
		xmlda.QualityUncertain:         true,
		xmlda.QualityBadLastKnownValue: true,
		xmlda.QualityBad:               false,
		xmlda.QualityBadCommFailure:    false,
	} {
		be, _, _ := newMinimalBackend()
		be.Reader = sampleReader{backend.ItemSample{
			Value: xmlda.NewInt32(5), Quality: xmlda.NewQuality(field, xmlda.LimitNone, 0), Timestamp: testEpoch}}
		for op, got := range readAndSubscribe(t, newTestHandler(t, be, Config{}, clock.Real{})) {
			if (got.Value != nil) != want || (got.Timestamp != nil) != want {
				t.Errorf("%s with quality %s: Value %v, Timestamp %v; want them: %v", op, field, got.Value, got.Timestamp, want)
			}
			if !got.ResultID.IsZero() || got.QualityOrDefault().QualityField() != field {
				t.Errorf("%s with quality %s: ResultID %v, quality %+v", op, field, got.ResultID, got.Quality)
			}
		}
	}
}

// TestUndefinedBackendQuality is TestUnencodableBackendValue_CostsOnlyItsItem
// for a quality the schema does not have.
func TestUndefinedBackendQuality(t *testing.T) {
	for _, q := range []xmlda.OPCQuality{
		xmlda.NewQuality("BAD", xmlda.LimitNone, 0),
		xmlda.NewQuality(xmlda.QualityGood, "medium", 0),
	} {
		be, _, _ := newMinimalBackend()
		be.Reader = sampleReader{backend.ItemSample{Value: xmlda.NewInt32(5), Quality: q, Timestamp: testEpoch}}
		log := &recordingLogger{}
		h := newTestHandler(t, be, Config{}, clock.Real{})
		h.log = log
		for op, got := range readAndSubscribe(t, h) {
			if got.ResultID != xmlda.ErrFail || got.Value != nil || got.Quality == nil || got.Quality.QualityField() != xmlda.QualityBad {
				t.Errorf("%s with quality %+v: %+v, want E_FAIL and quality bad", op, q, got)
			}
			if got.DiagnosticInfo == nil || !strings.Contains(*got.DiagnosticInfo, "quality") {
				t.Errorf("%s: DiagnosticInfo %v, want the reason", op, got.DiagnosticInfo)
			}
		}
		if logged := strings.Join(log.Lines(), "\n"); strings.Count(logged, "quality for an item cannot be encoded") != 2 {
			t.Errorf("want one log entry per operation:\n%s", logged)
		}
	}
}

// TestWrite_UndefinedQuality: a quality that is none is the condition of its
// item, with a code of the Write table (p.55), and is not written.
func TestWrite_UndefinedQuality(t *testing.T) {
	for attrs, want := range map[string]xmlda.ErrorCode{
		`QualityField=""`:                       {},
		`QualityField="bad" LimitField="low"`:   {},
		`QualityField="BAD"`:                    xmlda.ErrBadType,
		`LimitField="medium"`:                   xmlda.ErrBadType,
		`QualityField="good" VendorField="256"`: xmlda.ErrRange,
	} {
		be, _, reader := newRWBackend(t)
		reader.Set(backend.ItemRef{ItemName: "x"}, xmlda.NewInt32(1))
		reader.Set(backend.ItemRef{ItemName: "y"}, xmlda.NewInt32(1))
		h := newTestHandler(t, be, Config{}, clock.Real{})
		item := func(name, attrs string) string {
			return `<Items ItemName="` + name + `"><Value xsi:type="xsd:int">2</Value><Quality ` + attrs + `/></Items>`
		}
		got := decodeResponse[xmlda.WriteResponse](t, postSOAP(t, h, soapEnvelopeOpen+`<Write xmlns="`+xmlda.Namespace+
			`" xmlns:xsd="`+xmlda.XSDNamespace+`" xmlns:xsi="`+xmlda.XSINamespace+`" ReturnValuesOnReply="false"><ItemList>`+
			item("x", attrs)+item("y", "")+`</ItemList></Write>`+soapEnvelopeClose))
		if x, y := got.RItemList.Items[0].ResultID, got.RItemList.Items[1].ResultID; x != want || !y.IsZero() {
			t.Errorf("%s: ResultIDs %v and %v, want %v and none", attrs, x, y, want)
		}
		held, err := be.Reader.Read(t.Context(), []backend.ReadRequestItem{{Ref: backend.ItemRef{ItemName: "x"}}})
		if err != nil || held[0].Value.Value.Equal(xmlda.NewInt32(2)) != want.IsZero() {
			t.Errorf("%s: the backend holds %+v (%v)", attrs, held, err)
		}
	}
}
