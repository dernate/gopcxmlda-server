package server

import (
	"context"
	"encoding/xml"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/internal/soap"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestTexts_KeepTheirWhiteSpace: faultstring, Reason/Text, the Text of an
// OPCError and DiagnosticInfo are xsd:string, which keeps white space. The
// replies are read token by token here, since the reader of package soap
// takes the white space at the ends of a fault's text off.
func TestTexts_KeepTheirWhiteSpace(t *testing.T) {
	const text = "  indented\n\tand on \r\n two lines  "
	const diagnostic = " \tat offset 3\n "
	reader := funcReader(func(_ context.Context, items []backend.ReadRequestItem) (readResults, error) {
		out := make(readResults, len(items))
		for i := range out {
			out[i].ResultID = xmlda.ErrUnknownItemName
			out[i].DiagnosticInfo = diagnostic
		}
		return out, nil
	})
	h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: reader},
		Config{ErrorText: func(xmlda.ErrorCode, string) string { return text }}, nil)
	refusing := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: reader}, Config{
		ErrorText:     func(xmlda.ErrorCode, string) string { return text },
		RequiresFault: func(string, xmlda.ServerState) (bool, xmlda.ErrorCode) { return true, xmlda.ErrServerState },
	}, nil)
	read := func(items string) string {
		return opElement("Read", "", `<Options ReturnDiagnosticInfo="true"/><ItemList>`+items+`</ItemList>`)
	}
	for name, v := range map[string]struct{ ns, fault string }{
		"SOAP 1.1": {soap.NS11, "faultstring"},
		"SOAP 1.2": {soap.NS12, "Text"},
	} {
		t.Run(name, func(t *testing.T) {
			post := func(body string) []byte {
				resp := postSOAP(t, h, strings.ReplaceAll(body, soap.NS11, v.ns))
				defer func() { _ = resp.Body.Close() }()
				raw, err := io.ReadAll(resp.Body)
				if err != nil {
					t.Fatal(err)
				}
				return raw
			}
			// The empty item list is a fault with a text of its own behind
			// that of the application.
			fault := post(read(""))
			if got, want := elementTexts(t, fault, v.fault), []string{text + " at least one item is required"}; !slices.Equal(got, want) {
				t.Errorf("fault text %q, want %q\n%s", got, want, fault)
			}
			reply := post(read(`<Items ItemName="A"/>`))
			// Text is that of the OPCError in the Errors list.
			if got := elementTexts(t, reply, "Text"); !slices.Equal(got, []string{text}) {
				t.Errorf("error text %q, want %q\n%s", got, text, reply)
			}
			if got := elementTexts(t, reply, "DiagnosticInfo"); !slices.Equal(got, []string{diagnostic}) {
				t.Errorf("DiagnosticInfo %q, want %q\n%s", got, diagnostic, reply)
			}
			// A fault whose text is the application's alone, so that it
			// ends the way that does.
			resp := postSOAP(t, refusing, strings.ReplaceAll(read(`<Items ItemName="A"/>`), soap.NS11, v.ns))
			defer func() { _ = resp.Body.Close() }()
			raw, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			if got := elementTexts(t, raw, v.fault); !slices.Equal(got, []string{text}) {
				t.Errorf("fault text %q, want %q\n%s", got, text, raw)
			}
			// And the reader that clients of package wire use keeps it.
			var env soap.Envelope[wire.ReadResponse]
			if err := wire.Decode(reply, &env); err != nil {
				t.Fatal(err)
			}
			if errs := env.Body.Content.Errors; len(errs) != 1 || errs[0].Text != text {
				t.Errorf("decoded Errors %+v", errs)
			}
		})
	}
}

// elementTexts returns the character data of every element named local.
func elementTexts(t *testing.T, doc []byte, local string) []string {
	t.Helper()
	d := xml.NewDecoder(strings.NewReader(string(doc)))
	var texts []string
	inside := false
	for {
		tok, err := d.Token()
		if errors.Is(err, io.EOF) {
			return texts
		}
		if err != nil {
			t.Fatalf("%v\n%s", err, doc)
		}
		switch tok := tok.(type) {
		case xml.StartElement:
			if inside = tok.Name.Local == local; inside {
				texts = append(texts, "")
			}
		case xml.EndElement:
			inside = false
		case xml.CharData:
			if inside {
				texts[len(texts)-1] += string(tok)
			}
		}
	}
}
