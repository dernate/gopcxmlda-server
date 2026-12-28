package server

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestVendorValue_CannotBreakOtherClientsResponses writes vendor-typed
// values the way one client does and reads them back the way another does.
// The response has to stay readable, for the healthy item next to them
// above all; a value no response could carry is refused as that item's
// E_BADTYPE and never reaches the backend.
func TestVendorValue_CannotBreakOtherClientsResponses(t *testing.T) {
	be, _, reader := newRWBackend(t)
	healthy := backend.ItemRef{ItemName: "healthy"}
	reader.Set(healthy, xmlda.NewInt32(7))
	for _, name := range []string{"lang", "prefixes", "unbound"} {
		reader.Set(backend.ItemRef{ItemName: name}, xmlda.NewString("initial"))
	}
	h := newTestHandler(t, be, Config{}, clock.Real{})

	item := func(name, content string) string {
		return `<Items ItemName="` + name + `" ClientItemHandle="` + name + `"><Value xsi:type="v:T">` + content + `</Value></Items>`
	}
	body := soapEnvelopeOpen + `<Write xmlns="` + xmlda.Namespace + `" xmlns:xsi="` + wire.XSINamespace +
		`" xmlns:v="urn:v" xmlns:opc="urn:not-opc" ReturnValuesOnReply="true"><ItemList>` +
		item("lang", `<a xml:lang="de"/>`) +
		item("prefixes", `<v:a/><opc:b/>`) +
		item("unbound", `<nope:a/>`) +
		`</ItemList></Write>` + soapEnvelopeClose

	raw := readBody(t, postSOAP(t, h, body))
	assertUniqueAttrs(t, []byte(raw))
	written := decodeResponseFrom[wire.WriteResponse](t, raw)
	for name, want := range map[string]xmlda.ErrorCode{
		"lang": {}, "prefixes": {}, "unbound": xmlda.ErrBadType,
	} {
		if got := itemByHandle(t, written.RItemList.Items, name).ResultID; got != want {
			t.Errorf("writing %q: ResultID %v, want %v", name, got, want)
		}
		if stored := reader.values[backend.ItemRef{ItemName: name}].IsUnknown(); stored != want.IsZero() {
			t.Errorf("%q reached the backend: %v", name, stored)
		}
	}

	raw = readBody(t, postSOAP(t, h, readRequestBody([]string{"lang", "prefixes", "healthy"})))
	assertUniqueAttrs(t, []byte(raw))
	for _, want := range []string{`<a xml:lang="de"></a>`, `<opc:b></opc:b>`, `xmlns:opc="urn:not-opc"`} {
		if !strings.Contains(raw, want) {
			t.Errorf("the response lacks %s:\n%s", want, raw)
		}
	}
	read := decodeResponseFrom[wire.ReadResponse](t, raw)
	if v := read.RItemList.Items[2].Value; v == nil || !v.Equal(xmlda.NewInt32(7)) {
		t.Errorf("the healthy item was lost: %+v", read.RItemList.Items[2])
	}
}

