package server

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/internal/soap"
)

// TestSOAP12_RepliesAreTheSameInItsEnvelope: only the envelope depends on the
// version. It also gives internal/schemacheck a SOAP 1.2 reply of each
// operation to validate. Faults have a shape of their own; see
// TestFault_SOAP12Bytes.
func TestSOAP12_RepliesAreTheSameInItsEnvelope(t *testing.T) {
	h, _ := newWireHandler(t)
	for _, tc := range wireCases(t, h) {
		if strings.HasPrefix(tc.name, "fault_") {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			golden, err := os.ReadFile(filepath.Join("..", "testdata", "golden", tc.name+".response.xml"))
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(strings.ReplaceAll(tc.body, soap.NS11, soap.NS12)))
			req.Header.Set("Content-Type", soap.Version12.ContentType())
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if ct := rec.Header().Get("Content-Type"); rec.Code != http.StatusOK || ct != soap.Version12.ContentType() {
				t.Errorf("status %d, Content-Type %q", rec.Code, ct)
			}
			got := normalizeGolden(rec.Body.Bytes())
			want := bytes.TrimRight(bytes.ReplaceAll(golden, []byte(soap.NS11), []byte(soap.NS12)), "\n")
			if !bytes.Equal(got, want) {
				t.Errorf("--- want ---\n%s\n--- got ---\n%s", want, got)
			}
		})
	}
}
