package wire

import (
	"testing"

	"github.com/dernate/gopcxmlda-server/xmlda"
)

func TestDedupeErrors(t *testing.T) {
	codes := []xmlda.ErrorCode{
		xmlda.ErrUnknownItemName,
		{}, // no condition, must be skipped
		xmlda.ErrUnknownItemName,
		xmlda.ErrRange,
		xmlda.ErrUnknownItemName,
	}
	errs := DedupeErrors(codes, nil)
	if len(errs) != 2 {
		t.Fatalf("got %d entries, want 2 (deduplicated): %+v", len(errs), errs)
	}
	seen := map[string]bool{}
	for _, e := range errs {
		seen[e.ID.Local] = true
		if e.Text == "" {
			t.Fatalf("expected non-empty default text for standard code %s", e.ID.Local)
		}
	}
	if !seen["E_UNKNOWNITEMNAME"] || !seen["E_RANGE"] {
		t.Fatalf("got %+v, want E_UNKNOWNITEMNAME and E_RANGE", errs)
	}
}

func TestDedupeErrors_AllZero(t *testing.T) {
	errs := DedupeErrors([]xmlda.ErrorCode{{}, {}, {}}, nil)
	if len(errs) != 0 {
		t.Fatalf("expected no Errors entries when every code is zero, got %+v", errs)
	}
}

func TestDedupeErrors_CustomTextOf(t *testing.T) {
	vendorCode := xmlda.ErrorCode{QName: xmlda.QName{Space: "http://example.com/vendor", Local: "E_WEIRD"}}
	errs := DedupeErrors([]xmlda.ErrorCode{vendorCode, xmlda.ErrFail}, func(c xmlda.ErrorCode) string {
		if t := xmlda.StandardErrorText(c); t != "" {
			return t
		}
		return "vendor-specific text"
	})
	if len(errs) != 2 {
		t.Fatalf("got %d entries, want 2", len(errs))
	}
	for _, e := range errs {
		if e.Text == "" {
			t.Fatalf("expected non-empty text for %s", e.ID.Local)
		}
	}
}

func TestOPCError_MarshalUnmarshalRoundTrip(t *testing.T) {
	cases := []OPCError{
		{ID: xmlda.ErrUnknownItemName, Text: "Item 'Foo' is not known to the server."},
		{ID: xmlda.ErrorCode{QName: xmlda.QName{Space: "http://example.com/vendor", Local: "E_WEIRD"}}, Text: "vendor text"},
	}
	for _, tc := range cases {
		out, err := marshalErrorsSlice(t, Errors{tc})
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		got := unmarshalErrorsSlice(t, out)
		if len(got) != 1 {
			t.Fatalf("got %d entries, want 1", len(got))
		}
		if got[0].ID != tc.ID {
			t.Fatalf("ID: got %+v, want %+v", got[0].ID, tc.ID)
		}
		if got[0].Text != tc.Text {
			t.Fatalf("Text: got %q, want %q", got[0].Text, tc.Text)
		}
	}
}

func TestOPCError_MissingIDAttribute(t *testing.T) {
	doc := []byte(`<root><Errors><Text>oops</Text></Errors></root>`)
	var w struct {
		Errors Errors `xml:"Errors"`
	}
	if err := Decode(doc, &w); err == nil {
		t.Fatalf("expected a decode error for an <Errors> element with no ID attribute")
	}
}

// marshalErrorsSlice / unmarshalErrorsSlice exercise Errors as it is
// actually used: a slice field on a containing response element,
// producing one repeated <Errors> element per entry.
func marshalErrorsSlice(t *testing.T, errs Errors) ([]byte, error) {
	t.Helper()
	return xmlMarshalNamed(t, "root", struct {
		Errors Errors `xml:"Errors"`
	}{Errors: errs})
}

func unmarshalErrorsSlice(t *testing.T, doc []byte) Errors {
	t.Helper()
	var w struct {
		Errors Errors `xml:"Errors"`
	}
	if err := Decode(doc, &w); err != nil {
		t.Fatalf("Decode: %v\ndoc: %s", err, doc)
	}
	return w.Errors
}
