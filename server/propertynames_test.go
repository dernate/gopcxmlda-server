package server

import (
	"slices"
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// namedProperties answers like a conforming backend that has description and
// two properties of its own, one of them with a success code, and leaves out
// what it does not have.
func namedProperties(all bool, names []xmlda.QName) []backend.Property {
	var out []backend.Property
	for _, p := range []backend.Property{
		{ID: xmlda.PropDescription, Value: xmlda.NewString("text")},
		{Name: "cal", Namespace: "http://acme.example/p", Value: xmlda.NewInt32(7)},
		{Name: "drift", Namespace: "http://acme.example/p", Value: xmlda.NewInt32(8), ResultID: vendorCode("S_ESTIMATED")},
	} {
		if all || slices.Contains(names, p.QName()) {
			out = append(out, p)
		}
	}
	return out
}

func newPropertyHandler(t *testing.T, answer func(all bool, names []xmlda.QName) []backend.Property) *Handler {
	return newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: newTestReader(),
		Properties: funcProperties(func(reqs []backend.PropertyRequest) []backend.Result[[]backend.Property] {
			out := make([]backend.Result[[]backend.Property], len(reqs))
			for i, r := range reqs {
				out[i].Value = answer(r.All, r.Names)
			}
			return out
		}),
		Browser: funcBrowser(func(req backend.BrowseRequest) backend.BrowseResult {
			el := backend.BrowseElement{Name: "A", IsItem: true, Ref: &backend.ItemRef{ItemName: "A"}, Properties: answer(req.ReturnAllProperties, req.PropertyNames)}
			return backend.BrowseResult{Elements: []backend.BrowseElement{el, {Name: "B", HasChildren: true}}}
		})}, Config{}, nil)
}

// propertiesOf asks for item A's properties, with values and texts, in both
// ways there are, and returns them with the codes in Errors.
func propertiesOf(t *testing.T, h *Handler, attrs, names string) map[string][]wire.ItemProperty {
	t.Helper()
	attrs = `ReturnPropertyValues="true" ReturnErrorText="true" ` + attrs
	gp := decodeResponse[wire.GetPropertiesResponse](t, postSOAP(t, h, opElement("GetProperties", attrs, `<ItemIDs ItemName="A"/>`+names)))
	br := decodeResponse[wire.BrowseResponse](t, postSOAP(t, h, opElement("Browse", attrs, names)))
	if len(br.Elements[1].Properties) != 0 {
		t.Errorf("a branch that is no item has the properties %+v", br.Elements[1].Properties)
	}
	out := map[string][]wire.ItemProperty{"GetProperties": gp.PropertyLists[0].Properties, "Browse": br.Elements[0].Properties}
	for op, errs := range map[string]wire.Errors{"GetProperties": gp.Errors, "Browse": br.Errors} {
		for _, p := range out[op] {
			if !p.ResultID.IsZero() && !slices.ContainsFunc(errs, func(e wire.OPCError) bool { return e.ID == p.ResultID && e.Text != "" }) {
				t.Errorf("%s: no text for the ResultID %v of %v", op, p.ResultID, p.Name)
			}
		}
	}
	return out
}

// describe shows properties as a client reads them. One without a namespace
// has the OPC one then, the default namespace of the reply; Name="nope"
// still is what the client sent.
func describe(props []wire.ItemProperty) string {
	var sb strings.Builder
	for _, p := range props {
		sb.WriteString(p.Name.String() + "=" + p.ResultID.Local)
		if p.Value != nil {
			sb.WriteString("+value")
		}
		sb.WriteString(" ")
	}
	return strings.TrimSpace(sb.String())
}

