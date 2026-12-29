package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/internal/soap"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestFaultVersion_OneRule checks every kind of refusal against this rule:
// "The fault is in the SOAP version of the request's Envelope if the root
// element can be made out and is an Envelope the server would process — in the
// SOAP 1.1 namespace, in the SOAP 1.2 namespace, or without a namespace (which
// the server takes for SOAP 1.1). In every other case it is in the version of
// the media type: application/soap+xml gives SOAP 1.2, anything else, or none,
// SOAP 1.1." A request that is processed is answered in the version of its
// Envelope.
func TestFaultVersion_OneRule(t *testing.T) {
	body := func(prefix string) string {
		return "<" + prefix + `Body><GetStatus xmlns="` + xmlda.Namespace + `"/></` + prefix + "Body>"
	}
	envelope := func(ns string) string {
		return `<e:Envelope xmlns:e="` + ns + `">` + body("e:") + "</e:Envelope>"
	}
	// own is the version the root element gives, "" if it gives none.
	roots := []struct{ name, doc, own string }{
		{"SOAP 1.1", envelope(soap.NS11), soap.NS11},
		{"SOAP 1.2", envelope(soap.NS12), soap.NS12},
		{"no namespace", "<Envelope>" + body("") + "</Envelope>", soap.NS11},
		{"foreign namespace", envelope("urn:x"), ""},
		{"foo", "<foo/>", ""},
		// A namespace of SOAP does not make an Envelope of another element.
		{"no Envelope, SOAP 1.2", `<e:foo xmlns:e="` + soap.NS12 + `">` + body("e:") + "</e:foo>", ""},
		// Its namespace is undefined, which is not the same as none.
		{"undeclared prefix", "<S:Envelope>" + body("S:") + "</S:Envelope>", ""},
		{"none", "", ""},
		{"unclosed", `<e:Envelope xmlns:e="` + soap.NS12 + `"><e:Body>`, soap.NS12},
		{"unfinished tag", `<e:Envelope xmlns:e="` + soap.NS12 + `"`, ""},
	}
	prologs := map[string]string{
		"none":        "",
		"declaration": `<?xml version="1.0" encoding="utf-8"?>`,
		"comment":     "<!-- " + soap.NS12 + " -->",
		"DOCTYPE":     `<!DOCTYPE e [<!ENTITY a "]>"> <!-- ] > -->]>`,
		// Neither is well-formed here, as XML writes DOCTYPE in capitals (XML 1.0
		// §2.8). The server passes over them, and finds the root behind.
		"doctype": `<!doctype e>`,
		"ELEMENT": `<!ELEMENT a ANY>`,
	}
	const padding = "<!--                                                                                                    -->"
	kinds := []struct {
		name string
		// parameters of the Content-Type, a declaration in place of the
		// prolog's, and what follows the document.
		parameters, declaration, after string
		config                         Config
		prepare                        func(*Handler)
		// nothing of the request is read.
		unread bool
	}{
		{name: "none"},
		{name: "header unreadable", parameters: `; charset="utf-8`},
		{name: "header extended", parameters: `; charset*=utf-8''utf-8`},
		{name: "charset unknown", parameters: "; charset=koi8-r"},
		{name: "declared encoding unknown", declaration: `<?xml version="1.0" encoding="koi8-r"?>`},
		{name: "declaration malformed", declaration: `<?xml version="1.0" encoding=x?>`},
		{name: "illegal bytes", after: "<!--\xff-->"},
		{name: "not well-formed", after: "<"},
		{name: "too large", after: padding + padding + padding, config: Config{MaxRequestBodyBytes: 250}},
		// What the elements would take decoded is more than a request may
		// hold without drawing on the budget, which is all taken.
		{name: "no memory", after: strings.Repeat("<a/>", 1000), prepare: func(h *Handler) {
			h.memory.take(h.memory.limit)
		}},
		{name: "no slot", config: Config{MaxConcurrentRequests: 1, MaxConcurrentPolledRefresh: -1}, unread: true,
			prepare: func(h *Handler) { h.acquireRequestSlot() }},
	}
	for _, kind := range kinds {
		t.Run(kind.name, func(t *testing.T) {
			h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: newTestReader()}, kind.config, nil)
			if kind.prepare != nil {
				kind.prepare(h)
			}
			for _, root := range roots {
				for _, media := range []string{"text/xml", "application/soap+xml", "application/xml", ""} {
					if media == "" && kind.parameters != "" {
						continue // parameters need a media type
					}
					for prolog, before := range prologs {
						if kind.declaration != "" {
							if prolog == "declaration" {
								continue
							}
							before = kind.declaration + before
						}
						declared := prolog == "DOCTYPE" || prolog == "doctype" || prolog == "ELEMENT"
						want := root.own
						if want == "" || kind.unread {
							want = soap.NS11
							if media == "application/soap+xml" {
								want = soap.NS12
							}
						}
						r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(before+root.doc+kind.after))
						if media != "" {
							r.Header.Set("Content-Type", media+kind.parameters)
						}
						w := httptest.NewRecorder()
						h.ServeHTTP(w, r)
						reply := w.Body.String()
						name := fmt.Sprintf("root %s, %q, prolog %s", root.name, media, prolog)
						wantType := "text/xml; charset=utf-8"
						if want == soap.NS12 {
							wantType = "application/soap+xml; charset=utf-8"
						}
						got := w.Header().Get("Content-Type")
						if got != wantType || !strings.Contains(reply, `="`+want+`"`) {
							t.Errorf("%s: %d %s, want %s\n%.600s", name, w.Code, got, want, reply)
						}
						processed := kind.name == "none" && root.own != "" && root.name != "unclosed" && !declared
						if processed != (w.Code == http.StatusOK) {
							t.Errorf("%s: status %d\n%.600s", name, w.Code, reply)
						}
					}
				}
			}
		})
	}
}

