package server

import (
	"context"
	"testing"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// Tests for how a backend's results — good, qualified, and in violation of
// its contract — reach the client and the log.

// TestHandleGetProperties_PropertyConditionsAppearInErrors: every
// ResultID in a reply needs the one Errors entry it "points to" (§2.6,
// p.22), whether the server or the backend set it.
func TestHandleGetProperties_PropertyConditionsAppearInErrors(t *testing.T) {
	props := []backend.Property{
		{ID: xmlda.PropDescription, Value: xmlda.NewString("fine")},
		{ID: xmlda.PropValue, ResultID: xmlda.ErrWriteOnly},
		{ID: xmlda.PropHighEU, ResultID: xmlda.ErrAccessDenied},
		{ID: xmlda.PropLowEU, ResultID: xmlda.ErrAccessDenied},
	}
	be := backend.Backend{Status: newTestStatus(), Reader: newTestReader(),
		Properties: &testProperties{props: map[backend.ItemRef][]backend.Property{{ItemName: "A"}: props}}}
	h := newTestHandler(t, be, Config{}, nil)

	got := decodeResponse[xmlda.GetPropertiesResponse](t, postSOAP(t, h, opElement("GetProperties",
		`ReturnAllProperties="true" ReturnErrorText="true"`, `<ItemIDs ItemName="A"/>`)))
	texts := map[xmlda.ErrorCode]string{}
	for _, e := range got.Errors {
		if _, dup := texts[e.ID]; dup {
			t.Errorf("%v is listed twice", e.ID)
		}
		texts[e.ID] = e.Text
	}
	if len(texts) != 2 || texts[xmlda.ErrWriteOnly] == "" || texts[xmlda.ErrAccessDenied] == "" {
		t.Errorf("Errors = %+v, want one entry with text for each of the two codes used", got.Errors)
	}
}

// outcomeWriter answers every item with the same outcome.
type outcomeWriter struct {
	res backend.Result[backend.WriteOutcome]
}

func (w outcomeWriter) Write(_ context.Context, items []backend.WriteRequestItem) ([]backend.Result[backend.WriteOutcome], error) {
	out := make([]backend.Result[backend.WriteOutcome], len(items))
	for i := range out {
		out[i] = w.res
	}
	return out, nil
}

// TestHandleWrite_SuccessCodeKeepsValue: "For non-critical exceptions the
// returned value is useful" (§2.6, p.21). The two ways a backend can
// report a clamped write must have the same result, and a critical code
// must still come without a value.
func TestHandleWrite_SuccessCodeKeepsValue(t *testing.T) {
	clampedTo := xmlda.NewInt32(100)
	vendor := xmlda.ErrorCode{QName: xmlda.QName{Space: "urn:vendor", Local: "S_ROUNDED"}}
	cases := map[string]struct {
		res       backend.Result[backend.WriteOutcome]
		want      xmlda.ErrorCode
		wantValue bool
	}{
		"S_CLAMP as ResultID": {backend.Result[backend.WriteOutcome]{ResultID: xmlda.SuccessClamp,
			Value: backend.WriteOutcome{Value: &clampedTo}}, xmlda.SuccessClamp, true},
		"Clamped flag": {backend.Result[backend.WriteOutcome]{
			Value: backend.WriteOutcome{Value: &clampedTo, Clamped: true}}, xmlda.SuccessClamp, true},
		"vendor success code": {backend.Result[backend.WriteOutcome]{ResultID: vendor,
			Value: backend.WriteOutcome{Value: &clampedTo}}, vendor, true},
		"error code": {backend.Result[backend.WriteOutcome]{ResultID: xmlda.ErrRange,
			Value: backend.WriteOutcome{Value: &clampedTo}}, xmlda.ErrRange, false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			be := backend.Backend{Status: newTestStatus(), Reader: newTestReader(), Writer: outcomeWriter{tc.res}}
			h := newTestHandler(t, be, Config{}, nil)

			got := decodeResponse[xmlda.WriteResponse](t, postSOAP(t, h, writeRequestBody("A", "int", "1000", true))).RItemList.Items[0]
			if got.ResultID != tc.want {
				t.Errorf("ResultID %v, want %v", got.ResultID, tc.want)
			}
			switch {
			case tc.wantValue && (got.Value == nil || !got.Value.Equal(clampedTo)):
				t.Errorf("Value %v, want the 100 actually written", got.Value)
			case tc.wantValue && got.Quality == nil:
				t.Error("the value came without a quality")
			case !tc.wantValue && got.Value != nil:
				t.Errorf("a failed write returned the value %v", got.Value)
			}

			// Not asked for: still no value, and no quality either.
			got = decodeResponse[xmlda.WriteResponse](t, postSOAP(t, h, writeRequestBody("A", "int", "1000", false))).RItemList.Items[0]
			if got.Value != nil || (tc.wantValue && got.Quality != nil) {
				t.Errorf("ReturnValuesOnReply=false returned Value %v, Quality %v", got.Value, got.Quality)
			}
		})
	}
}
