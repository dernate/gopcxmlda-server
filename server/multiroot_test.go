package server

import (
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestServeHTTP_ContentAfterTheEnvelope pins that a request is ONE XML
// document (XML 1.0 §2.1: "There is exactly one element, called the root").
// The operation was picked up from any root of the byte stream while the
// typed decode reads the first one only, so an empty Envelope followed by
// something that looks like a request ran a handler without a payload: a
// nil dereference, logged as a panic and answered as the server's fault.
//
// Two attributes of one name are the same kind of error (§3.1), reported
// the same way: encoding/xml accepts them too.
func TestServeHTTP_ContentAfterTheEnvelope(t *testing.T) {
	be, _, reader := newMinimalBackend()
	reader.Set(backend.ItemRef{ItemName: "Item1"}, xmlda.NewInt32(1))
	h := newTestHandler(t, be, Config{}, clock.Real{})

	valid := readRequestBody([]string{"Item1"})
	emptyEnvelope := soapEnvelopeOpen + soapEnvelopeClose

	for name, body := range map[string]string{
		"operation in a later root": emptyEnvelope + `<x><Body><Read xmlns="` + xmlda.Namespace + `"/></Body></x>`,
		"second envelope":           emptyEnvelope + valid,
		"junk element":              valid + `<junk/>`,
		"junk text":                 valid + `junk`,
		"text before the envelope":  `junk` + valid,
		"CDATA after the envelope":  valid + `<![CDATA[x]]>`,
		"duplicate attribute":       strings.Replace(valid, `ItemName="Item1"`, `ItemName="Item1" ItemName="Item2"`, 1),
		"no element at all":         `<!-- nothing -->`,
		"empty body":                ``,
	} {
		t.Run(name, func(t *testing.T) {
			f := decodeFault(t, postSOAP(t, h, body))
			if f == nil || f.Code.Local != "Client" {
				t.Fatalf("got fault %+v, want one with the SOAP Client code", f)
			}
			if strings.Contains(f.Text, "panic") {
				t.Errorf("fault text reports a panic: %q", f.Text)
			}
		})
	}

	for name, body := range map[string]string{
		"whitespace, comment and PI after":  valid + "\r\n <!-- c --> <?pi data?>\n",
		"whitespace, comment and PI before": "\n<!-- c --><?pi data?>\n" + valid,
		"byte-order mark":                   "\uFEFF" + valid,
		"byte-order mark and declaration":   "\uFEFF" + `<?xml version="1.0" encoding="UTF-8"?>` + valid,
	} {
		t.Run(name, func(t *testing.T) {
			got := decodeResponse[xmlda.ReadResponse](t, postSOAP(t, h, body))
			if len(got.RItemList.Items) != 1 || got.RItemList.Items[0].Value == nil {
				t.Errorf("the request was not served: %+v", got.RItemList.Items)
			}
		})
	}
}
