package server

import (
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
