package server

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/internal/soap"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestInvalidUTF8_IsRefused: a byte sequence that is illegal in the encoding of
// a document is a fatal error (XML 1.0 §4.3.3), wherever it stands.
// encoding/xml looks at character data and names only.
func TestInvalidUTF8_IsRefused(t *testing.T) {
	const bad = "\x80"
	for name, place := range map[string]struct{ before, attr, content, after string }{
		"comment before the root":     {before: "<!-- " + bad + " -->"},
		"instruction before the root": {before: "<?A " + bad + "?>"},
		"comment in a value":          {content: "a<!--" + bad + "-->b"},
		"instruction in a value":      {content: "a<?x " + bad + "?>b"},
		"comment behind the root":     {after: "<!--" + bad + "-->"},
		"attribute value":             {attr: bad},
		"element content":             {content: bad},
		"CDATA section":               {content: "<![CDATA[" + bad + "]]>"},
		"a character cut off":         {content: "<!--\xe2\x82-->"},
		"an encoded surrogate":        {content: "<!--\xed\xa0\x80-->"},
	} {
		for version, ns := range map[string]string{"1.1": soap.NS11, "1.2": soap.NS12} {
			t.Run(name+"/"+version, func(t *testing.T) {
				calls := &atomic.Int64{}
				be := calledBackend{calls}
				h := newTestHandler(t, backend.Backend{Status: be, Reader: be, Writer: be}, Config{}, nil)
				resp := doPostSOAP(h, utf8Request(ns, place.before, place.attr, place.content, place.after))
				raw := readBody(t, resp)
				if resp.StatusCode != http.StatusInternalServerError || !strings.Contains(raw, "malformed request: ") {
					t.Errorf("status %d, want 500 and a malformed request\n%s", resp.StatusCode, raw)
				}
				if n := calls.Load(); n != 0 {
					t.Errorf("%d backend calls for a refused request", n)
				}
			})
		}
	}
}

// TestInvalidUTF8_WhatIsValidPasses: U+FFFD that stands in the text is a
// character like any other, a byte-order mark is allowed, and what comes in
// another encoding is converted.
func TestInvalidUTF8_WhatIsValidPasses(t *testing.T) {
	const fffd = "\uFFFD"
	plain := utf8Request(soap.NS11, "<!--"+fffd+"-->", fffd, fffd+"<!--"+fffd+"--><?x "+fffd+"?>", "")
	for name, doc := range map[string]string{
		"U+FFFD":            plain,
		"byte-order mark":   "\xef\xbb\xbf" + plain,
		"ISO-8859-1, bytes": `<?xml version="1.0" encoding="ISO-8859-1"?>` + utf8Request(soap.NS11, "<!--\x80-->", "\xfc", "\xfc<?x \x80?>", ""),
	} {
		calls := &atomic.Int64{}
		be := calledBackend{calls}
		h := newTestHandler(t, backend.Backend{Status: be, Reader: be, Writer: be}, Config{}, nil)
		resp := doPost(h, doc, "text/xml") // no charset to contradict a declaration
		if raw := readBody(t, resp); resp.StatusCode != http.StatusOK || calls.Load() == 0 {
			t.Errorf("%s: status %d\n%s", name, resp.StatusCode, raw)
		}
	}
}

// utf8Request is a Write with what is given at these places.
func utf8Request(ns, before, attr, content, after string) string {
	return before + `<e:Envelope xmlns:e="` + ns + `"><e:Body><Write xmlns="` + xmlda.Namespace + `" xmlns:xsd="` +
		xmlda.XSDNamespace + `" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance"><ItemList><Items ItemName="A" ClientItemHandle="` +
		attr + `"><Value xsi:type="xsd:string">` + content + `</Value></Items></ItemList></Write></e:Body></e:Envelope>` + after
}
