package xmlda

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"
)

// checkNamespaceWellFormed is the check encoding/xml does not make: names
// are unique per element, as written and once their prefixes are resolved,
// every prefix is bound, and none of the reserved names is redefined
// (Namespaces in XML 1.0 §3, §5 and §6.3).
func checkNamespaceWellFormed(doc []byte) error {
	const xmlnsURI = "http://www.w3.org/2000/xmlns/"
	d := xml.NewDecoder(bytes.NewReader(doc))
	scopes := []map[string]string{{"xml": xmlNamespace}}
	for {
		tok, err := d.RawToken()
		if errors.Is(err, io.EOF) {
			if len(scopes) != 1 {
				return errors.New("unclosed element")
			}
			return nil
		}
		if err != nil {
			return err
		}
		switch tok := tok.(type) {
		case xml.EndElement:
			scopes = scopes[:len(scopes)-1]
		case xml.StartElement:
			scope := map[string]string{}
			for p, uri := range scopes[len(scopes)-1] {
				scope[p] = uri
			}
			seen := map[xml.Name]bool{}
			for _, a := range tok.Attr {
				if seen[a.Name] {
					return fmt.Errorf("<%s>: duplicate attribute %v", tok.Name.Local, a.Name)
				}
				seen[a.Name] = true
				if a.Name.Space == "xmlns" {
					if a.Value == "" || a.Value == xmlnsURI || (a.Value == xmlNamespace) != (a.Name.Local == "xml") {
						return fmt.Errorf("illegal declaration of %q as %q", a.Name.Local, a.Value)
					}
					scope[a.Name.Local] = a.Value
				}
			}
			names := []xml.Name{tok.Name}
			for _, a := range tok.Attr {
				names = append(names, a.Name)
			}
			expanded := map[xml.Name]bool{}
			for i, n := range names {
				if strings.Contains(n.Local, ":") {
					return fmt.Errorf("%q is no qualified name", n.Local)
				}
				if n.Space == "" || n.Space == "xmlns" {
					continue
				}
				uri, ok := scope[n.Space]
				if !ok {
					return fmt.Errorf("unbound prefix %q", n.Space)
				}
				if i == 0 {
					continue
				}
				if e := (xml.Name{Space: uri, Local: n.Local}); expanded[e] {
					return fmt.Errorf("duplicate attribute %v", e)
				} else {
					expanded[e] = true
				}
			}
			scopes = append(scopes, scope)
		}
	}
}

// vendorItem wraps content in an item whose Value declares a vendor type.
func vendorItem(valueAttrs, content string) string {
	return `<Wrap xmlns:xsi="` + XSINamespace + `" xmlns:v="urn:v">` +
		`<Items xmlns:elsewhere="urn:elsewhere"/>` +
		`<Items ItemName="i"><Value xsi:type="v:T" ` + valueAttrs + `>` + content + `</Value></Items></Wrap>`
}

