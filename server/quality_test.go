package server

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/internal/wire"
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
func readAndSubscribe(t *testing.T, h *Handler) map[string]wire.ItemValue {
	t.Helper()
	request := func(op string) string {
		return soapEnvelopeOpen + `<` + op + ` xmlns="` + xmlda.Namespace + `" ReturnValuesOnReply="true">` +
			`<Options ReturnItemTime="true" ReturnDiagnosticInfo="true"/><ItemList><Items ItemName="x"/></ItemList></` + op + `>` + soapEnvelopeClose
	}
	return map[string]wire.ItemValue{
		"Read":      decodeResponse[wire.ReadResponse](t, postSOAP(t, h, request("Read"))).RItemList.Items[0],
		"Subscribe": decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, request("Subscribe"))).RItemList.Items[0].ItemValue,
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
		if logged := strings.Join(log.Lines(), "\n"); strings.Count(logged, "quality for an item cannot be encoded") != 1 {
			t.Errorf("want one log entry:\n%s", logged)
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
		got := decodeResponse[wire.WriteResponse](t, postSOAP(t, h, soapEnvelopeOpen+`<Write xmlns="`+xmlda.Namespace+
			`" xmlns:xsd="`+xmlda.XSDNamespace+`" xmlns:xsi="`+wire.XSINamespace+`" ReturnValuesOnReply="false"><ItemList>`+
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

// qualifiedWriter reports the same outcome for every item.
type qualifiedWriter struct{ outcome backend.WriteOutcome }

func (w qualifiedWriter) Write(_ context.Context, items []backend.WriteRequestItem) ([]backend.Result[backend.WriteOutcome], error) {
	out := make([]backend.Result[backend.WriteOutcome], len(items))
	for i := range out {
		out[i].Value = w.outcome
	}
	return out, nil
}

// TestBadQuality_UnsentValueHasNoSay: a value that is not sent because of its
// quality can neither fail to convert nor fail to encode. The client is told
// what the backend said, "Variation of Bad" and "NO value returned" (p.32),
// and not that the type is wrong.
func TestBadQuality_UnsentValueHasNoSay(t *testing.T) {
	for name, tc := range map[string]struct {
		value   xmlda.Value
		field   xmlda.QualityField
		reqType string
	}{
		"not convertible": {xmlda.NewString("n/a"), xmlda.QualityBadSensorFailure, ` ReqType="xsd:int"`},
		"out of range":    {xmlda.NewFloat64(1e300), xmlda.QualityBadCommFailure, ` ReqType="xsd:int"`},
		"not encodable":   {xmlda.NewString("a\x00"), xmlda.QualityBadCommFailure, ``},
	} {
		quality := xmlda.NewQuality(tc.field, xmlda.LimitNone, 0)
		be, _, _ := newMinimalBackend()
		be.Reader = sampleReader{backend.ItemSample{Value: tc.value, Quality: quality, Timestamp: testEpoch}}
		be.Writer = qualifiedWriter{backend.WriteOutcome{Value: &tc.value, Quality: &quality}}
		h := newTestHandler(t, be, Config{}, clock.Real{})
		request := func(op, content string) string {
			return soapEnvelopeOpen + `<` + op + ` xmlns="` + xmlda.Namespace + `" xmlns:xsd="` + xmlda.XSDNamespace + `" xmlns:xsi="` +
				wire.XSINamespace + `" ReturnValuesOnReply="true"><ItemList><Items ItemName="x"` + content + `</Items></ItemList></` + op + `>` + soapEnvelopeClose
		}
		sub := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, request("Subscribe", tc.reqType+`>`)))
		refresh := decodeResponse[wire.SubscriptionPolledRefreshResponse](t, postSOAP(t, h, polledRefreshRequestBody(sub.ServerSubHandle, "", 0, true)))
		items := map[string]wire.ItemValue{
			"Read":      decodeResponse[wire.ReadResponse](t, postSOAP(t, h, request("Read", tc.reqType+`>`))).RItemList.Items[0],
			"Subscribe": sub.RItemList.Items[0].ItemValue,
			"Refresh":   refresh.RItemList[0].Items[0],
		}
		if tc.reqType == "" { // a Write has none
			items["Write"] = decodeResponse[wire.WriteResponse](t, postSOAP(t, h,
				request("Write", `><Value xsi:type="xsd:int">1</Value>`))).RItemList.Items[0]
		}
		for op, got := range items {
			if !got.ResultID.IsZero() || got.Value != nil || got.QualityOrDefault().QualityField() != tc.field {
				t.Errorf("%s, %s: ResultID %v, Value %v, quality %s; want only the quality %s",
					name, op, got.ResultID, got.Value, got.QualityOrDefault().QualityField(), tc.field)
			}
		}
	}
}

// TestBadQuality_DroppedValueIsLogged: a backend that supplies a last value
// with the wrong quality has to be able to find out why no client gets it.
func TestBadQuality_DroppedValueIsLogged(t *testing.T) {
	for name, tc := range map[string]struct {
		sample backend.ItemSample
		want   int
	}{
		"dropped":        {backend.ItemSample{Value: xmlda.NewString("secret"), Quality: xmlda.NewQuality(xmlda.QualityBad, xmlda.LimitNone, 0)}, 1},
		"no value":       {backend.ItemSample{Value: xmlda.NewNil(xmlda.QName{Space: xmlda.XSDNamespace, Local: "int"}), Quality: xmlda.NewQuality(xmlda.QualityBad, xmlda.LimitNone, 0)}, 0},
		"last known one": {backend.ItemSample{Value: xmlda.NewInt32(1), Quality: xmlda.NewQuality(xmlda.QualityBadLastKnownValue, xmlda.LimitNone, 0), Timestamp: testEpoch}, 0},
	} {
		be, _, _ := newMinimalBackend()
		be.Reader = sampleReader{tc.sample}
		log := &recordingLogger{}
		h := newTestHandler(t, be, Config{}, clock.Real{})
		h.log = log
		readAndSubscribe(t, h)
		logged := strings.Join(log.Lines(), "\n")
		if got := strings.Count(logged, "badLastKnownValue"); got != tc.want {
			t.Errorf("%s: %d log entries, want %d per handler:\n%s", name, got, tc.want, logged)
		}
		if tc.want > 0 && (!strings.HasPrefix(logged, "WARN") || !strings.Contains(logged, "x") || strings.Contains(logged, "secret")) {
			t.Errorf("%s: want a warning with the item and without the value:\n%s", name, logged)
		}
	}
}

// TestBadQuality_HiddenValueIsNoChange: a refresh reports "value and/or
// quality changes" (§2.5.1), and a value that is not sent has not changed for
// the client.
func TestBadQuality_HiddenValueIsNoChange(t *testing.T) {
	fake := clocktest.New(testEpoch)
	var mu sync.Mutex
	var reads int
	var sample backend.ItemSample
	r := funcReader(func(_ context.Context, items []backend.ReadRequestItem) (readResults, error) {
		mu.Lock()
		defer mu.Unlock()
		reads++
		return slices.Repeat(readResults{{Value: sample}}, len(items)), nil
	})
	readCount := func() int {
		mu.Lock()
		defer mu.Unlock()
		return reads
	}
	set := func(v int32, field xmlda.QualityField) {
		mu.Lock()
		defer mu.Unlock()
		sample = backend.ItemSample{Value: xmlda.NewInt32(v), Quality: xmlda.NewQuality(field, xmlda.LimitNone, 0), Timestamp: testEpoch}
	}
	set(1, xmlda.QualityBadCommFailure)
	h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r}, Config{ReapInterval: time.Hour}, fake)
	sub := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, opElement("Subscribe", `ReturnValuesOnReply="true"`, `<ItemList><Items ItemName="A" RequestedSamplingRate="1000"/></ItemList>`)))
	changes := func() int {
		// The second read starts once the result of the first is processed.
		for range 2 {
			before := readCount()
			if !fake.WaitForPending(1, eventually) {
				t.Fatal("no poll is scheduled")
			}
			fake.Advance(time.Second)
			waitFor(t, "the item is read", eventually, func() bool { return readCount() > before })
		}
		var n int
		_, got := refresh(t, h, sub.ServerSubHandle, false)
		for _, l := range got.RItemList {
			n += len(l.Items)
		}
		return n
	}
	set(2, xmlda.QualityBadCommFailure)
	if n := changes(); n != 0 {
		t.Errorf("%d changes for a value no client gets, want none", n)
	}
	set(2, xmlda.QualityBadLastKnownValue)
	if n := changes(); n != 1 {
		t.Errorf("%d changes for a change of the quality, want 1", n)
	}
}