// TestVendorValue_NamespacesCountAgainstTheResponseLimit covers what the
// limit on the length of a namespace name leaves open: a document declares
// many of them once, uses each in every item for a few bytes, and a stored
// value repeats all of its declarations each time it is read. What bounds
// that is Config.MaxResponseBytes, and it has to while encoding.
func TestVendorValue_NamespacesCountAgainstTheResponseLimit(t *testing.T) {
	const namespaces, limit = 200, 1 << 20
	var declarations, content strings.Builder
	for i := range namespaces {
		p := "n" + strconv.Itoa(i)
		declarations.WriteString(` xmlns:` + p + `="` + p + strings.Repeat("x", 1000) + `"`)
		content.WriteString(`<` + p + `:a/>`)
	}
	write := func(items int, returnValues string) string {
		return opElement("Write", `ReturnValuesOnReply="`+returnValues+`" xmlns:v="urn:v"`+declarations.String(),
			`<ItemList>`+strings.Repeat(`<Items ItemName="x"><Value xsi:type="v:T">`+content.String()+`</Value></Items>`, items)+`</ItemList>`)
	}
	read := func(items int) string {
		return readRequestBody(slices.Repeat([]string{"x"}, items))
	}
	be, _, reader := newRWBackend(t)
	reader.Set(backend.ItemRef{ItemName: "x"}, xmlda.NewString("initial"))
	handler := func(maxResponse int64) *Handler {
		return newTestHandler(t, be, Config{MaxResponseBytes: maxResponse}, clock.Real{})
	}

	h := handler(limit)
	if f := decodeFault(t, postSOAP(t, h, write(1, "false"))); f != nil {
		t.Fatalf("storing the value: %v", f)
	}
	for name, body := range map[string]string{
		"Read a stored value":      read(1000), // would be 200 MB
		"Write and return a value": write(500, "true"),
	} {
		t.Run(name, func(t *testing.T) {
			var resp *http.Response
			allocated := allocatedDuring(func() { resp = doPostSOAP(h, body) })
			raw := readBody(t, resp)
			if strings.HasPrefix(name, "Write") {
				// The items are written, so there is no fault to answer
				// with: their results come without the values.
				if resp.StatusCode != http.StatusOK || strings.Count(raw, "<Items") != 500 || strings.Contains(raw, "<Value") {
					t.Errorf("status %d, want the 500 results without a value: %.500s", resp.StatusCode, raw)
				}
			} else if !strings.Contains(raw, "E_OUTOFMEMORY") || len(raw) > 2000 {
				t.Errorf("got %d bytes, want an E_OUTOFMEMORY fault: %.500s", len(raw), raw)
			}
			// The reading of the request, and the response up to the limit.
			if most := uint64(100*len(body) + 10*limit); allocated > most {
				t.Errorf("a request of %d bytes allocated %d bytes, want at most %d", len(body), allocated, most)
			}
		})
	}

	// Every byte counts, those of the declarations and of the prefix that an
	// xmlns on <Value> makes necessary included.
	defaultNamespace := opElement("Write", `ReturnValuesOnReply="false" xmlns:v="urn:v"`,
		`<ItemList><Items ItemName="x"><Value xmlns="urn:d" xsi:type="v:T"><a/></Value></Items></ItemList>`)
	for name, store := range map[string]string{"prefixes": write(1, "false"), "default namespace": defaultNamespace} {
		t.Run("exact size, "+name, func(t *testing.T) {
			if f := decodeFault(t, postSOAP(t, h, store)); f != nil {
				t.Fatal(f)
			}
			size := func(maxResponse int64) (int, int) {
				resp := postSOAP(t, newTestHandler(t, be, Config{MaxResponseBytes: maxResponse, MaxBufferedBytes: -1}, &steppableClock{now: testEpoch}), read(2))
				return resp.StatusCode, len(readBody(t, resp))
			}
			_, full := size(-1)
			if status, got := size(int64(full)); status != http.StatusOK || got != full {
				t.Errorf("limit of the exact size %d: status %d, %d bytes", full, status, got)
			}
			if status, _ := size(int64(full - 1)); status != http.StatusInternalServerError {
				t.Errorf("limit one byte below the size %d: status %d, want a fault", full, status)
			}
		})
	}
}

// TestVendorValue_ChangeOfNamespaceIsReported: a subscription has to notice
// that a prefix in a value now stands for another namespace, although the
// content has the same bytes.
func TestVendorValue_ChangeOfNamespaceIsReported(t *testing.T) {
	vendorValue := func(uri string) xmlda.Value {
		var iv wire.ItemValue
		if err := wire.Decode([]byte(`<Items xmlns="`+xmlda.Namespace+`" xmlns:v="urn:v" xmlns:p="`+uri+`" xmlns:xsi="`+wire.XSINamespace+
			`"><Value xsi:type="v:T"><p:a/></Value></Items>`), &iv); err != nil || iv.DecodeErr != nil {
			t.Fatal(err, iv.DecodeErr)
		}
		return *iv.Value
	}
	fake := clocktest.New(testEpoch)
	be, _, reader := newMinimalBackend()
	ref := backend.ItemRef{ItemName: "x"}
	reader.Set(ref, vendorValue("urn:1"))
	h := newTestHandler(t, be, Config{DefaultSamplingRate: time.Second}, fake)
	handle := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, subscribeRequestBody("x", "", true))).ServerSubHandle

	for _, tc := range []struct {
		uri  string
		want int // items in the answer to the poll after the value was set
	}{{"urn:1", 0}, {"urn:2", 1}, {"urn:2", 0}} {
		reader.Set(ref, vendorValue(tc.uri))
		fake.Advance(time.Second)
		raw := readBody(t, postSOAP(t, h, polledRefreshRequestBody(handle, "", 0, false)))
		got := 0
		for _, list := range decodeResponseFrom[wire.SubscriptionPolledRefreshResponse](t, raw).RItemList {
			got += len(list.Items)
		}
		if got != tc.want || got > 0 && !strings.Contains(raw, `xmlns:p="`+tc.uri+`"`) {
			t.Errorf("after the value with %s: %d items, want %d\n%s", tc.uri, got, tc.want, raw)
		}
	}
}