func decodeVendorItem(t *testing.T, doc string) ItemValue {
	t.Helper()
	var got scopedItems
	if err := Decode([]byte(doc), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return got.Items[len(got.Items)-1]
}

// encodeInResponse encodes v the way a response does: below an element
// that binds the conventional prefixes, which v's own content may rebind.
func encodeInResponse(t *testing.T, v Value) string {
	t.Helper()
	var buf bytes.Buffer
	e := xml.NewEncoder(&buf)
	defer DeclareAncestorNamespaces(e, ResponseNamespaces())()
	if err := e.EncodeElement(v, xml.StartElement{Name: xml.Name{Local: "Value"}}); err != nil {
		t.Fatalf("encode: %v", err)
	}
	return `<R xmlns="` + Namespace + `" xmlns:opc="` + Namespace + `" xmlns:xsd="` + XSDNamespace +
		`" xmlns:xsi="` + XSINamespace + `">` + buf.String() + `</R>`
}

// TestRawValue_AcceptedContentIsReemittedWellFormed pins that a vendor
// value this package accepts is well-formed, with respect to namespaces
// too, when it is sent back — and still says the same. One client's value
// ends up in other clients' responses, where a defect in it makes the
// whole document unreadable, healthy items included.
func TestRawValue_AcceptedContentIsReemittedWellFormed(t *testing.T) {
	for name, tc := range map[string]struct{ attrs, content, want string }{
		"xml:lang":                     {"", `<a xml:lang="de"/>`, `<a xml:lang="de"></a>`},
		"two prefixes for one URI":     {"", `<a xmlns:p="urn:x" xmlns:q="urn:x" p:k="1" q:l="2"/>`, `p:k="1" q:l="2"`},
		"prefix from the Value":        {`xmlns:p="urn:p"`, `<p:a p:k="1"/>`, `<p:a p:k="1"></p:a>`},
		"prefix from an ancestor":      {"", `<v:a/>`, `<v:a></v:a>`},
		"prefix rebound in content":    {"", `<v:a/><b xmlns:v="urn:w"><v:a/></b><v:a/>`, `<v:a></v:a><b xmlns:v="urn:w"><v:a></v:a></b><v:a></v:a>`},
		"type prefix taken by content": {`xmlns:ext="urn:other"`, `<ext:a/>`, `<ext:a></ext:a>`},
		"xsi rebound by content":       {`xmlns:s="` + XSINamespace + `" xmlns:xsi="urn:other" s:type="v:T"`, `<xsi:a/>`, `<xsi:a></xsi:a>`},
		"xsi:type in content":          {`xmlns:s="` + XSDNamespace + `"`, `<a xsi:type="s:int">1</a>`, `<a xsi:type="s:int">1</a>`},
		"default namespace":            {"", `<a xmlns="urn:x"><b xmlns=""/></a>`, `<a xmlns="urn:x"><b xmlns=""></b></a>`},
		"text and escapes":             {"", `1 &lt; 2 <![CDATA[<&>]]>`, `1 &lt; 2 &lt;&amp;&gt;`},
	} {
		t.Run(name, func(t *testing.T) {
			doc := vendorItem(tc.attrs, tc.content)
			if strings.Contains(tc.attrs, "s:type=") {
				doc = strings.Replace(doc, `xsi:type="v:T" `, "", 1)
			}
			it := decodeVendorItem(t, doc)
			if it.DecodeErr != nil || it.Value == nil {
				t.Fatalf("legal content was refused: %v", it.DecodeErr)
			}
			out := encodeInResponse(t, *it.Value)
			if err := checkNamespaceWellFormed([]byte(out)); err != nil {
				t.Errorf("%v:\n%s", err, out)
			}
			if !strings.Contains(out, tc.want) {
				t.Errorf("content changed: want %s in\n%s", tc.want, out)
			}
			var back struct {
				Value Value `xml:"Value"`
			}
			if err := Decode([]byte(out), &back); err != nil {
				t.Fatalf("decoding the output: %v\n%s", err, out)
			}
			if want := (QName{"urn:v", "T"}); back.Value.TypeName() != want {
				t.Errorf("type became %v, want %v:\n%s", back.Value.TypeName(), want, out)
			}
			raw, _ := back.Value.Raw()
			orig, _ := it.Value.Raw()
			for p, uri := range orig.Namespaces {
				if raw.Namespaces[p] != uri {
					t.Errorf("prefix %q now means %q, want %q:\n%s", p, raw.Namespaces[p], uri, out)
				}
			}
		})
	}
}

// TestRawValue_UnrepresentableContentIsBadType pins the other half: what
// encoding/xml reads without complaint but no response could carry is
// refused for that one item.
func TestRawValue_UnrepresentableContentIsBadType(t *testing.T) {
	for name, tc := range map[string]struct{ attrs, content string }{
		"duplicate attribute":               {"", `<a k="1" k="2"/>`},
		"duplicate attribute, two prefixes": {"", `<a xmlns:p="urn:x" xmlns:q="urn:x" p:k="1" q:k="2"/>`},
		"duplicate, one prefix inherited":   {"", `<a xmlns:p="urn:v" p:k="1" v:k="2"/>`},
		"duplicate declaration":             {"", `<a xmlns:p="urn:x" xmlns:p="urn:y"/>`},
		"undeclared element prefix":         {"", `<nope:a/>`},
		"undeclared attribute prefix":       {"", `<a nope:k="1"/>`},
		"prefix of a preceding sibling":     {"", `<a xmlns:p="urn:x"/><p:b/>`},
		"prefix of another item":            {"", `<elsewhere:a/>`},
		"prefix bound to nothing":           {"", `<a xmlns:p=""/>`},
		"prefix bound to nothing on Value":  {`xmlns:p=""`, `<p:a/>`},
		"xml prefix rebound":                {"", `<a xmlns:xml="urn:x"/>`},
		"prefix for the xml namespace":      {"", `<a xmlns:p="` + xmlNamespace + `"/>`},
		"element prefix xmlns":              {"", `<xmlns:a/>`},
		"local name starting with a digit":  {"", `<v:1a/>`},
		"empty prefix":                      {"", `<:a/>`},
	} {
		t.Run(name, func(t *testing.T) {
			it := decodeVendorItem(t, vendorItem(tc.attrs, tc.content))
			if it.DecodeErr == nil || ItemResultIDFor(it.DecodeErr) != ErrBadType {
				t.Fatalf("DecodeErr = %v, want E_BADTYPE", it.DecodeErr)
			}
			if it.Value != nil {
				t.Error("the item carries a value although it was refused")
			}
		})
	}
	t.Run("type name", func(t *testing.T) {
		doc := strings.Replace(vendorItem("", "x"), `"v:T"`, `"v:no name"`, 1)
		if it := decodeVendorItem(t, doc); ItemResultIDFor(it.DecodeErr) != ErrBadType || it.DecodeErr == nil {
			t.Fatalf("DecodeErr = %v, want E_BADTYPE", it.DecodeErr)
		}
	})
}

// TestRawValue_ManyPrefixesStayLinear guards against looking each prefix
// up in the list of declarations: 40 000 of them, 1.3 MB of request, took
// about 5 s of CPU to decode and as much to send back.
func TestRawValue_ManyPrefixesStayLinear(t *testing.T) {
	measure := func(n int) time.Duration {
		var attrs, content strings.Builder
		for i := range n {
			fmt.Fprintf(&attrs, `xmlns:p%d="u" `, i)
			fmt.Fprintf(&content, `<p%d:a/>`, i)
		}
		doc := vendorItem(attrs.String(), content.String())
		best := time.Duration(1<<63 - 1)
		for range 3 {
			start := time.Now()
			it := decodeVendorItem(t, doc)
			if it.DecodeErr != nil {
				t.Fatalf("refused: %v", it.DecodeErr)
			}
			encodeInResponse(t, *it.Value)
			best = min(best, time.Since(start))
		}
		return best
	}
	// Compared with itself, not with the clock, so that a slow machine or
	// the race detector does not matter: eight times the input takes about
	// 8 times as long if the work is linear and 64 times if it is not.
	small, large := measure(5_000), measure(40_000)
	if large > 24*small {
		t.Errorf("40 000 prefixes took %v, 5 000 took %v: %.0f times as long for 8 times the input",
			large, small, float64(large)/float64(small))
	}
}

// FuzzRawValue checks the promise of rawvalue.go on arbitrary content: it
// is refused, or what comes back out is well-formed and says the same.
func FuzzRawValue(f *testing.F) {
	f.Add(`xmlns:p="urn:p"`, `<p:a xml:lang="de" k="1"/>text`)
	f.Add(`xmlns:ext="urn:x"`, `<a xmlns:p="urn:x" p:k="1" ext:l="2"><!-- c --><?pi x?></a>`)
	f.Add(``, `<a xmlns="urn:x" xsi:type="v:T"><b xmlns=""/></a>`)
	f.Fuzz(func(t *testing.T, attrs, content string) {
		var got scopedItems
		if Decode([]byte(vendorItem(attrs, content)), &got) != nil {
			return
		}
		for _, it := range got.Items {
			if it.Value == nil || !it.Value.IsUnknown() {
				continue
			}
			out := encodeInResponse(t, *it.Value)
			if err := checkNamespaceWellFormed([]byte(out)); err != nil {
				t.Fatalf("%v:\n%s", err, out)
			}
			var back struct {
				Value Value `xml:"Value"`
			}
			if err := Decode([]byte(out), &back); err != nil {
				t.Fatalf("decoding the output: %v\n%s", err, out)
			}
			if back.Value.TypeName() != it.Value.TypeName() {
				t.Fatalf("type became %v, want %v:\n%s", back.Value.TypeName(), it.Value.TypeName(), out)
			}
		}
	})
}
