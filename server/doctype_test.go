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
	} {
		for version, ns := range map[string]string{"1.1": soap.NS11, "1.2": soap.NS12} {
			t.Run(name+"/"+version, func(t *testing.T) {
				calls := &atomic.Int64{}
				be := calledBackend{calls}
				h := newTestHandler(t, backend.Backend{Status: be, Reader: be, Writer: be}, Config{}, nil)
				doc := `<?xml version="1.0"?>` + tc.doctype + `<e:Envelope xmlns:e="` + ns + `"><e:Body>` + tc.body + `</e:Body></e:Envelope>`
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

// TestMarkupDeclaration_IsRefused: inside or after the root element no "<!"
// construct but a comment and a CDATA section is well-formed (XML 1.0 §2.1,
// §2.8), and before it only a document type declaration is. encoding/xml lets
// them all pass, so wherever one stands the request is refused as a whole.
func TestMarkupDeclaration_IsRefused(t *testing.T) {
	const (
		doctype = "a document type declaration (DOCTYPE) is not allowed in a SOAP message"
		other   = "a markup declaration (&lt;!…&gt;) is not allowed in a SOAP message"
	)
	item := func(xsiType, value string) string {
		return `<Items ItemName="A"><Value xsi:type="` + xsiType + `">` + value + `</Value></Items>`
	}
	plain := item("xsd:string", "v")
	for name, tc := range map[string]struct {
		// What stands at the places of a request; %s of the text is the fault.
		prolog, inEnvelope, beforeOp, afterOp, items, trailer, want string
	}{
		"lower case before the root":                   {prolog: `<!doctype Envelope>`, want: doctype},
		"blank before DOCTYPE":                         {prolog: `<! DOCTYPE Envelope>`, want: other},
		"line end before DOCTYPE":                      {prolog: "<!\nDOCTYPE Envelope>", want: other},
		"ENTITY before the root":                       {prolog: `<!ENTITY e "x">`, want: other},
		"ELEMENT before the root":                      {prolog: `<!ELEMENT a ANY>`, want: other},
		"DOCTYPE, then a syntax error before the root": {prolog: `<!DOCTYPE Envelope> <a b="&nosuch;">`, want: doctype},
		"ENTITY, then a syntax error before the root":  {prolog: `<!ENTITY e "x"> <a b="&nosuch;">`, want: other},
		"in the Envelope":                              {inEnvelope: `<!DOCTYPE Envelope>`, want: other},
		"in the Body":                                  {beforeOp: `<!DOCTYPE Envelope>`, want: other},
		"behind the operation":                         {afterOp: `<!ENTITY e "x">`, want: other},
		"in the ItemList":                              {items: `<!DOCTYPE Envelope>` + plain, want: other},
		"in a string value":                            {items: item("xsd:string", "a<!DOCTYPE b>"), want: other},
		"in an anyType value":                          {items: item("xsd:anyType", `<x>a<!DOCTYPE y SYSTEM "file:///nosuch">b</x>`), want: other},
		"directly in an anyType value":                 {items: item("xsd:anyType", `a<!x>b`), want: other},
		"in a vendor value":                            {items: item("v:Struct", `<x><!DOCTYPE y></x>`), want: other},
		"behind the root":                              {trailer: `<!DOCTYPE Envelope>`, want: other},
	} {
		for version, ns := range map[string]string{"1.1": soap.NS11, "1.2": soap.NS12} {
			t.Run(name+"/"+version, func(t *testing.T) {
				items := tc.items
				if items == "" {
					items = plain
				}
				calls := &atomic.Int64{}
				be := calledBackend{calls}
				h := newTestHandler(t, backend.Backend{Status: be, Reader: be, Writer: be}, Config{}, nil)
				resp := doPostSOAP(h, tc.prolog+`<e:Envelope xmlns:e="`+ns+`">`+tc.inEnvelope+`<e:Body>`+tc.beforeOp+
					`<Write xmlns="`+xmlda.Namespace+`" xmlns:v="urn:v" xmlns:xsd="`+xmlda.XSDNamespace+`" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance"><ItemList>`+
					items+`</ItemList></Write>`+tc.afterOp+`</e:Body></e:Envelope>`+tc.trailer)
				raw := readBody(t, resp)
				// A fault before the root element is read is one of SOAP 1.1.
				if resp.StatusCode != http.StatusInternalServerError || !strings.Contains(raw, tc.want) {
					t.Errorf("status %d, want 500 and %q\n%s", resp.StatusCode, tc.want, raw)
				}
				if !strings.Contains(name, "syntax error") {
					code := map[string]string{"1.1": "Client<", "1.2": "Sender<"}[version]
					if !strings.Contains(raw, ns) || !strings.Contains(raw, code) {
						t.Errorf("want a SOAP %s fault of the sender:\n%s", version, raw)
					}
				}
				if n := calls.Load(); n != 0 {
					t.Errorf("%d backend calls for a refused request", n)
				}
			})
		}
	}
}

// TestMarkupDeclaration_LookalikesPass: "<!DOCTYPE" is only text in a CDATA
// section, in a comment, in a processing instruction and written as escaped
// characters.
func TestMarkupDeclaration_LookalikesPass(t *testing.T) {
	const lookalike = `<!DOCTYPE x [<!ENTITY y "z">]>`
	escaped := "&lt;!DOCTYPE x [&lt;!ENTITY y \"z\">]>"
	codes, got := writeValues(t,
		typed("string", "<![CDATA["+lookalike+"]]>"),
		typed("string", escaped),
		typed("string", "a<!-- "+lookalike+" -->b"),
		typed("string", "a<?x "+lookalike+"?>b"),
		`<!-- `+lookalike+` --><![CDATA[`+lookalike+`]]>`+typed("string", "c"),
		typed("anyType", "<x><![CDATA["+lookalike+"]]><!-- "+lookalike+" --></x>"),
	)
	for i, want := range []string{lookalike, lookalike, "ab", "ab", "c"} {
		if codes[i] != "" || got[i] == nil || !got[i].Equal(xmlda.NewString(want)) {
			t.Errorf("item %d: result %q, value %v, want %q", i, codes[i], got[i], want)
		}
	}
	if codes[5] != "" || got[5] == nil {
		t.Errorf("anyType: result %q, value %v", codes[5], got[5])
	}
	be := calledBackend{&atomic.Int64{}}
	h := newTestHandler(t, backend.Backend{Status: be, Reader: be}, Config{}, nil)
	resp := doPostSOAP(h, `<?xml version="1.0"?><!-- `+lookalike+` --><e:Envelope xmlns:e="`+soap.NS11+`"><!-- `+lookalike+
		` --><e:Body><Read xmlns="`+xmlda.Namespace+`"><ItemList><Items ItemName="A" ClientItemHandle="&lt;!DOCTYPE"/></ItemList></Read></e:Body></e:Envelope><!-- <!x> -->`)
	if raw := readBody(t, resp); resp.StatusCode != http.StatusOK || !strings.Contains(raw, `ClientItemHandle="&lt;!DOCTYPE"`) {
		t.Errorf("status %d\n%s", resp.StatusCode, raw)
	}
}
