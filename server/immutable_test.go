package server

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestVendorValue_ChangingWhatRawReturnsChangesNoReply: a backend that writes
// into the bytes or the map that Value.Raw returned used to have the whole
// reply refused, or sent with a document that is not well-formed.
func TestVendorValue_ChangingWhatRawReturnsChangesNoReply(t *testing.T) {
	const content = `xsi:type="v:T"><v:a>1</v:a>`
	for name, value := range map[string]string{
		"value": `<Value xmlns:v="urn:v" ` + content + `</Value>`,
		"element": `<Value xmlns:v="urn:v" xmlns:p="` + xmlda.Namespace + `" xsi:type="p:ArrayOfAnyType"><anyType ` + content + `</anyType>` +
			`<anyType xsi:type="p:ArrayOfAnyType"><anyType ` + content + `</anyType></anyType></Value>`,
	} {
		t.Run(name, func(t *testing.T) {
			r := newTestReader()
			ref := backend.ItemRef{ItemName: "A"}
			r.Set(ref, xmlda.NewInt32(1))
			h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r, Writer: &storingWriter{r: r}}, Config{}, clocktest.New(testEpoch))
			readBody(t, postSOAP(t, h, opElement("Write", ``, `<ItemList>`+writeItem("A", value)+`</ItemList>`)))
			read := func() string { return readBody(t, postSOAP(t, h, readRequestBody([]string{"A"}))) }
			want := read()
			if !strings.Contains(want, "a>1</") || !strings.Contains(want, `"urn:v"`) {
				t.Fatal("the value was not written:\n", want)
			}
			changed := 0
			var change func(v xmlda.Value)
			change = func(v xmlda.Value) {
				if raw, err := v.Raw(); err == nil {
					changed++
					raw.InnerXML[0] = 'x'
					raw.Namespaces["v"] = "urn:other"
					raw.Namespaces["bad prefix"] = "urn:x"
				}
				if array, err := v.Array(); err == nil {
					elems, _ := array.Any()
					for i := range elems {
						change(elems[i])
						elems[i] = xmlda.NewInt32(1)
					}
				}
			}
			change(r.values[ref])
			if got := read(); changed == 0 || got != want {
				t.Errorf("after %d changes:\n%s\nwant\n%s", changed, got, want)
			}
		})
	}
}

// changingBackend changes the lists it is given, and those it returned.
type changingBackend struct{ locales []string }

func (b changingBackend) GetStatus(context.Context) (backend.ServerStatus, error) {
	return backend.ServerStatus{State: xmlda.ServerStateRunning, StartTime: testEpoch, SupportedLocaleIDs: b.locales}, nil
}

func (b changingBackend) Browse(_ context.Context, req backend.BrowseRequest) (backend.BrowseResult, error) {
	clear(req.PropertyNames)
	return backend.BrowseResult{Elements: []backend.BrowseElement{{Name: "A", IsItem: true, Ref: &backend.ItemRef{ItemName: "A"}}}}, nil
}

func (b changingBackend) GetProperties(_ context.Context, reqs []backend.PropertyRequest) ([]backend.Result[[]backend.Property], error) {
	for _, r := range reqs {
		clear(r.Names)
	}
	return make([]backend.Result[[]backend.Property], len(reqs)), nil
}

// TestReply_DoesNotDependOnTheListsOfTheBackend: the server goes on to use the
// names it has asked for, and keeps the locales for StatusCacheTTL.
func TestReply_DoesNotDependOnTheListsOfTheBackend(t *testing.T) {
	b := changingBackend{locales: []string{"de-DE", "en-US"}}
	h := newTestHandler(t, backend.Backend{Status: b, Reader: newTestReader(), Browser: b, Properties: b}, Config{StatusCacheTTL: time.Hour}, nil)
	for op, items := range map[string]string{"Browse": "", "GetProperties": `<ItemIDs ItemName="A"/>`} {
		raw := readBody(t, postSOAP(t, h, opElement(op, "", items+`<PropertyNames>quality</PropertyNames>`)))
		if !strings.Contains(raw, "quality") || !strings.Contains(raw, "E_INVALIDPID") {
			t.Errorf("%s: want E_INVALIDPID for the property quality:\n%s", op, raw)
		}
	}
	copy(b.locales, []string{"fr-FR", "it-IT"})
	raw := readBody(t, postSOAP(t, h, opElement("Read", "", `<ItemList><Items ItemName="A"/></ItemList>`)))
	if !strings.Contains(raw, `RevisedLocaleID="de-DE"`) {
		t.Errorf("want the locale that the backend reported first:\n%s", raw)
	}
}
