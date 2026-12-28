package soap

import (
	"encoding/xml"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// dummyContent is a minimal successful-response type used to exercise
// Envelope[T]/Body[T] independent of any real xmlda operation struct
// (those are tested against soap.Envelope in the xmlda package once
// built, per docs/development/tasks.md WP-5).
type dummyContent struct {
	XMLName xml.Name `xml:"DummyResponse"`
	Foo     string   `xml:"Foo,attr"`
}

func TestEnvelope_ContentRoundTrip(t *testing.T) {
	env := Envelope[dummyContent]{Body: Body[dummyContent]{Content: &dummyContent{Foo: "bar"}}}
	out, err := xml.Marshal(env)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var got Envelope[dummyContent]
	if err := xml.Unmarshal(out, &got); err != nil {
		t.Fatalf("unmarshal: %v\ndoc: %s", err, out)
	}
	if got.Body.Content == nil {
		t.Fatalf("expected non-nil Content")
	}
	if got.Body.Content.Foo != "bar" {
		t.Fatalf("got %q, want %q", got.Body.Content.Foo, "bar")
	}
	if got.Body.Fault != nil {
		t.Fatalf("expected nil Fault, got %+v", got.Body.Fault)
	}
}

func TestEnvelope_FaultRoundTrip(t *testing.T) {
	env := Envelope[dummyContent]{Body: Body[dummyContent]{Fault: &Fault{
		Code: QName{Space: "http://example.com/ns", Local: "E_FAIL"},
		Text: "something went wrong",
	}}}
	out, err := xml.Marshal(env)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var got Envelope[dummyContent]
	if err := xml.Unmarshal(out, &got); err != nil {
		t.Fatalf("unmarshal: %v\ndoc: %s", err, out)
	}
	if got.Body.Content != nil {
		t.Fatalf("expected nil Content, got %+v", got.Body.Content)
	}
	if got.Body.Fault == nil {
		t.Fatalf("expected non-nil Fault")
	}
	if got.Body.Fault.Code.Local != "E_FAIL" || got.Body.Fault.Code.Space != "http://example.com/ns" {
		t.Fatalf("got %+v", got.Body.Fault.Code)
	}
	if got.Body.Fault.Text != "something went wrong" {
		t.Fatalf("got %q", got.Body.Fault.Text)
	}
}

func TestEnvelope_AlwaysEmitsSOAP11(t *testing.T) {
	env := Envelope[dummyContent]{Body: Body[dummyContent]{Content: &dummyContent{Foo: "x"}}}
	out, err := xml.Marshal(env)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	s := string(out)
	if !strings.Contains(s, NS11) {
		t.Fatalf("expected SOAP 1.1 namespace in output, got: %s", s)
	}
	if strings.Contains(s, NS12) {
		t.Fatalf("did not expect SOAP 1.2 namespace in this library's own output, got: %s", s)
	}
}

func TestEnvelope_RejectsNonEnvelopeRoot(t *testing.T) {
	doc := []byte(`<NotAnEnvelope/>`)
	var got Envelope[dummyContent]
	if err := xml.Unmarshal(doc, &got); err == nil {
		t.Fatalf("expected an error for a non-Envelope root element")
	}
}

func TestEnvelope_AcceptsSOAP12Namespace(t *testing.T) {
	doc := []byte(`<soap:Envelope xmlns:soap="` + NS12 + `"><soap:Body><DummyResponse Foo="hi"/></soap:Body></soap:Envelope>`)
	var got Envelope[dummyContent]
	if err := xml.Unmarshal(doc, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.Body.Content == nil || got.Body.Content.Foo != "hi" {
		t.Fatalf("got %+v", got.Body.Content)
	}
}

func TestEnvelope_AlternativePrefixesDoNotMatter(t *testing.T) {
	docs := []string{
		`<SOAP-ENV:Envelope xmlns:SOAP-ENV="` + NS11 + `"><SOAP-ENV:Body><DummyResponse Foo="a"/></SOAP-ENV:Body></SOAP-ENV:Envelope>`,
		`<env:Envelope xmlns:env="` + NS11 + `"><env:Body><DummyResponse Foo="a"/></env:Body></env:Envelope>`,
		`<Envelope xmlns="` + NS11 + `"><Body><DummyResponse Foo="a"/></Body></Envelope>`,
	}
	for _, doc := range docs {
		var got Envelope[dummyContent]
		if err := xml.Unmarshal([]byte(doc), &got); err != nil {
			t.Fatalf("unmarshal %q: %v", doc, err)
		}
		if got.Body.Content == nil || got.Body.Content.Foo != "a" {
			t.Fatalf("doc %q: got %+v", doc, got.Body.Content)
		}
	}
}

func TestEnvelope_EmptyBody(t *testing.T) {
	doc := []byte(`<Envelope xmlns="` + NS11 + `"><Body></Body></Envelope>`)
	var got Envelope[dummyContent]
	if err := xml.Unmarshal(doc, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.Body.Content != nil || got.Body.Fault != nil {
		t.Fatalf("expected an empty Body, got %+v", got.Body)
	}
}

// TestBody_UnmarshalRejectsSecondChildElement covers skipToEnd's error
// path: a Body must contain exactly one child element (a payload or a
// Fault, never both, and never more than one of either) — a second
// sibling element must be rejected, not silently ignored or merged.
func TestBody_UnmarshalRejectsSecondChildElement(t *testing.T) {
	doc := []byte(`<Envelope xmlns="` + NS11 + `"><Body>` +
		`<DummyResponse Foo="a"/><DummyResponse Foo="b"/>` +
		`</Body></Envelope>`)
	var got Envelope[dummyContent]
	err := xml.Unmarshal(doc, &got)
	if err == nil {
		t.Fatalf("expected an error for a Body with two child elements, got nil")
	}
	if !strings.Contains(err.Error(), "unexpected additional element") {
		t.Fatalf("got error %q, want it to mention the unexpected additional element", err)
	}
}

// TestBody_MarshalNilPointerContent_Errors covers a T instantiated as a
// pointer type: Content (*T = **dummyContent here) can be non-nil while
// pointing at a nil T. Silently marshaling that as an empty <Body></Body>
// would violate Body's own "payload or Fault, never neither" invariant
// with no signal anything was wrong; it must error instead.
func TestBody_MarshalNilPointerContent_Errors(t *testing.T) {
	var nilContent *dummyContent
	b := Body[*dummyContent]{Content: &nilContent}
	if _, err := xml.Marshal(b); err == nil {
		t.Fatalf("expected an error marshaling a Body whose Content points at a nil value, got none")
	}
}

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "testdata", "faults", name))
	if err != nil {
		t.Fatalf("reading fixture %s: %v", name, err)
	}
	return data
}