// TestPropertyNames_ReachTheBackendAndTheReply: PropertyNames is "a sequence
// of qualified property names to be returned" (§3.9.1, p.76; §3.8.1, p.69).
// Those the server advertises with ReturnAllProperties can be asked for, a
// vendor's own (p.39) included; one an item does not have is E_INVALIDPID.
func TestPropertyNames_ReachTheBackendAndTheReply(t *testing.T) {
	const (
		opc, acme = "{" + xmlda.Namespace + "}", "{http://acme.example/p}"
		all       = opc + "description=+value " + acme + "cal=+value " + acme + "drift=S_ESTIMATED+value"
		vendor    = `<PropertyNames xmlns:v="http://acme.example/p">v:cal</PropertyNames>`
	)
	h := newPropertyHandler(t, namedProperties)
	for name, tc := range map[string]struct{ attrs, names, want string }{
		"all":                       {`ReturnAllProperties="true"`, vendor, all},
		"none":                      {"", "", ""},
		"a vendor's own":            {"", vendor, acme + "cal=+value"},
		"with a success code":       {"", `<PropertyNames xmlns:x="http://acme.example/p">x:drift</PropertyNames>`, acme + "drift=S_ESTIMATED+value"},
		"another namespace":         {"", `<PropertyNames xmlns:v="urn:other">v:cal</PropertyNames>`, "{urn:other}cal=E_INVALIDPID"},
		"both kinds and an unknown": {"", `<PropertyNames>highEU</PropertyNames>` + vendor + `<PropertyNames>description</PropertyNames>`, opc + "description=+value " + acme + "cal=+value " + opc + "highEU=E_INVALIDPID"},
		"an unknown one, twice":     {"", `<PropertyNames>nope</PropertyNames><PropertyNames>nope</PropertyNames>`, opc + "nope=E_INVALIDPID"},
		// A tolerance: "QNames are equal only if the name and the namespace
		// are equal" (p.24), so <description> in no namespace is not the
		// standard property. The server takes it for it all the same, because
		// clients send that (the example of p.77).
		"without a namespace": {"", `<o:PropertyNames xmlns:o="` + xmlda.Namespace + `" xmlns="">description</o:PropertyNames><o:PropertyNames xmlns:o="` + xmlda.Namespace + `" xmlns="">cal</o:PropertyNames>`, opc + "description=+value " + opc + "cal=E_INVALIDPID"},
	} {
		for op, got := range propertiesOf(t, h, tc.attrs, tc.names) {
			if describe(got) != tc.want {
				t.Errorf("%s, %s:\n got %s\nwant %s", name, op, describe(got), tc.want)
			}
		}
	}
}

// TestPropertyNames_NoDefaultNamespace: toolkits that prefix every element
// send names without any namespace. That is a valid xs:QName, and used to
// fault the whole request.
func TestPropertyNames_NoDefaultNamespace(t *testing.T) {
	h := newPropertyHandler(t, namedProperties)
	want := "{" + xmlda.Namespace + "}description= {" + xmlda.Namespace + "}nope=E_INVALIDPID"
	const names = `<n:PropertyNames> description </n:PropertyNames><n:PropertyNames>nope</n:PropertyNames>`
	gp := decodeResponse[wire.GetPropertiesResponse](t, postSOAP(t, h, soapEnvelopeOpen+`<n:GetProperties xmlns:n="`+xmlda.Namespace+`"><n:ItemIDs ItemName="A"/>`+names+`</n:GetProperties>`+soapEnvelopeClose))
	if got := describe(gp.PropertyLists[0].Properties); got != want {
		t.Errorf("GetProperties: got %s, want %s", got, want)
	}
	br := decodeResponse[wire.BrowseResponse](t, postSOAP(t, h, soapEnvelopeOpen+`<n:Browse xmlns:n="`+xmlda.Namespace+`">`+names+`</n:Browse>`+soapEnvelopeClose))
	if got := describe(br.Elements[0].Properties); got != want {
		t.Errorf("Browse: got %s, want %s", got, want)
	}
	// What is no xs:QName at all still is an error of the request, since the
	// reply could not name it.
	for _, bad := range []string{"a b", "1a", "n:"} {
		f := decodeFault(t, postSOAP(t, h, soapEnvelopeOpen+`<n:Browse xmlns:n="`+xmlda.Namespace+`"><n:PropertyNames>`+bad+`</n:PropertyNames></n:Browse>`+soapEnvelopeClose))
		if f == nil || f.Code.Local != "Client" {
			t.Errorf("%q: got %+v, want a Client fault", bad, f)
		}
	}
}

