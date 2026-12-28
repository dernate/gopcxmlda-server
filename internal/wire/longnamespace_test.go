package wire

import (
	"encoding/xml"
	"io"
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/internal/valuecheck"
	"github.com/dernate/gopcxmlda-server/xmlda"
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
			doc, err := NewDocumentWithLimits([]byte(`<ItemList xmlns="`+xmlda.Namespace+`" xmlns:xsd="`+xmlda.XSDNamespace+`" xmlns:xsi="`+XSINamespace+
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
		var v xmlda.Value
		if err := doc.Decode(into(&v)); err == nil && !xmlda.ValidText(v.TypeName().Space) {
			t.Errorf("%q got into a namespace name", bad)
		}
	}
	// Made by an application, such a name is still refused.
	v := xmlda.NewNil(xmlda.QName{Space: long + "\x01", Local: "t"})
	if v.CheckEncodable() == nil || xml.NewEncoder(io.Discard).Encode(ValueElement{Value: v}) == nil {
		t.Error("a type in an impossible namespace can be encoded")
	}
}

// TestLongNamespace_OfAVendorTypeIsAURI: the same for a value of a vendor's type
// and for what its content uses.
func TestLongNamespace_OfAVendorTypeIsAURI(t *testing.T) {
	uri := "urn:" + strings.Repeat("n", DefaultMaxNamespaceLength)
	for _, content := range []string{` xsi:type="q:T">1`, ` xsi:type=" q:T " xsi:nil="1">`, ` xsi:type="v:T"><q:a/>`, ` xsi:type="v:T"><a xsi:type="q:x"/>`} {
		for _, tc := range []struct {
			outer, inner string
			ok           bool
		}{
			{uri, "", true}, {uri + "%zz", "", false}, {uri + "}", "", false},
			{uri + "}", ` xmlns:q="` + uri + `"`, true}, {uri, ` xmlns:q="` + uri + `}"`, false},
		} {
			doc, err := NewDocumentWithLimits([]byte(`<a xmlns:v="urn:v" xmlns:xsi="`+XSINamespace+`" xmlns:q="`+tc.outer+`"><Value`+tc.inner+content+`</Value></a>`), DocumentLimits{})
			if err != nil {
				t.Fatal(err)
			}
			var got struct{ Value ValueElement }
			if err := doc.Decode(&got); (err == nil) != tc.ok {
				t.Errorf("%s: declared as ...%s and ...%s: %v, accepted should be %v", content, tc.outer[len(uri)-3:], tc.inner[max(0, len(tc.inner)-3):], err, tc.ok)
			}
		}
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
		doc, err := NewDocumentWithLimits([]byte(`<Value xmlns="`+xmlda.Namespace+`" xmlns:xsd="`+xmlda.XSDNamespace+`" xmlns:xsi="`+XSINamespace+
			`" xmlns:q="`+tc.outer+`" xsi:type="ArrayOfAnyType">`+tc.elements+`</Value>`), DocumentLimits{})
		if err != nil {
			t.Fatal(err)
		}
		var v xmlda.Value
		if err := doc.Decode(into(&v)); (err == nil) != tc.ok {
			t.Errorf("%s: %v, accepted should be %v", name, err, tc.ok)
		}
	}
}
