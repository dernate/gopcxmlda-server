package wire

import (
	"bytes"
	"encoding/xml"
	"errors"
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestItemDecodeError pins the error type that turns an unreadable request
// item into that item's own ResultID.
func TestItemDecodeError(t *testing.T) {
	inner := errors.New("not a number")
	e := &ItemDecodeError{Field: "MaxAge", Code: xmlda.ErrFail, Err: inner}
	if !strings.Contains(e.Error(), "MaxAge") {
		t.Errorf("Error() does not name the field: %q", e.Error())
	}
	if !errors.Is(e, inner) {
		t.Error("errors.Is cannot see the underlying parse failure")
	}
	if got := ItemResultIDFor(e); got != xmlda.ErrFail {
		t.Errorf("ItemResultIDFor = %v, want the code the error carries", got)
	}
	if got := ItemDiagnosticFor(e); !strings.Contains(got, "MaxAge") {
		t.Errorf("ItemDiagnosticFor = %q, want it to name the field", got)
	}
	// Anything that is not an *ItemDecodeError still maps to something
	// usable rather than panicking.
	if got := ItemResultIDFor(errors.New("plain")); got.IsZero() {
		t.Error("a plain error mapped to the zero ResultID, which reads as success")
	}
	// A nil error is documented as something callers should not pass; the
	// fallback is E_FAIL, deliberately, so a caller that passes one gets a
	// reportable condition rather than a zero code that reads as success.
	if got := ItemResultIDFor(nil); got != xmlda.ErrFail {
		t.Errorf("a nil error mapped to %v, want the documented E_FAIL fallback", got)
	}
	// An ItemDecodeError with no code of its own falls back the same way.
	if got := ItemResultIDFor(&ItemDecodeError{Field: "X", Err: inner}); got != xmlda.ErrFail {
		t.Errorf("a codeless ItemDecodeError mapped to %v, want E_FAIL", got)
	}
}

// TestEncoderScope pins the mechanism that lets a response declare its
// namespaces once on the envelope: a registered ancestor binding must be
// used, and the registration must not outlive its encoder.
func TestEncoderScope(t *testing.T) {
	ns := ResponseNamespaces()
	if ns[xmlda.Namespace] != "opc" || ns[xmlda.XSDNamespace] != "xsd" || ns[XSINamespace] != "xsi" {
		t.Fatalf("ResponseNamespaces returned %v", ns)
	}

	var withScope, withoutScope bytes.Buffer
	enc := xml.NewEncoder(&withScope)
	cleanup := DeclareAncestorNamespaces(enc, ns)
	if err := enc.EncodeElement(ValueElement{Value: xmlda.NewFloat64(1.5)}, xml.StartElement{Name: xml.Name{Local: "Value"}}); err != nil {
		t.Fatalf("encode with scope: %v", err)
	}
	_ = enc.Close()
	cleanup()

	enc2 := xml.NewEncoder(&withoutScope)
	if err := enc2.EncodeElement(ValueElement{Value: xmlda.NewFloat64(1.5)}, xml.StartElement{Name: xml.Name{Local: "Value"}}); err != nil {
		t.Fatalf("encode without scope: %v", err)
	}
	_ = enc2.Close()

	if strings.Contains(withScope.String(), "xmlns:xsd") {
		t.Errorf("the element redeclared a prefix its ancestor already binds:\n%s", withScope.String())
	}
	if !strings.Contains(withScope.String(), `xsi:type="xsd:double"`) {
		t.Errorf("the element lost its type attribute:\n%s", withScope.String())
	}
	// Standalone — no ancestor to inherit from — it must still be
	// self-contained, or a Value marshaled on its own is unreadable.
	if !strings.Contains(withoutScope.String(), "xmlns:xsd") {
		t.Errorf("a standalone Value did not declare its own prefix:\n%s", withoutScope.String())
	}
	// And the registration is gone once cleanup ran.
	if _, ok := ancestorPrefix(enc, xmlda.XSDNamespace); ok {
		t.Error("the encoder scope outlived its cleanup function")
	}
	if _, ok := ancestorPrefix(nil, xmlda.XSDNamespace); ok {
		t.Error("a nil encoder resolved a prefix")
	}
}

// TestDocument_EnvelopeNamespace is what tells the server which SOAP
// version to answer in.
func TestDocument_EnvelopeNamespace(t *testing.T) {
	for doc, want := range map[string]string{
		`<soap:Envelope xmlns:soap="http://www.w3.org/2003/05/soap-envelope"><soap:Body/></soap:Envelope>`: "http://www.w3.org/2003/05/soap-envelope",
		`<S:Envelope xmlns:S="http://schemas.xmlsoap.org/soap/envelope/"><S:Body/></S:Envelope>`:           "http://schemas.xmlsoap.org/soap/envelope/",
		`<Envelope><Body/></Envelope>`: "",
	} {
		d, err := NewDocument([]byte(doc))
		if err != nil {
			t.Fatalf("NewDocument(%q): %v", doc, err)
		}
		if got := d.EnvelopeNamespace(); got != want {
			t.Errorf("EnvelopeNamespace() = %q, want %q", got, want)
		}
	}
}

// TestEncodingNames pins the boundary of the tolerance added for legacy
// clients: encodings that exist are decoded, and an unknown name is still an
// error rather than a guess at bytes.
func TestEncodingNames(t *testing.T) {
	for label, want := range map[string]string{
		"utf-8": "UTF-8", "UTF8": "UTF-8", "US-ASCII": "US-ASCII", "ASCII": "US-ASCII", "ANSI_X3.4-1968": "US-ASCII",
		"us": "US-ASCII", "ISO-8859-1": "ISO-8859-1", "ISO_8859-1": "ISO-8859-1", "latin1": "ISO-8859-1",
		"L1": "ISO-8859-1", "IBM819": "ISO-8859-1", "CP819": "ISO-8859-1", "windows-1252": "Windows-1252",
		"cp1252": "Windows-1252", "UTF-16": "UTF-16", "UTF-16LE": "UTF-16LE", "UTF-16BE": "UTF-16BE",
	} {
		if e, known := encodingNames[strings.ToLower(label)]; !known || e.String() != want {
			t.Errorf("%q: %v, %v; want %s", label, e, known, want)
		}
	}
	for _, label := range []string{"EBCDIC-CP-BE", "shift_jis", "koi8-r", "utf-7", "iso-8859-15", "ISO-885-91",
		"iso88591", "'utf-8'", " utf-8", "", "not-an-encoding"} {
		if _, known := encodingNames[strings.ToLower(label)]; known {
			t.Errorf("unsupported encoding %q was silently accepted", label)
		}
	}
	// Latin-1 maps every byte to the code point of the same value.
	if got, ok := encLatin1.decode([]byte{0xF6}); !ok || string(got) != "ö" {
		t.Errorf("0xF6 decoded to %q, want %q", got, "ö")
	}
}

// TestUnqualifiedQNameAttr pins the fix that keeps one namespace-less
// vendor property from invalidating a whole response: an unprefixed QName
// in an ATTRIBUTE value has no namespace by definition, so the xmlns=""
// reset changed nothing about how it reads — while applying to the entire
// carrier element and pulling it out of the OPC XML-DA namespace.
func TestUnqualifiedQNameAttr(t *testing.T) {
	attrs := unqualifiedQNameAttr("Name", "vendorThing")
	if len(attrs) != 1 {
		t.Fatalf("got %d attributes, want just the QName itself: %+v", len(attrs), attrs)
	}
	if attrs[0].Name.Local != "Name" || attrs[0].Value != "vendorThing" {
		t.Errorf("got %+v", attrs[0])
	}
	for _, a := range attrs {
		if strings.HasPrefix(a.Name.Local, "xmlns") {
			t.Errorf("an unqualified QName attribute still emits %q, which applies to the whole element",
				a.Name.Local)
		}
	}
	// And through the real entry point, with and without a namespace.
	if got := qnameAttr(nil, nil, "ResultID", xmlda.QName{Local: "bare"}); len(got) != 1 {
		t.Errorf("qnameAttr for a namespace-less QName produced %+v", got)
	}
	qualified := qnameAttr(nil, nil, "ResultID", xmlda.QName{Space: xmlda.Namespace, Local: "E_FAIL"})
	if len(qualified) != 2 {
		t.Fatalf("a qualified QName produced %+v, want a declaration plus the attribute", qualified)
	}
}