// TestPropertiesWithoutAUsableName_AreLeftOut: vendor properties "must be
// qualified with a vendor-specific namespace" (§3.1.10, p.39). In the reply a
// name without one is an OPC name, since that is the default namespace there:
// the text of some vendor property became the standard description.
func TestPropertiesWithoutAUsableName_AreLeftOut(t *testing.T) {
	bad := map[string]backend.Property{
		"no namespace": {Name: "description", Value: xmlda.NewString("vendor's")},
		"nothing":      {Value: xmlda.NewString("vendor's")},
		"unknown ID":   {ID: 5000, Value: xmlda.NewString("vendor's")},
		"not a name":   {Name: "a b", Namespace: "urn:v", Value: xmlda.NewString("vendor's")},
	}
	for name, p := range bad {
		log := &recordingLogger{}
		h := newPropertyHandler(t, func(bool, []xmlda.QName) []backend.Property {
			return []backend.Property{p, {ID: xmlda.PropHighEU, Value: xmlda.NewFloat64(1)}}
		})
		h.log = log
		for op, got := range propertiesOf(t, h, `ReturnAllProperties="true"`, "") {
			if want := "{" + xmlda.Namespace + "}highEU=+value"; describe(got) != want {
				t.Errorf("%s, %s: got %s, want %s", name, op, describe(got), want)
			}
		}
		if lines := strings.Join(log.Lines(), "\n"); !strings.Contains(lines, "ERROR backend returned an item property that has no usable name") {
			t.Errorf("%s: not logged: %v", name, log.Lines())
		}
	}
}

// TestPropertyNames_EveryForm: "If ReturnAllProperties is true, PropertyName is
// ignored" (§3.8.1, p.70; §3.9.1, p.77), whatever it is. Otherwise an empty one
// asks for nothing, and one that is no xs:QName is an error of the request,
// since the reply could not name it. An empty one had come to fault every
// request.
func TestPropertyNames_EveryForm(t *testing.T) {
	const (
		opc   = "{" + xmlda.Namespace + "}"
		all   = opc + "description=+value {http://acme.example/p}cal=+value {http://acme.example/p}drift=S_ESTIMATED+value"
		fault = "fault"
		std   = `<PropertyNames>description</PropertyNames>`
	)
	h := newPropertyHandler(t, namedProperties)
	for names, want := range map[string]string{ // without ReturnAllProperties
		"":                                 "",
		std:                                opc + "description=+value",
		`<PropertyNames/>`:                 "",
		`<PropertyNames> </PropertyNames>`: "",
		`<PropertyNames xsi:nil="true"/>`:  "",
		`<PropertyNames/>` + std:           opc + "description=+value",
		`<PropertyNames><!-- none --></PropertyNames>`:    "",
		"<PropertyNames>\n description\t</PropertyNames>": opc + "description=+value",
		`<PropertyNames>v:cal</PropertyNames>`:            fault, // no such prefix
		`<PropertyNames>a b</PropertyNames>`:              fault,
		`<PropertyNames>1x</PropertyNames>`:               fault,
		`<PropertyNames>xsd:</PropertyNames>`:             fault,
	} {
		if want == fault {
			for op, items := range map[string]string{"GetProperties": `<ItemIDs ItemName="A"/>`, "Browse": ""} {
				if f := decodeFault(t, postSOAP(t, h, opElement(op, "", items+names))); f == nil || f.Code.Local != "Client" {
					t.Errorf("%s %s: got %+v, want a Client fault", op, names, f)
				}
			}
		} else {
			for op, got := range propertiesOf(t, h, `ReturnAllProperties="false"`, names) {
				if describe(got) != want {
					t.Errorf("%s %s: got %s, want %s", op, names, describe(got), want)
				}
			}
		}
		for op, got := range propertiesOf(t, h, `ReturnAllProperties="true"`, names) {
			if describe(got) != all {
				t.Errorf("%s %s with ReturnAllProperties: got %s, want %s", op, names, describe(got), all)
			}
		}
	}
}
