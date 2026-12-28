package wire

import (
	"errors"
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestNewDocument_MalformedXML_Error confirms NewDocument surfaces a
// malformed-XML error rather than panicking or silently producing an
// unusable Document.
func TestNewDocument_MalformedXML_Error(t *testing.T) {
	if _, err := NewDocument([]byte(`<this is not well-formed`)); err == nil {
		t.Fatalf("expected an error for malformed XML")
	}
}

// TestDocument_Decode_ReusableAcrossMultipleCalls is Document's core
// promise: its namespace-prefix table is built once by NewDocument and
// must remain usable for more than one Decode call against different
// target types — the whole reason a server handling a request builds one
// Document instead of calling the package-level Decode twice (once to
// identify the operation, once into the concrete request type).
func TestDocument_Decode_ReusableAcrossMultipleCalls(t *testing.T) {
	doc := envelopeFor(`xmlns:ns1="`+xmlda.Namespace+`"`, `<probe Type="ns1:ItemValue"/>`)
	d, err := NewDocument(doc)
	if err != nil {
		t.Fatalf("NewDocument: %v", err)
	}

	type shadow struct {
		Body struct {
			P probe `xml:"probe"`
		} `xml:"Body"`
	}

	var first shadow
	if err := d.Decode(&first); err != nil {
		t.Fatalf("first Decode: %v", err)
	}
	want := xmlda.QName{Space: xmlda.Namespace, Local: "ItemValue"}
	if first.Body.P.Resolved != want {
		t.Fatalf("first decode: got %+v, want %+v", first.Body.P.Resolved, want)
	}

	// Decoded again, into a fresh target — the prefix scope built by
	// NewDocument must still resolve correctly, proving it was not
	// consumed or invalidated by the first Decode.
	var second shadow
	if err := d.Decode(&second); err != nil {
		t.Fatalf("second Decode: %v", err)
	}
	if second.Body.P.Resolved != want {
		t.Fatalf("second decode: got %+v, want %+v", second.Body.P.Resolved, want)
	}
}

// TestDocument_IdentifyOperation_MatchesPackageLevel confirms the new
// Document.IdentifyOperation method (used by server.Handler.ServeHTTP,
// which builds one Document per request) agrees with the package-level
// IdentifyOperation it now delegates to.
func TestDocument_IdentifyOperation_MatchesPackageLevel(t *testing.T) {
	raw := envelopeFor(`xmlns:ns1="`+xmlda.Namespace+`"`, `<ns1:Read/>`)

	wantOp, wantOK, wantErr := IdentifyOperation(raw)
	if wantErr != nil || !wantOK {
		t.Fatalf("package-level IdentifyOperation: op=%+v ok=%v err=%v", wantOp, wantOK, wantErr)
	}

	d, err := NewDocument(raw)
	if err != nil {
		t.Fatalf("NewDocument: %v", err)
	}
	gotOp, gotOK, gotErr := d.IdentifyOperation()
	if gotErr != nil {
		t.Fatalf("Document.IdentifyOperation: %v", gotErr)
	}
	if gotOK != wantOK || gotOp != wantOp {
		t.Fatalf("Document.IdentifyOperation = (%+v, %v), want (%+v, %v)", gotOp, gotOK, wantOp, wantOK)
	}
}

// TestDocument_IdentifyOperation_UnknownOperation is the regression-safety
// companion: the method form must still report ok=false for a
// well-formed-but-unrecognized operation, exactly like the package-level
// function.
func TestDocument_IdentifyOperation_UnknownOperation(t *testing.T) {
	raw := envelopeFor(``, `<SomeUnknownOperation xmlns="`+xmlda.Namespace+`"/>`)
	d, err := NewDocument(raw)
	if err != nil {
		t.Fatalf("NewDocument: %v", err)
	}
	_, ok, err := d.IdentifyOperation()
	if err != nil {
		t.Fatalf("Document.IdentifyOperation: %v", err)
	}
	if ok {
		t.Fatalf("expected ok=false for an unrecognized operation")
	}
}

// TestDocumentLimits_NamespaceLength: the limit applies to every declared
// namespace but the protocol's, wherever it stands, and the error says what
// is known of the document, which is what answering it takes.
func TestDocumentLimits_NamespaceLength(t *testing.T) {
	const soap12 = "http://www.w3.org/2003/05/soap-envelope"
	doc := func(root, op, rest string) []byte {
		return []byte(`<e:Envelope xmlns:e="` + soap12 + `" ` + root + `><e:Body>` +
			`<Read xmlns="` + xmlda.Namespace + `" ` + op + `>` + rest + `</Read></e:Body></e:Envelope>`)
	}
	fits, long := `xmlns:v="`+strings.Repeat("x", 20)+`"`, `xmlns:v="`+strings.Repeat("x", 21)+`"`
	for name, tc := range map[string]struct {
		doc []byte
		op  string
	}{
		"root":              {doc(long, "", ""), "Read"},
		"operation":         {doc("", long, ""), "Read"},
		"below":             {doc("", "", `<a `+long+`/>`), "Read"},
		"default namespace": {doc("", "", `<a xmlns="`+strings.Repeat("x", 21)+`"/>`), "Read"},
		"no operation":      {[]byte(`<e:Envelope xmlns:e="` + soap12 + `" ` + long + `><e:Body/></e:Envelope>`), ""},
	} {
		_, err := NewDocumentWithLimits(tc.doc, DocumentLimits{MaxNamespaceLength: 20})
		var refused *DocumentError
		var tooLong *NamespaceTooLongError
		if !errors.As(err, &refused) || !errors.As(err, &tooLong) {
			t.Errorf("%s: got %v, want a DocumentError for a NamespaceTooLongError", name, err)
			continue
		}
		if refused.EnvelopeNamespace != soap12 || refused.Operation.Name.Local != tc.op || tooLong.Length != 21 || tooLong.Limit != 20 {
			t.Errorf("%s: got %+v for %+v", name, refused, tooLong)
		}
		if _, err := NewDocumentWithLimits(tc.doc, DocumentLimits{}); err != nil {
			t.Errorf("%s: refused without a limit: %v", name, err)
		}
	}
	if _, err := NewDocumentWithLimits(doc(fits, fits, ""), DocumentLimits{MaxNamespaceLength: 20}); err != nil {
		t.Errorf("at the limit: %v", err)
	}
	for length, ok := range map[int]bool{DefaultMaxNamespaceLength: true, DefaultMaxNamespaceLength + 1: false} {
		if _, err := NewDocument(doc(`xmlns:v="`+strings.Repeat("x", length)+`"`, "", "")); (err == nil) != ok {
			t.Errorf("NewDocument with a namespace of %d bytes: %v", length, err)
		}
	}
}

// TestDocumentLimits_Items: each list a request can have may be as long as
// the limit and no longer. Elements of the same name that are no entries of
// such a list do not count, and neither do those of another list.
func TestDocumentLimits_Items(t *testing.T) {
	doc := func(op, inner string) []byte {
		return []byte(`<E><Header><ItemList><Items/><Items/><Items/><Items/></ItemList></Header><Body><` + op + `>` + inner + `</` + op + `></Body></E>`)
	}
	n := func(n int, item string) string { return strings.Repeat(item, n) }
	list := func(inner string) string { return `<ItemList>` + inner + `</ItemList>` }
	for _, tc := range []struct{ op, fits, over, element string }{
		{"Read", list(n(3, `<Items/>`)), list(n(4, `<Items/>`)), "Items"},
		{"GetProperties", n(3, `<ItemIDs/>`) + n(3, `<PropertyNames/>`), n(4, `<ItemIDs/>`), "ItemIDs"},
		{"Browse", n(3, `<PropertyNames/>`), n(4, `<PropertyNames/>`), "PropertyNames"},
		{"SubscriptionPolledRefresh", n(3, `<ServerSubHandles/>`), n(4, `<ServerSubHandles/>`), "ServerSubHandles"},
		{"Write", list(`<Items><Value>` + n(9, `<Items/>`) + `</Value></Items>`), list(n(4, `<Items/>`) + `<broken`), "Items"},
	} {
		limits := DocumentLimits{MaxItems: 3}
		if _, err := NewDocumentWithLimits(doc(tc.op, tc.fits), limits); err != nil {
			t.Errorf("%s at the limit: %v", tc.op, err)
		}
		_, err := NewDocumentWithLimits(doc(tc.op, tc.over), limits)
		var tooMany *TooManyItemsError
		if !errors.As(err, &tooMany) || tooMany.Element != tc.element || tooMany.Limit != 3 {
			t.Errorf("%s over the limit: %v", tc.op, err)
		}
	}
}
