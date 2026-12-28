package server

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestSOAPAction: §4 binds the protocol to SOAP over HTTP, and the WSDL
// gives each operation a soapAction. SOAP 1.1 §6.1.1 has the client send
// it, quoted, and leaves the server free in what to do with it. This one
// goes by the body alone, as clients get the header wrong in every way
// there is; one that names another operation is worth a line in the log.
func TestSOAPAction(t *testing.T) {
	const ns = xmlda.Namespace
	for name, tc := range map[string]struct {
		header   []string
		mismatch bool
	}{
		"missing":            {nil, false},
		"quoted":             {[]string{`"` + ns + `GetStatus"`}, false},
		"unquoted":           {[]string{ns + `GetStatus`}, false},
		"empty":              {[]string{""}, false},
		"empty string":       {[]string{`""`}, false},
		"another operation":  {[]string{`"` + ns + `Write"`}, true},
		"not an operation":   {[]string{`"urn:x"`}, true},
		"with bare name":     {[]string{`GetStatus`}, true},
		"in SOAP 1.2, a URI": {[]string{` "` + ns + `GetStatus" `}, false},
	} {
		t.Run(name, func(t *testing.T) {
			log := &recordingLogger{}
			h, err := New(Deps{Backend: amplifyingBackend(), Logger: log}, Config{})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(h.BeginShutdown)
			req, _ := http.NewRequest(http.MethodPost, "http://"+serveTCP(t, h)+"/", strings.NewReader(getStatusRequestBody("c")))
			req.Header.Set("Content-Type", "text/xml")
			req.Header["SOAPAction"] = tc.header // as spelled in the specification
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			if got := decodeResponseBody[wire.GetStatusResponse](t, resp); got.Status.StartTime.IsZero() {
				t.Error("not answered as a GetStatus")
			}
			if logged := strings.Contains(strings.Join(log.Lines(), "\n"), "SOAPAction header does not match"); logged != tc.mismatch {
				t.Errorf("mismatch logged: %v, want %v: %v", logged, tc.mismatch, log.Lines())
			}
		})
	}
}

// TestOtherMethods: 405 with the mandatory Allow header (RFC 9110
// §15.5.6), nothing executed, and for HEAD no body.
func TestOtherMethods(t *testing.T) {
	addr := serveTCP(t, newTestHandler(t, amplifyingBackend(), Config{}, nil))
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodPut, http.MethodDelete, http.MethodPatch, http.MethodTrace, "M-POST"} {
		req, _ := http.NewRequest(method, "http://"+addr+"/", strings.NewReader(""))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != http.MethodPost {
			t.Errorf("%s: status %d, Allow %q", method, resp.StatusCode, resp.Header.Get("Allow"))
		}
		if (method == http.MethodHead) != (len(body) == 0) {
			t.Errorf("%s: body %q", method, body)
		}
	}
}