// TestFaultVersion_NoSlotForTheOperation: the slot of an operation is taken
// once the request has been read. A root that is no Envelope gets the version of
// the media type there, too.
func TestFaultVersion_NoSlotForTheOperation(t *testing.T) {
	h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: newTestReader()}, Config{MaxConcurrentPolledRefresh: 1}, nil)
	h.acquireOperationSlot("SubscriptionPolledRefresh")
	r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(
		`<foo><Body><SubscriptionPolledRefresh xmlns="`+xmlda.Namespace+`"/></Body></foo>`))
	r.Header.Set("Content-Type", "application/soap+xml")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if got := w.Header().Get("Content-Type"); got != "application/soap+xml; charset=utf-8" || !strings.Contains(w.Body.String(), "E_OUTOFMEMORY") {
		t.Errorf("got %s, want a SOAP 1.2 fault for the lack of a slot\n%s", got, w.Body)
	}
}

// TestFaultVersion_TextBeforeRoot: neither a CDATA section nor a character
// reference may stand before the root element (XML 1.0 §2.8), so the root
// cannot be made out behind one, and the media type decides for the refusals
// made up to the end of the scan of the document. That holds for an empty or
// blank one, too, although a request with no other fault is processed.
func TestFaultVersion_TextBeforeRoot(t *testing.T) {
	doc := `<e:Envelope xmlns:e="` + soap.NS11 + `"><e:Body><GetStatus xmlns="` + xmlda.Namespace + `"/></e:Body></e:Envelope>`
	for name, section := range map[string]string{"empty": "<![CDATA[]]>", "blank": "<![CDATA[ ]]>", "text": "<![CDATA[x]]>", "character reference": "&#32;"} {
		for refusal, tc := range map[string]struct {
			parameters string
			config     Config
			after      string
		}{
			"header":    {parameters: `; charset="utf-8`},
			"too large": {config: Config{MaxRequestBodyBytes: 250}, after: strings.Repeat(" ", 300)},
			"encoding":  {parameters: "; charset=koi8-r"},
		} {
			t.Run(name+", "+refusal, func(t *testing.T) {
				h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: newTestReader()}, tc.config, nil)
				r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(section+doc+tc.after))
				r.Header.Set("Content-Type", "application/soap+xml"+tc.parameters)
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				got := w.Header().Get("Content-Type")
				if w.Code != http.StatusInternalServerError || got != "application/soap+xml; charset=utf-8" {
					t.Errorf("status %d, %s, want a SOAP 1.2 fault\n%s", w.Code, got, w.Body)
				}
			})
		}
	}
}
