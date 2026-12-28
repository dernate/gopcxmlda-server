package server

import (
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// identity is how a reply names something: "-" says that there is no ItemPath
// attribute.
func identity(path *string, name string) string {
	if path == nil {
		return "- " + name
	}
	return "[" + *path + "] " + name
}

// TestHandleGetProperties_NamesWhatItAnswersFor: "ItemName and ItemPath are
// returned for convenience" (§3.9.2, p.78). A property that is an item of its
// own carries its identity, and every property its Name, as the backend gave
// them (§3.1.10, p.38).
func TestHandleGetProperties_NamesWhatItAnswersFor(t *testing.T) {
	const odd = `a b/c<&>"'ü`
	high := backend.ItemRef{ItemPath: "Limits & more", ItemName: " High "}
	props := []backend.Property{
		{ID: xmlda.PropHighEU, Description: "the upper " + odd, Ref: &high, Value: xmlda.NewFloat64(1)},
		{Name: "Own", Namespace: "urn:v", Value: xmlda.NewInt32(2)},
	}
	be, _, _ := newMinimalBackend()
	be.Properties = &testProperties{props: map[backend.ItemRef][]backend.Property{
		{ItemName: odd}:                     props,
		{ItemPath: "P/Q", ItemName: "own"}:  props,
		{ItemPath: "list", ItemName: "two"}: props,
	}}
	h := newTestHandler(t, be, Config{}, nil)

	get := func(request, items string) []wire.PropertyReplyList {
		t.Helper()
		return decodeResponse[wire.GetPropertiesResponse](t, postSOAP(t, h,
			opElement("GetProperties", request+` ReturnAllProperties="true"`, items))).PropertyLists
	}
	got := get("", `<ItemIDs ItemName="a b/c&lt;&amp;&gt;&quot;'ü"/><ItemIDs ItemPath="P/Q" ItemName="own"/>`)
	got = append(got, get(`ItemPath="list"`, `<ItemIDs ItemName="two"/>`)...)

	want := []string{"- " + odd, "[P/Q] own", "[list] two"}
	if len(got) != len(want) {
		t.Fatalf("got %d property lists, want %d", len(got), len(want))
	}
	for i, l := range got {
		if id := identity(l.ItemPath, l.ItemName); id != want[i] || len(l.Properties) != 2 {
			t.Errorf("list %d is that of %q with %d properties, want %q with 2", i, id, len(l.Properties), want[i])
			continue
		}
		first, second := l.Properties[0], l.Properties[1]
		if first.Name != xmlda.StandardPropertyName(xmlda.PropHighEU) || first.Description != "the upper "+odd ||
			identity(first.ItemPath, first.ItemName) != "[Limits & more]  High " {
			t.Errorf("list %d: property %v %q of %q", i, first.Name, first.Description, identity(first.ItemPath, first.ItemName))
		}
		if second.Name != (xmlda.QName{Space: "urn:v", Local: "Own"}) || second.Description != "" ||
			identity(second.ItemPath, second.ItemName) != "- " {
			t.Errorf("list %d: property %v %q of %q", i, second.Name, second.Description, identity(second.ItemPath, second.ItemName))
		}
	}
}

// TestHandleBrowse_NamesElementsAsTheBackendDid: Name, ItemName and ItemPath
// of an element are what a client sends back (§3.8.2, p.73).
func TestHandleBrowse_NamesElementsAsTheBackendDid(t *testing.T) {
	const odd = " a b/c<&>\"'ü "
	refs := []*backend.ItemRef{
		{ItemName: odd},
		{ItemPath: "Path " + odd, ItemName: "Name/" + odd},
		nil, // a hint node has no identity
	}
	h := newBrowseHandler(t, Config{}, func(backend.BrowseRequest) backend.BrowseResult {
		var res backend.BrowseResult
		for i, ref := range refs {
			res.Elements = append(res.Elements, backend.BrowseElement{Name: strings.Repeat("x", i) + odd, Ref: ref, IsItem: true})
		}
		return res
	})
	got := decodeResponseFrom[wire.BrowseResponse](t, readBody(t, postSOAP(t, h, opElement("Browse", "", ""))))
	if len(got.Elements) != len(refs) {
		t.Fatalf("got %d elements, want %d", len(got.Elements), len(refs))
	}
	for i, el := range got.Elements {
		want := "- "
		if refs[i] != nil {
			want = "[" + refs[i].ItemPath + "] " + refs[i].ItemName
		}
		if id := identity(el.ItemPath, el.ItemName); el.Name != strings.Repeat("x", i)+odd || id != want {
			t.Errorf("element %d: Name %q and %q, want %q and %q", i, el.Name, id, strings.Repeat("x", i)+odd, want)
		}
	}
}
