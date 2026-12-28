package backendtest

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// testResultsFollowRequests checks that the result at a position is that of
// the request at that position, and not of another known item: the server
// pairs them by index, so a client would be shown the wrong value under the
// right name. It takes two items to see that, ReadableItem and another
// WritableItem.
func testResultsFollowRequests(t *testing.T, f Fixture) {
	if f.WritableItem == (backend.ItemRef{}) {
		t.Skip("Fixture.WritableItem not set; it takes two items")
	}
	if f.WritableItem != f.ReadableItem {
		refs := []backend.ItemRef{f.ReadableItem, f.WritableItem}
		checkReadOrder(t, f, refs)
		checkPropertiesOrder(t, f, refs)
	}
	checkWriteOrder(t, f)
}

func checkReadOrder(t *testing.T, f Fixture, refs []backend.ItemRef) {
	t.Helper()
	read := func(refs ...backend.ItemRef) []backend.Result[backend.ItemSample] {
		t.Helper()
		items := make([]backend.ReadRequestItem, len(refs))
		for i, ref := range refs {
			items[i] = backend.ReadRequestItem{Ref: ref}
		}
		got, err := f.Backend.Reader.Read(context.Background(), items)
		if err != nil || len(got) != len(items) {
			t.Fatalf("Read returned %d results for %d items and the error %v", len(got), len(items), err)
		}
		return got
	}
	// What can be told of an item: how its sample looks, and, if it is the
	// same before and after, its value.
	type seen struct {
		kind  string
		value xmlda.Value
	}
	see := func(r backend.Result[backend.ItemSample]) seen {
		if r.ResultID.IsError() {
			return seen{kind: "the code " + r.ResultID.Local}
		}
		return seen{"a value of the type " + r.Value.Value.TypeName().Local, r.Value.Value}
	}
	alone := func() []seen { return []seen{see(read(refs[0])[0]), see(read(refs[1])[0])} }
	before := alone()
	both, turned := read(refs[0], refs[1]), read(refs[1], refs[0])
	together := [][]seen{{see(both[0]), see(both[1])}, {see(turned[1]), see(turned[0])}}
	after := alone()
	for i, ref := range refs {
		if before[i].kind != after[i].kind {
			continue // the item changes by itself
		}
		for _, got := range together {
			switch {
			case got[i].kind != before[i].kind:
				t.Errorf("Read of %+v alone gives %s, read together with another item %s; results are in the order of "+
					"the items", ref, before[i].kind, got[i].kind)
				return
			case before[i].value.Equal(after[i].value) && !got[i].value.Equal(before[i].value) &&
				!movesByItself(t, f, ref, before[i].value, "which result is its"):
				t.Errorf("Read of %+v gives another value together with another item than alone, and the value has not "+
					"changed; results are in the order of the items", ref)
				return
			}
		}
	}
}

// checkPropertiesOrder is checkReadOrder for GetProperties, by what does not
// change: which properties an item has, its dataType and its description.
func checkPropertiesOrder(t *testing.T, f Fixture, refs []backend.ItemRef) {
	t.Helper()
	if f.Backend.Properties == nil {
		return
	}
	get := func(refs ...backend.ItemRef) []string {
		t.Helper()
		reqs := make([]backend.PropertyRequest, len(refs))
		for i, ref := range refs {
			reqs[i] = backend.PropertyRequest{Ref: ref, All: true, IncludeValues: true}
		}
		got, err := f.Backend.Properties.GetProperties(context.Background(), reqs)
		if err != nil || len(got) != len(reqs) {
			t.Fatalf("GetProperties returned %d results for %d requests and the error %v", len(got), len(reqs), err)
		}
		out := make([]string, len(got))
		for i, res := range got {
			var props []string
			for _, p := range res.Value {
				s := p.QName().Local
				switch p.QName() {
				case xmlda.StandardPropertyName(xmlda.PropDataType):
					q, _ := p.Value.QNameValue()
					s += "=" + q.Local
				case xmlda.StandardPropertyName(xmlda.PropDescription):
					d, _ := p.Value.StringValue()
					s += fmt.Sprintf("=%q", d)
				}
				props = append(props, s)
			}
			slices.Sort(props)
			out[i] = fmt.Sprint(res.ResultID.Local, props)
		}
		return out
	}
	first, second := get(refs[0])[0], get(refs[1])[0]
	turned := get(refs[1], refs[0])
	slices.Reverse(turned)
	for _, got := range [][]string{get(refs[0], refs[1]), turned} {
		if got[0] != first || got[1] != second {
			t.Errorf("GetProperties of %+v and %+v alone gives %s and %s, together %s and %s; results are in the order "+
				"of the requests", refs[0], refs[1], first, second, got[0], got[1])
			return
		}
	}
}

// checkWriteOrder writes WriteValue and a value of another type to
// WritableItem, in both orders. A refusal at the place of WriteValue alone
// belongs to the other one.
func checkWriteOrder(t *testing.T, f Fixture) {
	t.Helper()
	if f.Backend.Writer == nil || !f.WriteValue.IsValid() {
		return
	}
	good := backend.WriteRequestItem{Ref: f.WritableItem, Value: f.WriteValue}
	other := backend.WriteRequestItem{Ref: f.WritableItem, Value: otherType(f.WriteValue)}
	for at, items := range [][]backend.WriteRequestItem{{good, other}, {other, good}} {
		got, err := f.Backend.Writer.Write(context.Background(), items)
		if err != nil || len(got) != len(items) {
			t.Fatalf("Write returned %d results for %d items and the error %v", len(got), len(items), err)
		}
		if got[at].ResultID.IsError() && !got[1-at].ResultID.IsError() {
			t.Errorf("Write of Fixture.WriteValue and of a %s reports %v for the former and no error for the latter; "+
				"results are in the order of the items", other.Value.TypeName().Local, got[at].ResultID)
			return
		}
	}
}

// otherType returns a value that does not convert to the type of v: a text
// that is no number, or a number for a text.
func otherType(v xmlda.Value) xmlda.Value {
	if v.Type() == xmlda.TypeString {
		return xmlda.NewInt32(7)
	}
	return xmlda.NewString("backendtest: not a number")
}
