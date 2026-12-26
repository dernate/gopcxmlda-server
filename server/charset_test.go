package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestCharsetOfContentType: a request whose encoding only the HTTP header
// names used to be refused as invalid UTF-8.
func TestCharsetOfContentType(t *testing.T) {
	be, _, reader := newMinimalBackend()
	reader.Set(backend.ItemRef{ItemName: "Behälter €"}, xmlda.NewInt32(7))
	h := newTestHandler(t, be, Config{}, clock.Real{})
	for contentType, name := range map[string]string{
		`text/xml; charset=windows-1252`:                              "Beh\xE4lter \x80",
		`application/soap+xml; charset="Windows-1252"; action="Read"`: "Beh\xE4lter \x80",
		`text/xml; charset=utf-8`:                                     "Behälter €",
		`text/xml`:                                                    "Behälter €",
	} {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(soapEnvelopeOpen+
			`<Read xmlns="`+xmlda.Namespace+`"><ItemList><Items ItemName="`+name+`"/></ItemList></Read>`+soapEnvelopeClose))
		req.Header.Set("Content-Type", contentType)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		got := decodeResponse[xmlda.ReadResponse](t, rec.Result())
		if len(got.RItemList.Items) != 1 || !got.RItemList.Items[0].ResultID.IsZero() {
			t.Errorf("%s: %+v", contentType, got.RItemList.Items)
		}
	}
}