// TestEnvelope_MustUnderstandForAnotherNode: a mustUnderstand header binds
// the node it is addressed to. SOAP 1.1 §4.2.2 has the actor attribute say
// which one that is, SOAP 1.2 §2.2 and §5.2.2 the role; without one it is
// the ultimate recipient, which is what this server is.
func TestEnvelope_MustUnderstandForAnotherNode(t *testing.T) {
	const next11 = "http://schemas.xmlsoap.org/soap/actor/next"
	const roles12 = "http://www.w3.org/2003/05/soap-envelope/role/"
	for name, tc := range map[string]struct {
		ns, attrs string
		refused   bool
	}{
		"1.1 no actor":           {NS11, `s:mustUnderstand="1"`, true},
		"1.1 empty actor":        {NS11, `s:mustUnderstand="1" s:actor=""`, true},
		"1.1 next":               {NS11, `s:mustUnderstand="1" s:actor=" ` + next11 + ` "`, true},
		"1.1 another actor":      {NS11, `s:mustUnderstand="1" s:actor="http://proxy.example/"`, false},
		"1.1 unqualified actor":  {NS11, `s:mustUnderstand="1" actor="http://proxy.example/"`, true},
		"1.2 no role":            {NS12, `s:mustUnderstand="true"`, true},
		"1.2 empty role":         {NS12, `s:mustUnderstand="true" s:role=""`, true},
		"1.2 next":               {NS12, `s:mustUnderstand="true" s:role="` + roles12 + `next"`, true},
		"1.2 ultimate receiver":  {NS12, `s:mustUnderstand="true" s:role="` + roles12 + `ultimateReceiver"`, true},
		"1.2 none":               {NS12, `s:mustUnderstand="true" s:role="` + roles12 + `none"`, false},
		"1.2 another role":       {NS12, `s:mustUnderstand="true" s:role="http://proxy.example/"`, false},
		"not mustUnderstand":     {NS11, `s:mustUnderstand="0"`, false},
		"other block still ours": {NS11, `s:mustUnderstand="1" s:actor="urn:x"/><h:own xmlns:h="urn:h" s:mustUnderstand="1"`, true},
	} {
		t.Run(name, func(t *testing.T) {
			var env Envelope[dummyContent]
			err := xml.Unmarshal([]byte(`<s:Envelope xmlns:s="`+tc.ns+`"><s:Header><h:a xmlns:h="urn:h" `+tc.attrs+
				`/></s:Header><s:Body><DummyResponse Foo="bar"/></s:Body></s:Envelope>`), &env)
			var refused *MustUnderstandError
			if errors.As(err, &refused) != tc.refused || (err != nil && refused == nil) {
				t.Errorf("got error %v, want a MustUnderstandError: %v", err, tc.refused)
			}
			if !tc.refused && (env.Body.Content == nil || env.Body.Content.Foo != "bar") {
				t.Errorf("the body was lost: %+v", env.Body)
			}
		})
	}
}
