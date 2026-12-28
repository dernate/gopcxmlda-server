package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock"
	"github.com/dernate/gopcxmlda-server/internal/wire"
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
		got := decodeResponse[wire.ReadResponse](t, rec.Result())
		if len(got.RItemList.Items) != 1 || !got.RItemList.Items[0].ResultID.IsZero() {
			t.Errorf("%s: %+v", contentType, got.RItemList.Items)
		}
	}
}

// TestCharsetOfContentType_Diagnosable: a client that sends UTF-8 with a
// header that says otherwise asks for items that do not exist, as far as
// anybody can see. The log has to name the reason, and so does the fault if
// the document cannot be read at all.
func TestCharsetOfContentType_Diagnosable(t *testing.T) {
	const latin1 = "text/xml; charset=ISO-8859-1"
	be, _, _ := newMinimalBackend()
	post := func(h http.Handler, contentType, name, end string) string {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(soapEnvelopeOpen+
			`<Read xmlns="`+xmlda.Namespace+`"><ItemList><Items ItemName="`+name+`"/></ItemList>`+end+soapEnvelopeClose))
		req.Header.Set("Content-Type", contentType)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return readBody(t, rec.Result())
	}
	for name, tc := range map[string]struct {
		contentType, itemName string
		want                  int
	}{
		"UTF-8 after all":      {latin1, "Behälter", 1},
		"a control character":  {latin1, "Beh\xE4lter \x80", 1}, // Windows-1252
		"ISO-8859-1":           {latin1, "Beh\xE4lter", 0},
		"ASCII":                {latin1, "Tank", 0},
		"UTF-8 and no charset": {"text/xml", "Behälter", 0},
	} {
		log := &recordingLogger{}
		h := newTestHandler(t, be, Config{}, clock.Real{})
		h.log = log
		post(h, tc.contentType, tc.itemName, "</Read>")
		post(h, tc.contentType, tc.itemName, "</Read>")
		logged := strings.Join(log.Lines(), "\n")
		if got := strings.Count(logged, "Content-Type"); got != tc.want {
			t.Errorf("%s: %d entries, want %d for both requests:\n%s", name, got, tc.want, logged)
		}
		if tc.want > 0 && (!strings.Contains(logged, "ISO-8859-1") || strings.Contains(logged, "lter")) {
			t.Errorf("%s: want the encoding and nothing of the content:\n%s", name, logged)
		}
	}

	h := newTestHandler(t, be, Config{}, clock.Real{})
	const reason = "read as ISO-8859-1, as its Content-Type header says"
	if got := post(h, latin1, "Behälter", "</Raed>"); !strings.Contains(got, "malformed request") || !strings.Contains(got, reason) {
		t.Errorf("the fault does not say which encoding was used: %s", got)
	}
	if got := post(h, latin1, "Tank", "</Raed>"); !strings.Contains(got, "malformed request") || strings.Contains(got, reason) {
		t.Errorf("the fault blames an encoding that made no difference: %s", got)
	}
}
