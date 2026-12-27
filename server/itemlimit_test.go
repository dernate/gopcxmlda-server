package server

import (
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestItemLimit_StopsReading: MaxItemsPerRequest was compared with the
// decoded list. 4 MiB of the shortest items cost several hundred MiB before
// they were refused.
func TestItemLimit_StopsReading(t *testing.T) {
	for op, tc := range map[string]struct{ open, item, end string }{
		"Read":                      {`<ItemList>`, `<Items/>`, `</ItemList>`},
		"Write":                     {`<ItemList>`, `<Items/>`, `</ItemList>`},
		"Subscribe":                 {`<ItemList>`, `<Items/>`, `</ItemList>`},
		"GetProperties":             {``, `<ItemIDs/>`, ``},
		"Browse":                    {``, `<PropertyNames/>`, ``},
		"SubscriptionPolledRefresh": {``, `<ServerSubHandles/>`, ``},
	} {
		metrics := newCauseMetrics()
		h, err := New(Deps{Backend: amplifyingBackend(), Metrics: metrics}, Config{})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = h.Shutdown(t.Context()) }()
		body := soapEnvelopeOpen + `<` + op + ` xmlns="` + xmlda.Namespace + `">` + tc.open +
			strings.Repeat(tc.item, 4_000_000/len(tc.item)) + tc.end + `</` + op + `>` + soapEnvelopeClose
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		req.Header.Set("Content-Type", "text/xml")
		rec := httptest.NewRecorder()

		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		h.ServeHTTP(rec, req)
		runtime.ReadMemStats(&after)

		// Reading the body into a growing buffer alone takes about 20 MiB.
		if mib := (after.TotalAlloc - before.TotalAlloc) >> 20; mib > 40 {
			t.Errorf("%s: allocated %d MiB for a request of 4 MB", op, mib)
		}
		if got := rec.Body.String(); !strings.Contains(got, ":E_OUTOFMEMORY<") {
			t.Errorf("%s: %.300s", op, got)
		}
		if got := strings.Join(metrics.causes, " "); got != op+":limit_exceeded" {
			t.Errorf("%s: counted %q", op, got)
		}
	}
}
