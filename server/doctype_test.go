package server

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/internal/soap"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// calledBackend counts the calls that reach it.
type calledBackend struct{ calls *atomic.Int64 }

func (c calledBackend) GetStatus(context.Context) (backend.ServerStatus, error) {
	c.calls.Add(1)
	return backend.ServerStatus{State: xmlda.ServerStateRunning, StartTime: testEpoch}, nil
}

func (c calledBackend) Read(_ context.Context, items []backend.ReadRequestItem) (readResults, error) {
	c.calls.Add(1)
	out := make(readResults, len(items))
	for i := range out {
		out[i].Value = goodSample(xmlda.NewInt32(1))
	}
	return out, nil
}

func (c calledBackend) Write(_ context.Context, items []backend.WriteRequestItem) (writeResults, error) {
	c.calls.Add(1)
	return make(writeResults, len(items)), nil
}

// TestDocumentTypeDeclaration_IsRefused: "A SOAP message MUST NOT contain a
// Document Type Declaration" (SOAP 1.1 §3; SOAP 1.2 Part 1 §5). Whatever is in
// one, the request is not processed, no entity of it is expanded, and nothing
// it names is read.
func TestDocumentTypeDeclaration_IsRefused(t *testing.T) {
	secret := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(secret, []byte("TOPSECRET"), 0o600); err != nil {
		t.Fatal(err)
	}
	write := func(handle, value string) string {
		return `<Write xmlns="` + xmlda.Namespace + `" xmlns:xsd="` + xmlda.XSDNamespace + `" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance">` +
			`<ItemList><Items ItemName="A" ClientItemHandle="` + handle + `"><Value xsi:type="xsd:string">` + value + `</Value></Items></ItemList></Write>`
	}
	plain := write("h", "v")
	for name, tc := range map[string]struct{ doctype, body string }{
		"name only":            {`<!DOCTYPE Envelope>`, plain},
		"empty subset":         {`<!DOCTYPE Envelope []>`, plain},
		"external identifier":  {`<!DOCTYPE Envelope SYSTEM "file://` + secret + `">`, plain},
		"public identifier":    {`<!DOCTYPE Envelope PUBLIC "-//x//y" "http://192.0.2.1/x.dtd">`, plain},
		"entity, not used":     {`<!DOCTYPE Envelope [<!ENTITY e "EXPANDED">]>`, plain},
		"entity in content":    {`<!DOCTYPE Envelope [<!ENTITY e "EXPANDED">]>`, write("h", "&e;")},
		"entity in attribute":  {`<!DOCTYPE Envelope [<!ENTITY e "EXPANDED">]>`, write("&e;", "v")},
		"external entity used": {`<!DOCTYPE Envelope [<!ENTITY e SYSTEM "file://` + secret + `">]>`, write("h", "&e;")},
		"parameter entity":     {`<!DOCTYPE Envelope [<!ENTITY % p SYSTEM "file://` + secret + `"> %p;]>`, plain},
		"after the root":       {"", plain},
	} {
		for version, ns := range map[string]string{"1.1": soap.NS11, "1.2": soap.NS12} {
			t.Run(name+"/"+version, func(t *testing.T) {
				calls := &atomic.Int64{}
				be := calledBackend{calls}
				h := newTestHandler(t, backend.Backend{Status: be, Reader: be, Writer: be}, Config{}, nil)
				doc := `<?xml version="1.0"?>` + tc.doctype + `<e:Envelope xmlns:e="` + ns + `"><e:Body>` + tc.body + `</e:Body></e:Envelope>`
				if name == "after the root" {
					doc += `<!DOCTYPE Envelope>`
				}
				resp := doPostSOAP(h, doc)
				raw := readBody(t, resp)
				if resp.StatusCode != http.StatusInternalServerError {
					t.Errorf("status %d, want 500\n%s", resp.StatusCode, raw)
				}
				code := map[string]string{"1.1": "Client<", "1.2": "Sender<"}[version]
				if !strings.Contains(raw, ns) || !strings.Contains(raw, code) || !strings.Contains(raw, "document type declaration") {
					t.Errorf("want a SOAP %s fault of the sender that names the document type declaration:\n%s", version, raw)
				}
				if strings.Contains(raw, "EXPANDED") || strings.Contains(raw, "TOPSECRET") {
					t.Errorf("an entity was expanded:\n%s", raw)
				}
				if n := calls.Load(); n != 0 {
					t.Errorf("%d backend calls for a refused request", n)
				}
			})
		}
	}
}
