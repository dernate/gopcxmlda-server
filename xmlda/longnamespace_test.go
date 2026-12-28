package xmlda

import (
	"encoding/xml"
	"io"
	"math/rand/v2"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/dernate/gopcxmlda-server/internal/valuecheck"
)

// TestLongNamespace_IsNotReadForEveryValue: without a limit on identifiers,
// all values of a request can have a type in one namespace whose name is
// megabytes long. Each one read that name, to check and to look up the type,
// so that a request of 4 MiB took from 30 seconds to over two minutes. It
// counts steps (see valuecheck.Steps) instead of measuring time.
func TestLongNamespace_IsNotReadForEveryValue(t *testing.T) {
	const n, length = 200, 50_000
	array := func(elem string) string {
		return `<Items><Value xsi:type="ArrayOfAnyType">` + strings.Repeat(elem, n) + `</Value></Items>`
	}
	for name, items := range map[string]string{
		"vendor type":          strings.Repeat(`<Items><Value xsi:type="q:t">1</Value></Items>`, n),
		"nil":                  strings.Repeat(`<Items><Value xsi:type="q:t" xsi:nil="true"/></Items>`, n),
		"QName":                strings.Repeat(`<Items><Value xsi:type="xsd:QName">q:t</Value></Items>`, n),
		"qualifier":            strings.Repeat(`<Items ValueTypeQualifier="q:t"><Value xsi:type="xsd:string">1</Value></Items>`, n),
		"array of vendor type": array(`<anyType xsi:type="q:t">1</anyType>`),
		"array of QName":       array(`<anyType xsi:type="xsd:QName">q:t</anyType>`),
	} {
		t.Run(name, func(t *testing.T) {
			total := 0
			count := func(n int) { total += n }
			valuecheck.Steps.Store(&count)
			defer valuecheck.Steps.Store(nil)
			doc, err := NewDocumentWithLimits([]byte(`<ItemList xmlns="`+Namespace+`" xmlns:xsd="`+XSDNamespace+`" xmlns:xsi="`+XSINamespace+
				`" xmlns:q="`+strings.Repeat("n", length)+`">`+items+`</ItemList>`), DocumentLimits{})
			if err != nil {
				t.Fatal(err)
			}
			var list struct {
				Items []ItemValue `xml:"Items"`
			}
			if err := doc.Decode(&list); err != nil {
				t.Fatal(err)
			}
			for _, it := range list.Items {
				if it.DecodeErr != nil || it.Value == nil {
					t.Fatalf("not decoded: %v", it.DecodeErr)
				}
				// A backend may keep the value, and the server checks what
				// it returns.
				if err := it.Value.CheckEncodable(); err != nil {
					t.Fatal(err)
				}
			}
			if limit := 2*length + n*1000; total > limit {
				t.Errorf("%d steps for %d values and a namespace name of %d bytes, want at most %d", total, n, length, limit)
			}
		})
	}
}

// TestDecodedNamespace_IsPossibleText is what longNamespaceOK relies on.
func TestDecodedNamespace_IsPossibleText(t *testing.T) {
	long := strings.Repeat("n", DefaultMaxNamespaceLength+1)
	for _, bad := range []string{"\x01", "&#1;", "&#xFFFE;", "\uffff", "\xff", "\xed\xa0\x80"} {
		doc, err := NewDocumentWithLimits([]byte(`<Value xmlns:xsi="`+XSINamespace+`" xmlns:q="`+long+bad+`" xsi:type="q:t"/>`), DocumentLimits{})
		if err != nil {
			continue
		}
		var v Value
		if err := doc.Decode(into(&v)); err == nil && !ValidText(v.TypeName().Space) {
			t.Errorf("%q got into a namespace name", bad)
		}
	}
	// Made by an application, such a name is still refused.
	v := NewNil(QName{Space: long + "\x01", Local: "t"})
	if v.CheckEncodable() == nil || xml.NewEncoder(io.Discard).Encode(ValueElement{Value: v}) == nil {
		t.Error("a type in an impossible namespace can be encoded")
	}
}

// TestLongNamespace_OfAQNameIsAURI: it is not read for each value, but it is
// read, wherever it is declared.
func TestLongNamespace_OfAQNameIsAURI(t *testing.T) {
	uri := "urn:" + strings.Repeat("n", DefaultMaxNamespaceLength)
	bad := uri + "%zz"
	value := func(declaration string) string {
		return `<anyType ` + declaration + ` xsi:type="xsd:QName">q:t</anyType>`
	}
	for name, tc := range map[string]struct {
		outer, elements string
		ok              bool
	}{
		"outside":              {uri, value(""), true},
		"bad outside":          {bad, value(""), false},
		"on the element":       {bad, value(`xmlns:q="` + uri + `"`), true},
		"bad on the element":   {uri, value(`xmlns:q="` + bad + `"`), false},
		"after the element":    {uri, value(`xmlns:q="urn:x"`) + value(""), true},
		"bad after an element": {bad, value(`xmlns:q="urn:x"`) + value(""), false},
	} {
		doc, err := NewDocumentWithLimits([]byte(`<Value xmlns="`+Namespace+`" xmlns:xsd="`+XSDNamespace+`" xmlns:xsi="`+XSINamespace+
			`" xmlns:q="`+tc.outer+`" xsi:type="ArrayOfAnyType">`+tc.elements+`</Value>`), DocumentLimits{})
		if err != nil {
			t.Fatal(err)
		}
		var v Value
		if err := doc.Decode(into(&v)); (err == nil) != tc.ok {
			t.Errorf("%s: %v, accepted should be %v", name, err, tc.ok)
		}
	}
}

// TestValidText_IsWhatXMLAllows compares it with the plain definition, for
// texts in which every kind of character comes at every offset.
func TestValidText_IsWhatXMLAllows(t *testing.T) {
	plain := func(s string) bool {
		for _, r := range s {
			if r < 0x20 && r != '\t' && r != '\n' && r != '\r' || r == 0xFFFE || r == 0xFFFF {
				return false
			}
		}
		return utf8.ValidString(s)
	}
	pieces := []string{"a", "a", "a", "a", " ", "~", "\x7f", "\t", "\n", "é", "€", "😀", "\ufffd", "\x1f", "\x00", "\x80", "\xff", "\ufffe", "\xe2\x82"}
	rnd := rand.New(rand.NewPCG(1, 2))
	valid := 0
	for range 200_000 {
		var b strings.Builder
		usable := len(pieces)
		if rnd.IntN(2) == 0 {
			usable = 13 // only the valid ones
		}
		for range rnd.IntN(24) {
			b.WriteString(pieces[rnd.IntN(usable)])
		}
		s := b.String()
		if got, want := ValidText(s), plain(s); got != want {
			t.Fatalf("ValidText(%q) = %v", s, got)
		} else if got {
			valid++
		}
	}
	if valid < 50_000 || valid > 150_000 {
		t.Errorf("%d of 200000 texts were valid, too few of one kind", valid)
	}
}
