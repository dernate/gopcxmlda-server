package wire

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/xmlda"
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
		`<Items ItemName="i"><own:Value xmlns:own="` + xmlda.Namespace + `" xsi:type="v:T" ` + valueAttrs + `>` + content + `</own:Value></Items></Wrap>`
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
func encodeInResponse(t *testing.T, v xmlda.Value) string {
	t.Helper()
	var buf bytes.Buffer
	e := xml.NewEncoder(&buf)
	defer DeclareAncestorNamespaces(e, ResponseNamespaces())()
	if err := e.EncodeElement(ValueElement{Value: v}, xml.StartElement{Name: xml.Name{Local: "Value"}}); err != nil {
		t.Fatalf("encode: %v", err)
	}
	return `<R xmlns="` + xmlda.Namespace + `" xmlns:opc="` + xmlda.Namespace + `" xmlns:xsd="` + xmlda.XSDNamespace +
		`" xmlns:xsi="` + XSINamespace + `">` + buf.String() + `</R>`
}

// contentNames lists the names, namespaces resolved, of the elements and
// attributes inside the <Value> in doc. ok is false unless there is exactly
// one.
func contentNames(t *testing.T, doc string) (names []string, ok bool) {
	t.Helper()
	d := xml.NewDecoder(strings.NewReader(doc))
	depth, values := 0, 0 // depth below the Value, itself included
	for {
		tok, err := d.Token()
		if errors.Is(err, io.EOF) {
			return names, values == 1
		}
		if err != nil {
			t.Fatalf("reading %s: %v", doc, err)
		}
		switch tok := tok.(type) {
		case xml.StartElement:
			if depth > 0 {
				names = append(names, "<"+xmlda.QName(tok.Name).String())
				for _, a := range tok.Attr {
					if a.Name.Space != "xmlns" && a.Name.Local != "xmlns" {
						names = append(names, xmlda.QName(a.Name).String()+"="+a.Value)
					}
				}
			}
			if tok.Name.Local == "Value" {
				values++
			}
			if depth > 0 || tok.Name.Local == "Value" {
				depth++
			}
		case xml.EndElement:
			if depth > 0 {
				depth--
			}
		}
	}
}

// assertSameContent fails unless the content of the <Value> in out has the
// same names, and the element itself is where the schema has it.
func assertSameContent(t *testing.T, in, out string) {
	t.Helper()
	want, ok := contentNames(t, in)
	if !ok {
		return // a fuzzed document with more than one
	}
	if got, _ := contentNames(t, out); strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("the content became\n%q, want\n%q:\n%s", got, want, out)
	}
	var back struct {
		Value *struct{} `xml:"http://opcfoundation.org/webservices/XMLDA/1.0/ Value"`
	}
	if err := xml.Unmarshal([]byte(out), &back); err != nil || back.Value == nil {
		t.Fatalf("<Value> left the OPC XML-DA namespace (%v):\n%s", err, out)
	}
}

