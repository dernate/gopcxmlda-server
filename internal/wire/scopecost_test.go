package wire

import (
	"fmt"
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/internal/valuecheck"
)

// repeatf concatenates format for 0..n-1.
func repeatf(n int, format string) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, format, i)
	}
	return b.String()
}

// TestScopeCost_IsLinear pins that no request makes the namespace handling
// do more than a fixed amount of work per declaration and per use, apart
// from a binary search. Each shape has n of one and n of the other, which
// used to cost n*n steps: seconds to minutes of CPU for one request below
// the body limit, spent before any limit on items applies.
//
// It counts steps (see valuecheck.Steps) instead of measuring time, so it does
// not depend on the machine.
func TestScopeCost_IsLinear(t *testing.T) {
	const n = 1000
	// A binary search among n entries takes 10 steps.
	const limit = 40 * n
	items := repeatf(n, `<Items ItemName="i%d" ReqType="a:b"/>`)
	doc := func(attrs, content string) string {
		return `<ItemList xmlns:xsi="` + XSINamespace + `" xmlns:v="urn:v" ` + attrs + `>` + content + `</ItemList>`
	}
	for name, tc := range map[string]struct {
		doc     string
		refused bool
	}{
		"one prefix, repeated on one element": {
			doc: doc("", `<Items `+strings.Repeat(`xmlns:a="" `, n)+`/>`+items), refused: true},
		"one prefix, on many siblings": {
			doc: doc("", strings.Repeat(`<Items xmlns:a="urn:a"/>`, n)+items)},
		"one prefix, on nested elements": {
			doc: doc("", strings.Repeat(`<x xmlns:a="urn:a">`, 60)+strings.Repeat(`</x>`, 60)+items)},
		"one prefix, nested in many siblings": {
			doc: doc(`xmlns:a="urn:a"`, strings.Repeat(`<x xmlns:a="u"><x xmlns:a="u"/></x>`, n)+items)},
		// A search from the end of a prefix's declarations is fast only
		// for uses that come after all of them.
		"one prefix, declared again after its uses": {
			doc: doc(`xmlns:a="urn:a"`, items+strings.Repeat(`<Items xmlns:a="urn:b"/>`, n))},
		"many prefixes on the root": {
			doc: doc(repeatf(n, `xmlns:p%d="u" `)+`xmlns:a="urn:a"`, items)},
		"many prefixes, each used once": {
			doc: doc(repeatf(n, `xmlns:p%d="u" `), repeatf(n, `<Items ReqType="p%d:b"/>`))},
		"many prefixes in a vendor's value": {
			doc: doc("", `<Items><Value xsi:type="v:T" `+repeatf(n, `xmlns:p%d="u" `)+`>`+repeatf(n, `<p%d:a/>`)+`</Value></Items>`)},
		"many prefixes around a vendor's value": {
			doc: doc(repeatf(n, `xmlns:p%d="u" `), `<Items><Value xsi:type="v:T">`+repeatf(n, `<p%d:a/>`)+`</Value></Items>`)},
		"many values in an item with many prefixes": {
			doc: doc("", `<Items ValueTypeQualifier="a:b" `+repeatf(n, `xmlns:p%d="u" `)+`>`+strings.Repeat(`<Value/>`, n)+`</Items>`)},
	} {
		t.Run(name, func(t *testing.T) {
			total := 0
			count := func(n int) { total += n }
			valuecheck.Steps.Store(&count)
			defer valuecheck.Steps.Store(nil)

			var values struct {
				Items []ItemValue `xml:"Items"`
			}
			var requests struct {
				Items []ReadRequestItem `xml:"Items"`
			}
			d, err := NewDocument([]byte(tc.doc))
			if err == nil {
				if err := d.Decode(&requests); err != nil {
					t.Fatalf("decode as requests: %v", err)
				}
				if err := d.Decode(&values); err != nil {
					t.Fatalf("decode as values: %v", err)
				}
				for _, it := range values.Items {
					if it.Value != nil {
						encodeInResponse(t, *it.Value)
					}
				}
			}
			if (err != nil) != tc.refused {
				t.Errorf("NewDocument: %v, want an error: %v", err, tc.refused)
			}
			if total > limit {
				t.Errorf("%d steps for a document of %d bytes, want at most %d", total, len(tc.doc), limit)
			}
		})
	}
}

// TestDuplicateAttributes_MakeTheDocumentMalformed pins that a start tag
// with two attributes of the same name is an error of the document, as it
// is by XML 1.0 §3.1 and, for names that are only equal once their
// prefixes are resolved, by Namespaces in XML 1.0 §6.3. encoding/xml
// accepts both, and which of the two attributes then counted depended on
// the code that read them.
func TestDuplicateAttributes_MakeTheDocumentMalformed(t *testing.T) {
	many := repeatf(50, `k%d="v" `)
	for _, tag := range []string{
		`<a k="1" k="2"/>`,
		`<a xmlns:p="urn:x" xmlns:p="urn:y"/>`,
		`<a xmlns:p="urn:x" xmlns:p="urn:x"/>`,
		`<a xmlns="urn:x" xmlns="urn:y"/>`,
		`<a xmlns:p="urn:x" xmlns:q="urn:x" p:k="1" q:k="2"/>`,
		`<a xmlns:p="urn:v" p:k="1" v:k="2"/>`,
		`<a ` + many + `k3="again"/>`,
	} {
		if _, err := NewDocument([]byte(`<W xmlns:v="urn:v">` + tag + `</W>`)); err == nil {
			t.Errorf("%s was accepted", tag)
		}
	}
	for _, tag := range []string{
		`<a k="1" v:k="2" K="3"/>`,
		`<a xmlns:k="urn:x" k="1" k:k="2"/>`,
		`<a xmlns:p="urn:x" xmlns:q="urn:x" p:k="1" q:l="2"/>`,
		`<a ` + many + `/>`,
	} {
		if _, err := NewDocument([]byte(`<W xmlns:v="urn:v">` + tag + `</W>`)); err != nil {
			t.Errorf("%s was refused: %v", tag, err)
		}
	}
}