// TestRawValue_AcceptedContentIsReemittedWellFormed pins that a vendor
// value this package accepts is well-formed, with respect to namespaces
// too, when it is sent back — and still says the same. One client's value
// ends up in other clients' responses, where a defect in it makes the
// whole document unreadable, healthy items included.
func TestRawValue_AcceptedContentIsReemittedWellFormed(t *testing.T) {
	for name, tc := range map[string]struct{ attrs, content, want string }{
		"xml:lang":                         {"", `<a xml:lang="de"/>`, `<a xml:lang="de"></a>`},
		"two prefixes for one URI":         {"", `<a xmlns:p="urn:x" xmlns:q="urn:x" p:k="1" q:l="2"/>`, `p:k="1" q:l="2"`},
		"prefix from the Value":            {`xmlns:p="urn:p"`, `<p:a p:k="1"/>`, `<p:a p:k="1"></p:a>`},
		"prefix from an ancestor":          {"", `<v:a/>`, `<v:a></v:a>`},
		"prefix rebound in content":        {"", `<v:a/><b xmlns:v="urn:w"><v:a/></b><v:a/>`, `<v:a></v:a><b xmlns:v="urn:w"><v:a></v:a></b><v:a></v:a>`},
		"type prefix taken by content":     {`xmlns:ext="urn:other"`, `<ext:a/>`, `<ext:a></ext:a>`},
		"xsi rebound by content":           {`xmlns:s="` + XSINamespace + `" xmlns:xsi="urn:other" s:type="v:T"`, `<xsi:a/>`, `<xsi:a></xsi:a>`},
		"xsi:type in content":              {`xmlns:s="` + xmlda.XSDNamespace + `"`, `<a xsi:type="s:int">1</a>`, `<a xsi:type="s:int">1</a>`},
		"default namespace":                {"", `<a xmlns="urn:x"><b xmlns=""/></a>`, `<a xmlns="urn:x"><b xmlns=""></b></a>`},
		"default namespace of the Value":   {`xmlns="urn:d"`, `<a k="1"><b/></a>`, `<a k="1"><b></b></a>`},
		"default and prefix for one URI":   {`xmlns="urn:d" xmlns:d="urn:d"`, `<a d:k="1"/><d:b/>`, `<a d:k="1"></a><d:b></d:b>`},
		"default changed in the content":   {`xmlns="urn:d"`, `<a/><b xmlns="urn:e"><c xmlns=""/><d/></b><e/>`, `<e></e>`},
		"no default namespace":             {"", `<a/>`, `<a></a>`},
		"default is the protocol's":        {`xmlns="` + xmlda.Namespace + `"`, `<a/>`, `<Value xmlns:ext="urn:v" xsi:type="ext:T"><a></a></Value>`},
		"default namespace, opc rebound":   {`xmlns="urn:d" xmlns:opc="urn:o"`, `<a/><opc:a/>`, `<a></a><opc:a></opc:a>`},
		"default used by a type name only": {`xmlns="urn:d"`, `<v:a xsi:type="T"/>`, `xmlns="urn:d"`},
		"text and escapes":                 {"", `1 &lt; 2 <![CDATA[<&>]]>`, `1 &lt; 2 &lt;&amp;&gt;`},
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
			assertSameContent(t, doc, out)
			if !strings.Contains(out, tc.want) {
				t.Errorf("content changed: want %s in\n%s", tc.want, out)
			}
			var back struct {
				Value ValueElement `xml:"Value"`
			}
			if err := decodeFragment([]byte(out), &back); err != nil {
				t.Fatalf("decoding the output: %v\n%s", err, out)
			}
			if want := (xmlda.QName{Space: "urn:v", Local: "T"}); back.Value.Value.TypeName() != want {
				t.Errorf("type became %v, want %v:\n%s", back.Value.Value.TypeName(), want, out)
			}
			raw, _ := back.Value.Value.Raw()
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
		"undeclared element prefix":        {"", `<nope:a/>`},
		"undeclared attribute prefix":      {"", `<a nope:k="1"/>`},
		"prefix of a preceding sibling":    {"", `<a xmlns:p="urn:x"/><p:b/>`},
		"prefix of another item":           {"", `<elsewhere:a/>`},
		"prefix bound to nothing":          {"", `<a xmlns:p=""/>`},
		"prefix bound to nothing on Value": {`xmlns:p=""`, `<p:a/>`},
		"element prefix xmlns":             {"", `<xmlns:a/>`},
		"local name starting with a digit": {"", `<v:1a/>`},
		"empty prefix":                     {"", `<:a/>`},
	} {
		t.Run(name, func(t *testing.T) {
			it := decodeVendorItem(t, vendorItem(tc.attrs, tc.content))
			if it.DecodeErr == nil || ItemResultIDFor(it.DecodeErr) != xmlda.ErrBadType {
				t.Fatalf("DecodeErr = %v, want E_BADTYPE", it.DecodeErr)
			}
			if it.Value != nil {
				t.Error("the item carries a value although it was refused")
			}
		})
	}
	// These cost the whole document; see checkReservedNames.
	for name, content := range map[string]string{
		"xml prefix rebound":           `<a xmlns:xml="urn:x"/>`,
		"prefix for the xml namespace": `<a xmlns:p="` + xmlNamespace + `"/>`,
	} {
		if _, err := NewDocument([]byte(vendorItem("", content))); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	t.Run("type name", func(t *testing.T) {
		doc := strings.Replace(vendorItem("", "x"), `"v:T"`, `"v:no name"`, 1)
		if it := decodeVendorItem(t, doc); ItemResultIDFor(it.DecodeErr) != xmlda.ErrBadType || it.DecodeErr == nil {
			t.Fatalf("DecodeErr = %v, want E_BADTYPE", it.DecodeErr)
		}
	})
}

// FuzzRawValue checks the promise of rawvalue.go on arbitrary content: it
// is refused, or what comes back out is well-formed and says the same.
func FuzzRawValue(f *testing.F) {
	f.Add(`xmlns:p="urn:p"`, `<p:a xml:lang="de" k="1"/>text`)
	f.Add(`xmlns:ext="urn:x"`, `<a xmlns:p="urn:x" p:k="1" ext:l="2"><!-- c --><?pi x?></a>`)
	f.Add(`xmlns="urn:d"`, `<a/><b xmlns="urn:e" d="1"/>`)
	f.Add(``, `<a xmlns="urn:x" xsi:type="v:T"><b xmlns=""/></a>`)
	f.Fuzz(func(t *testing.T, attrs, content string) {
		doc := vendorItem(attrs, content)
		var got scopedItems
		if Decode([]byte(doc), &got) != nil {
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
			assertSameContent(t, doc, out)
			var back struct {
				Value ValueElement `xml:"Value"`
			}
			if err := Decode([]byte(out), &back); err != nil {
				t.Fatalf("decoding the output: %v\n%s", err, out)
			}
			if back.Value.Value.TypeName() != it.Value.TypeName() {
				t.Fatalf("type became %v, want %v:\n%s", back.Value.Value.TypeName(), it.Value.TypeName(), out)
			}
		}
	})
}

// TestRawValue_EqualIncludesNamespaces: the same bytes are another value if
// a prefix in them stands for another namespace.
func TestRawValue_EqualIncludesNamespaces(t *testing.T) {
	decode := func(attrs, content string) xmlda.Value {
		iv := decodeVendorItem(t, vendorItem(attrs, content))
		if iv.DecodeErr != nil {
			t.Fatal(iv.DecodeErr)
		}
		return *iv.Value
	}
	const used, attr, typed, plain = `<p:a/>`, `<a xmlns="" p:b="1"/>`, `<a xmlns="" xsi:type="p:T"/>`, `<a/>`
	for name, tc := range map[string]struct {
		a, b xmlda.Value
		want bool
	}{
		"same binding":               {decode(`xmlns:p="urn:1"`, used), decode(`xmlns:p="urn:1"`, used), true},
		"prefix of an element":       {decode(`xmlns:p="urn:1"`, used), decode(`xmlns:p="urn:2"`, used), false},
		"prefix of an attribute":     {decode(`xmlns:p="urn:1"`, attr), decode(`xmlns:p="urn:2"`, attr), false},
		"prefix in xsi:type":         {decode(`xmlns:p="urn:1"`, typed), decode(`xmlns:p="urn:2"`, typed), false},
		"default namespace":          {decode(`xmlns="urn:1"`, plain), decode(`xmlns="urn:2"`, plain), false},
		"default namespace and none": {decode(`xmlns="urn:1"`, plain), decode(``, plain), false},
		"no default namespace":       {decode(``, plain), decode(`xmlns=""`, plain), true},
		"binding that is not used":   {decode(`xmlns:p="urn:1"`, plain), decode(`xmlns:p="urn:2"`, plain), true},
		"declared inside":            {decode(`xmlns:p="urn:1"`, `<p:a xmlns:p="urn:3"/>`), decode(``, `<p:a xmlns:p="urn:3"/>`), true},
		"text only":                  {decode(``, "x"), decode(`xmlns:p="urn:2"`, "x"), true},
		"in an array": {xmlda.NewArrayValue(xmlda.NewAnyArray([]xmlda.Value{decode(`xmlns:p="urn:1"`, used)})),
			xmlda.NewArrayValue(xmlda.NewAnyArray([]xmlda.Value{decode(`xmlns:p="urn:2"`, used)})), false},
	} {
		if got := tc.a.Equal(tc.b); got != tc.want {
			t.Errorf("%s: Equal = %v, want %v", name, got, tc.want)
		}
		if got := tc.b.Equal(tc.a); got != tc.want {
			t.Errorf("%s, reversed: Equal = %v, want %v", name, got, tc.want)
		}
	}
}
