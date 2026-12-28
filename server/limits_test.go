package server

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/telemetry"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// Tests for the two limits that keep a small request from producing an
// unbounded response: Config.MaxIdentifierLength (client-supplied strings
// the reply repeats) and Config.MaxResponseBytes (the encoded reply as a
// whole, whatever it is made of).

// amplifyingBackend supports every operation and resolves every item, so
// that only the server's own limits stand between a request and its reply.
func amplifyingBackend() backend.Backend {
	return backend.Backend{
		Status:     newTestStatus(),
		Reader:     successCodeReader{},
		Writer:     echoWriter{},
		Browser:    &testBrowser{},
		Properties: emptyProperties{},
	}
}

type echoWriter struct{}

func (echoWriter) Write(_ context.Context, items []backend.WriteRequestItem) ([]backend.Result[backend.WriteOutcome], error) {
	return make([]backend.Result[backend.WriteOutcome], len(items)), nil
}

type emptyProperties struct{}

func (emptyProperties) GetProperties(_ context.Context, reqs []backend.PropertyRequest) ([]backend.Result[[]backend.Property], error) {
	return make([]backend.Result[[]backend.Property], len(reqs)), nil
}

const echoAllOptions = `<Options ReturnItemPath="true" ReturnItemName="true" ReturnDiagnosticInfo="true"/>`

func soapBody(inner string) string {
	return soapEnvelopeOpen + inner + soapEnvelopeClose
}

func opElement(name, attrs, inner string) string {
	return soapBody(`<` + name + ` xmlns="` + xmlda.Namespace + `" xmlns:xsd="` + xmlda.XSDNamespace +
		`" xmlns:xsi="` + wire.XSINamespace + `" ` + attrs + `>` + inner + `</` + name + `>`)
}

// TestDefaults_ListLevelStringsAreNotMultipliedPerItem sends, against the
// DEFAULT configuration, the requests whose one shared string used to be
// repeated in every item of the reply: 100 KB in, 500 MB out.
func TestDefaults_ListLevelStringsAreNotMultipliedPerItem(t *testing.T) {
	const n = 300
	long := strings.Repeat("'", 50_000)
	items := strings.Repeat(`<Items ItemName="A"/>`, n)
	writeItems := strings.Repeat(`<Items ItemName="A"><Value xsi:type="xsd:int">1</Value></Items>`, n)
	cases := map[string]string{
		"Read list ItemPath":    opElement("Read", "", echoAllOptions+`<ItemList ItemPath="`+long+`">`+items+`</ItemList>`),
		"Read request ItemPath": opElement("Read", `ItemPath="`+long+`"`, echoAllOptions+`<ItemList>`+items+`</ItemList>`),
		"Write list ItemPath":   opElement("Write", `ReturnValuesOnReply="true"`, echoAllOptions+`<ItemList ItemPath="`+long+`">`+writeItems+`</ItemList>`),
		"Subscribe list ItemPath": opElement("Subscribe", `ReturnValuesOnReply="true"`,
			echoAllOptions+`<ItemList ItemPath="`+long+`">`+items+`</ItemList>`),
		"Subscribe request ItemPath": opElement("Subscribe", `ReturnValuesOnReply="true" ItemPath="`+long+`"`,
			echoAllOptions+`<ItemList>`+items+`</ItemList>`),
		"GetProperties ItemPath": opElement("GetProperties", `ItemPath="`+long+`"`,
			strings.Repeat(`<ItemIDs ItemName="A"/>`, n)),
		"GetProperties unknown name": opElement("GetProperties", `xmlns:v="urn:v"`,
			strings.Repeat(`<ItemIDs ItemName="A"/>`, n)+`<PropertyNames>v:`+strings.Repeat("n", 50_000)+`</PropertyNames>`),
		"GetProperties unknown namespace": opElement("GetProperties", `xmlns:v="`+long+`"`,
			strings.Repeat(`<ItemIDs ItemName="A"/>`, n)+`<PropertyNames>v:n</PropertyNames>`),
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			h := newTestHandler(t, amplifyingBackend(), Config{}, nil)
			resp := postSOAP(t, h, body)
			raw := readBody(t, resp)
			if len(raw) > 2*len(body) {
				t.Errorf("a %d-byte request produced a %d-byte response", len(body), len(raw))
			}
			if resp.StatusCode != http.StatusInternalServerError || !strings.Contains(raw, "E_OUTOFMEMORY") {
				t.Errorf("status %d, want an E_OUTOFMEMORY fault; response starts: %.300s", resp.StatusCode, raw)
			}
			if n := h.subs.Count(); n != 0 {
				t.Errorf("a refused request left %d subscriptions behind", n)
			}
		})
	}
}

// TestOverlongItemIdentifier_IsThatItemsOwnCondition: a string belonging
// to one item costs the client that item, not its neighbors, and the
// rejected item never reaches the backend.
func TestOverlongItemIdentifier_IsThatItemsOwnCondition(t *testing.T) {
	long := strings.Repeat("x", 65)
	fits := strings.Repeat("y", 64) // exactly at the limit: accepted
	attrs := map[string]struct {
		attr string
		want xmlda.ErrorCode
	}{
		"ItemName":         {`ItemName="` + long + `"`, xmlda.ErrInvalidItemName},
		"ItemPath":         {`ItemName="A" ItemPath="` + long + `"`, xmlda.ErrInvalidItemPath},
		"ClientItemHandle": {`ItemName="A" ClientItemHandle="` + long + `"`, xmlda.ErrOutOfMemory},
		"ReqType":          {`ItemName="A" ReqType="xsd:` + long + `"`, xmlda.ErrBadType},
	}
	good := `ItemName="` + fits + `" ItemPath="` + fits + `"`
	goodWithHandle := good + ` ClientItemHandle="` + fits + `"`
	const val = `<Value xsi:type="xsd:int">1</Value>`

	for name, tc := range attrs {
		check := func(t *testing.T, bad, ok xmlda.ErrorCode) {
			t.Helper()
			if bad != tc.want {
				t.Errorf("over-long %s: ResultID %v, want %v", name, bad, tc.want)
			}
			if ok.IsError() {
				t.Errorf("the item exactly at the limit was damaged: %v", ok)
			}
		}
		newHandler := func(t *testing.T) (*Handler, *countingBackend) {
			cb := &countingBackend{}
			return newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: cb, Writer: cb, Properties: cb},
				Config{MaxIdentifierLength: 64, MaxResponseBytes: -1, MaxBufferedBytes: -1}, nil), cb
		}
		checkForwarded := func(t *testing.T, cb *countingBackend) {
			t.Helper()
			if cb.items != 1 {
				t.Errorf("%d items reached the backend, want only the acceptable one", cb.items)
			}
		}
		t.Run("Read/"+name, func(t *testing.T) {
			h, cb := newHandler(t)
			got := decodeResponse[wire.ReadResponse](t, postSOAP(t, h, opElement("Read", "",
				`<ItemList><Items `+tc.attr+`/><Items `+goodWithHandle+`/></ItemList>`)))
			check(t, got.RItemList.Items[0].ResultID, got.RItemList.Items[1].ResultID)
			checkForwarded(t, cb)
		})
		if !strings.HasPrefix(name, "ReqType") { // a Write item has none
			t.Run("Write/"+name, func(t *testing.T) {
				h, cb := newHandler(t)
				got := decodeResponse[wire.WriteResponse](t, postSOAP(t, h, opElement("Write", `ReturnValuesOnReply="false"`,
					`<ItemList><Items `+tc.attr+`>`+val+`</Items><Items `+goodWithHandle+`>`+val+`</Items></ItemList>`)))
				check(t, got.RItemList.Items[0].ResultID, got.RItemList.Items[1].ResultID)
				checkForwarded(t, cb)
			})
		}
		t.Run("Subscribe/"+name, func(t *testing.T) {
			h, cb := newHandler(t)
			got := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, opElement("Subscribe", `ReturnValuesOnReply="true"`,
				`<ItemList><Items `+tc.attr+`/><Items `+goodWithHandle+`/></ItemList>`)))
			check(t, got.RItemList.Items[0].ItemValue.ResultID, got.RItemList.Items[1].ItemValue.ResultID)
			checkForwarded(t, cb)
		})
		if name != "ItemName" && name != "ItemPath" {
			continue // GetProperties' ItemIDs carry nothing else
		}
		t.Run("GetProperties/"+name, func(t *testing.T) {
			h, cb := newHandler(t)
			got := decodeResponse[wire.GetPropertiesResponse](t, postSOAP(t, h, opElement("GetProperties", "",
				`<ItemIDs `+tc.attr+`/><ItemIDs `+good+`/>`)))
			check(t, got.PropertyLists[0].ResultID, got.PropertyLists[1].ResultID)
			checkForwarded(t, cb)
		})
	}
}

// countingBackend counts the items it is handed and accepts them all.
type countingBackend struct{ items int }

func (c *countingBackend) Read(ctx context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	c.items += len(items)
	return successCodeReader{}.Read(ctx, items)
}

func (c *countingBackend) Write(ctx context.Context, items []backend.WriteRequestItem) ([]backend.Result[backend.WriteOutcome], error) {
	c.items += len(items)
	return echoWriter{}.Write(ctx, items)
}

func (c *countingBackend) GetProperties(ctx context.Context, reqs []backend.PropertyRequest) ([]backend.Result[[]backend.Property], error) {
	c.items += len(reqs)
	return emptyProperties{}.GetProperties(ctx, reqs)
}

// TestOverlongRequestString_Faults covers every string that belongs to a
// request as a whole, for each of the eight operations: one byte over the
// limit is refused with a text naming the field, and exactly at the limit
// the same request is served. MaxResponseBytes is off, so that only the
// check under test can produce the fault.
func TestOverlongRequestString_Faults(t *testing.T) {
	const limit = 64
	const item = `<ItemList><Items ItemName="A"/></ItemList>`
	const writeItems = `<Items ItemName="A"><Value xsi:type="xsd:int">1</Value></Items>`
	const noValues = `ReturnValuesOnReply="false"`
	inList := func(attr, items string) string { return `<ItemList ` + attr + `>` + items + `</ItemList>` }

	type tc struct {
		name, field, code string
		body              func(s string) string
		// refused is set where a string at the limit is still not a
		// request that can succeed, for an unrelated reason.
		refused string
	}
	var cases []tc
	add := func(name, field, code string, body func(s string) string) {
		cases = append(cases, tc{name: name, field: field, code: code, body: body})
	}
	const oom = "E_OUTOFMEMORY"

	for _, attr := range []string{"ClientRequestHandle", "LocaleID"} {
		a := func(s string) string { return attr + `="` + s + `"` }
		opt := func(s string) string { return `<Options ` + a(s) + `/>` }
		add("GetStatus/"+attr, attr, oom, func(s string) string { return opElement("GetStatus", a(s), "") })
		add("Read/"+attr, attr, oom, func(s string) string { return opElement("Read", "", opt(s)+item) })
		add("Write/"+attr, attr, oom, func(s string) string { return opElement("Write", noValues, opt(s)+inList("", writeItems)) })
		add("Subscribe/"+attr, attr, oom, func(s string) string { return opElement("Subscribe", noValues, opt(s)+item) })
		cases = append(cases, tc{"SubscriptionPolledRefresh/" + attr, attr, oom, func(s string) string {
			return opElement("SubscriptionPolledRefresh", "", opt(s)+`<ServerSubHandles>x</ServerSubHandles>`)
		}, "E_NOSUBSCRIPTION"})
		add("Browse/"+attr, attr, oom, func(s string) string { return opElement("Browse", a(s), "") })
		add("GetProperties/"+attr, attr, oom, func(s string) string { return opElement("GetProperties", a(s), `<ItemIDs ItemName="A"/>`) })
	}
	add("SubscriptionCancel/ClientRequestHandle", "ClientRequestHandle", oom, func(s string) string {
		return opElement("SubscriptionCancel", `ServerSubHandle="x" ClientRequestHandle="`+s+`"`, "")
	})

	// The hierarchical parameters, each at both levels it can be given on.
	for field, attr := range map[string]func(s string) string{
		"ItemPath":       func(s string) string { return `ItemPath="` + s + `"` },
		"ReqType":        func(s string) string { return `ReqType="xsd:` + s + `"` },
		"namespace name": func(s string) string { return `xmlns:v="` + s + `" ReqType="v:t"` },
	} {
		add("Read/request "+field, field, oom, func(s string) string { return opElement("Read", attr(s), item) })
		add("Read/list "+field, field, oom, func(s string) string { return opElement("Read", "", inList(attr(s), `<Items ItemName="A"/>`)) })
		add("Subscribe/request "+field, field, oom, func(s string) string { return opElement("Subscribe", noValues+" "+attr(s), item) })
		add("Subscribe/list "+field, field, oom, func(s string) string {
			return opElement("Subscribe", noValues, inList(attr(s), `<Items ItemName="A"/>`))
		})
	}
	add("Write/list ItemPath", "ItemPath", oom, func(s string) string {
		return opElement("Write", noValues, inList(`ItemPath="`+s+`"`, writeItems))
	})
	add("GetProperties/ItemPath", "ItemPath", oom, func(s string) string {
		return opElement("GetProperties", `ItemPath="`+s+`"`, `<ItemIDs ItemName="A"/>`)
	})
	add("Browse/ItemName", "ItemName", "E_INVALIDITEMNAME", func(s string) string { return opElement("Browse", `ItemName="`+s+`"`, "") })
	add("Browse/ItemPath", "ItemPath", "E_INVALIDITEMPATH", func(s string) string { return opElement("Browse", `ItemPath="`+s+`"`, "") })

	for op, inner := range map[string]string{"Browse": "", "GetProperties": `<ItemIDs ItemName="A"/>`} {
		add(op+"/PropertyNames", "PropertyNames", oom, func(s string) string {
			return opElement(op, "", inner+`<PropertyNames>`+s+`</PropertyNames>`)
		})
		add(op+"/PropertyNames namespace", "namespace name", oom, func(s string) string {
			return opElement(op, `xmlns:v="`+s+`"`, inner+`<PropertyNames>v:n</PropertyNames>`)
		})
	}

	// A namespace name counts wherever it is declared, on an item too, and
	// whatever it is used for.
	for where, items := range map[string]func(s string) string{
		"item ReqType": func(s string) string { return `<Items ItemName="A" xmlns:v="` + s + `" ReqType="v:t"/>` },
		"unused":       func(s string) string { return `<Items ItemName="A"/><Items ItemName="B" xmlns="` + s + `"/>` },
	} {
		add("Read/"+where+" namespace", "namespace name", oom, func(s string) string { return opElement("Read", "", inList("", items(s))) })
		add("Subscribe/"+where+" namespace", "namespace name", oom, func(s string) string { return opElement("Subscribe", noValues, inList("", items(s))) })
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newTestHandler(t, amplifyingBackend(), Config{MaxIdentifierLength: limit, MaxResponseBytes: -1, MaxBufferedBytes: -1}, nil)

			long := strings.Repeat("x", limit+1)
			f := decodeFault(t, postSOAP(t, h, c.body(long)))
			if f == nil || f.Code.Local != c.code || !strings.HasPrefix(f.Text, c.field+" is longer than") {
				t.Fatalf("got %+v, want an %s fault about %s", f, c.code, c.field)
			}
			if strings.Contains(f.Text, long) {
				t.Error("the fault repeats the string it rejected")
			}

			f = decodeFault(t, postSOAP(t, h, c.body(strings.Repeat("x", limit))))
			switch {
			case c.refused == "" && f != nil:
				t.Errorf("exactly at the limit: got %+v, want no fault", f)
			case c.refused != "" && (f == nil || f.Code.Local != c.refused):
				t.Errorf("exactly at the limit: got %+v, want %s", f, c.refused)
			}
		})
	}
}

// TestMaxResponseBytes_EveryOperationFaultsInsteadOfGrowing gives the
// backend, not the client, the oversized part, which no request limit can
// see, and checks the fault is well-formed, small, and logged. Write is the
// exception; see TestHandleWrite_ResponseTooLarge.
func TestMaxResponseBytes_EveryOperationFaultsInsteadOfGrowing(t *testing.T) {
	big := strings.Repeat("v", 20_000)
	st := newTestStatus()
	r := newTestReader()
	r.Set(backend.ItemRef{ItemName: "A"}, xmlda.NewString(big))
	props := []backend.Property{{ID: xmlda.PropDescription, Value: xmlda.NewString(big)}}
	be := backend.Backend{
		Status: st, Reader: r, Writer: echoWriter{},
		Browser:    &testBrowser{result: backend.BrowseResult{Elements: []backend.BrowseElement{{Name: big}}}},
		Properties: &testProperties{props: map[backend.ItemRef][]backend.Property{{ItemName: "A"}: props}},
	}
	const item = `<ItemList><Items ItemName="A"/></ItemList>`
	cases := map[string]string{
		"Read":          opElement("Read", "", item),
		"Browse":        opElement("Browse", "", ""),
		"GetProperties": opElement("GetProperties", `ReturnAllProperties="true" ReturnPropertyValues="true"`, `<ItemIDs ItemName="A"/>`),
		"Subscribe":     opElement("Subscribe", `ReturnValuesOnReply="true"`, item),
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			log := &recordingLogger{}
			h, err := New(Deps{Backend: be, Logger: log}, Config{MaxResponseBytes: 10_000})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = h.Shutdown(context.Background()) }()
			resp := postSOAP(t, h, body)
			raw := readBody(t, resp)
			if resp.StatusCode != http.StatusInternalServerError || !strings.Contains(raw, "E_OUTOFMEMORY") {
				t.Fatalf("status %d, want an E_OUTOFMEMORY fault: %.300s", resp.StatusCode, raw)
			}
			if len(raw) > 2_000 {
				t.Errorf("the fault itself is %d bytes long", len(raw))
			}
			if !strings.Contains(strings.Join(log.Lines(), "\n"), "limit Config.MaxResponseBytes") {
				t.Errorf("nothing told the operator which limit was hit: %v", log.Lines())
			}
			if n := h.subs.Count(); n != 0 {
				t.Errorf("%d subscriptions survive whose handle the client never got", n)
			}
			// The same reply passes once the limit allows it.
			h2 := newTestHandler(t, be, Config{MaxResponseBytes: 100_000}, nil)
			if resp := postSOAP(t, h2, body); resp.StatusCode != http.StatusOK {
				t.Errorf("below the limit: status %d, want 200", resp.StatusCode)
			}
		})
	}
}

// TestLimitedBuffer_NeverHoldsMoreThanItsLimit pins that the limit is
// enforced while encoding, not on the finished document.
func TestLimitedBuffer_NeverHoldsMoreThanItsLimit(t *testing.T) {
	b := &limitedBuffer{limit: 10}
	if _, err := b.Write([]byte("0123456789")); err != nil {
		t.Fatalf("a write up to the limit failed: %v", err)
	}
	if _, err := b.Write([]byte("x")); err == nil || !b.exceeded || b.buf.Len() != 10 {
		t.Fatalf("err=%v exceeded=%v len=%d, want a refusal at 10 bytes", err, b.exceeded, b.buf.Len())
	}
	unlimited := &limitedBuffer{limit: -1}
	if _, err := unlimited.Write(make([]byte, 1000)); err != nil {
		t.Fatalf("a negative limit must mean none: %v", err)
	}
}

// TestFaultText_IsBounded: a fault text can quote the client's malformed
// input, so it needs a bound of its own, and must not cut a rune in half.
func TestFaultText_IsBounded(t *testing.T) {
	h := newTestHandler(t, amplifyingBackend(), Config{}, nil)
	body := opElement("Read", `MaxAge="`+strings.Repeat("ü", 100_000)+`"`, `<ItemList><Items ItemName="A"/></ItemList>`)
	f := decodeFault(t, postSOAP(t, h, body))
	if f == nil || len(f.Text) > maxFaultTextLen {
		t.Fatalf("fault text of %d bytes, want at most %d", len(f.Text), maxFaultTextLen)
	}
	if strings.ContainsRune(f.Text, '\uFFFD') {
		t.Error("the text was cut in the middle of a character")
	}
}

func TestConfig_ResponseLimitDefaults(t *testing.T) {
	d := Config{}.WithDefaults()
	if d.MaxIdentifierLength != 1024 || d.MaxResponseBytes != 32<<20 {
		t.Errorf("defaults: MaxIdentifierLength=%d MaxResponseBytes=%d", d.MaxIdentifierLength, d.MaxResponseBytes)
	}
	u := Config{MaxIdentifierLength: -1, MaxResponseBytes: -1}.WithDefaults()
	if u.MaxIdentifierLength != -1 || u.MaxResponseBytes != -1 {
		t.Error("a negative value must survive WithDefaults as \"no limit\"")
	}
	h := newTestHandler(t, amplifyingBackend(), Config{MaxIdentifierLength: -1}, nil)
	resp := postSOAP(t, h, opElement("GetStatus", `ClientRequestHandle="`+strings.Repeat("x", 5000)+`"`, ""))
	if resp.StatusCode != http.StatusOK {
		t.Errorf("status %d with the limit disabled, want 200", resp.StatusCode)
	}
}

// catalogBrowser serves total elements in pages of the size it is asked
// for, answering every requested property of every element — with
// E_INVALIDPID, as backend.BrowseRequest documents for unknown names.
type catalogBrowser struct {
	total      int
	properties int // properties handed out so far
}

func (b *catalogBrowser) Browse(_ context.Context, req backend.BrowseRequest) (backend.BrowseResult, error) {
	from, _ := strconv.Atoi(req.ContinuationPoint)
	to := b.total
	if req.MaxElementsReturned > 0 {
		to = min(to, from+req.MaxElementsReturned)
	}
	var res backend.BrowseResult
	for i := from; i < to; i++ {
		el := backend.BrowseElement{Name: "e" + strconv.Itoa(i)}
		for _, n := range req.PropertyNames {
			el.Properties = append(el.Properties, backend.Property{Name: n.Local, Namespace: n.Space, ResultID: xmlda.ErrInvalidPID})
			b.properties++
		}
		res.Elements = append(res.Elements, el)
	}
	if to < b.total {
		res.MoreElements, res.ContinuationPoint = true, strconv.Itoa(to)
	}
	return res, nil
}

func browseWithNames(names int, cont string) string {
	var sb strings.Builder
	for i := range names {
		fmt.Fprintf(&sb, "<PropertyNames>v:n%d</PropertyNames>", i)
	}
	return opElement("Browse", `xmlns:v="urn:v" ContinuationPoint="`+cont+`"`, sb.String())
}

// TestHandleBrowse_PropertyNamesShrinkThePage: names multiply with
// elements. The page gets smaller, the request does not fail, and paging
// still delivers every element exactly once.
func TestHandleBrowse_PropertyNamesShrinkThePage(t *testing.T) {
	const total = 60
	b := &catalogBrowser{total: total}
	be, _, _ := newMinimalBackend()
	be.Browser = b
	h := newTestHandler(t, be, Config{MaxBrowseElements: 50}, nil)

	seen, pages, cont := 0, 0, ""
	for {
		before := b.properties
		got := decodeResponse[wire.BrowseResponse](t, postSOAP(t, h, browseWithNames(100, cont)))
		if n, most := b.properties-before, 50*len(standardPropertyNames); n > most {
			t.Fatalf("one page asked the backend for %d properties, want at most %d", n, most)
		}
		for _, el := range got.Elements {
			if want := "e" + strconv.Itoa(seen); el.Name != want {
				t.Fatalf("element %d is %q, want %q", seen, el.Name, want)
			}
			seen++
		}
		pages++
		if !got.MoreElements {
			break
		}
		cont = got.ContinuationPoint
	}
	if seen != total || pages < 2 {
		t.Errorf("got %d elements in %d pages, want all %d in several", seen, pages, total)
	}

	// A request for no more than the standard properties is not affected.
	got := decodeResponse[wire.BrowseResponse](t, postSOAP(t, h, browseWithNames(len(standardPropertyNames), "")))
	if len(got.Elements) != 50 {
		t.Errorf("got %d elements for %d names, want the full page of 50", len(got.Elements), len(standardPropertyNames))
	}
}

// TestHandleBrowse_ManyPropertyNames_DefaultConfig is the audit's request:
// 1000 invented names against 5000 elements, 35 KB in and 345 MB out.
func TestHandleBrowse_ManyPropertyNames_DefaultConfig(t *testing.T) {
	t.Parallel() // own handler and backend, nothing global
	be, _, _ := newMinimalBackend()
	be.Browser = &catalogBrowser{total: 5000}
	h := newTestHandler(t, be, Config{}, nil)
	raw := readBody(t, postSOAP(t, h, browseWithNames(1000, "")))
	got := decodeResponseFrom[wire.BrowseResponse](t, raw)
	if len(got.Elements) == 0 || !got.MoreElements || got.ContinuationPoint == "" {
		t.Errorf("got %d elements, MoreElements=%v: want a usable first page", len(got.Elements), got.MoreElements)
	}
	if len(raw) > 10<<20 {
		t.Errorf("the response is %d bytes long", len(raw))
	}
}

// causeMetrics records requests and the causes of request errors.
type causeMetrics struct {
	telemetry.Metrics
	mu       sync.Mutex
	causes   []string
	requests []string // operations counted as requests
	subs     []string // causes of subscription errors
}

func newCauseMetrics() *causeMetrics { return &causeMetrics{Metrics: telemetry.NoopMetrics()} }

func (m *causeMetrics) IncRequest(operation string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.requests = append(m.requests, operation)
}

func (m *causeMetrics) IncRequestError(operation, cause string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.causes = append(m.causes, operation+":"+cause)
}

func (m *causeMetrics) IncSubscriptionError(cause string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.subs = append(m.subs, cause)
}

func (m *causeMetrics) subscriptionErrors() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.subs)
}

func (m *causeMetrics) count(cause string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, c := range m.causes {
		if c == cause {
			n++
		}
	}
	return n
}

// TestLimitRefusals_TellTheOperatorWhichLimit: whoever runs a plant that
// legitimately exceeds a default has to find out which field to raise,
// from the log, from the metric, and from what the client's user reports.
func TestLimitRefusals_TellTheOperatorWhichLimit(t *testing.T) {
	long := strings.Repeat("x", 200)
	r := newTestReader()
	r.Set(backend.ItemRef{ItemName: "A"}, xmlda.NewString(strings.Repeat("v", 5000)))
	cases := map[string]struct {
		body, cause, log, text string
	}{
		"response": {readRequestBody([]string{"A"}), "Read:response_too_large",
			"WARN request refused by a configured limit operation Read limit Config.MaxResponseBytes value 4000",
			"larger than the 4000 bytes this server is configured to send"},
		"request identifier": {opElement("Browse", `ItemPath="`+long+`"`, ""), "Browse:identifier_too_long",
			"WARN request refused by a configured limit operation Browse limit Config.MaxIdentifierLength value 100 field ItemPath",
			"ItemPath is longer than the 100 bytes this server is configured to accept"},
		"namespace name": {opElement("Browse", `xmlns:v="`+long+`"`, ""), "Browse:identifier_too_long",
			"WARN request refused by a configured limit operation Browse limit Config.MaxIdentifierLength value 100 field namespace name",
			"namespace name is longer than the 100 bytes this server is configured to accept"},
		"item identifier": {opElement("Read", "", `<ItemList><Items ItemName="`+long+`"/><Items ItemName="`+long+`"/><Items ItemName="B"/></ItemList>`), "",
			"WARN items refused by a configured limit operation Read limit Config.MaxIdentifierLength value 100 items 2", ""},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			log, metrics := &recordingLogger{}, newCauseMetrics()
			be := backend.Backend{Status: newTestStatus(), Reader: r, Browser: &testBrowser{}}
			h, err := New(Deps{Backend: be, Logger: log, Metrics: metrics}, Config{MaxIdentifierLength: 100, MaxResponseBytes: 4000})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = h.Shutdown(context.Background()) }()
			raw := readBody(t, postSOAP(t, h, tc.body))
			if lines := log.Lines(); len(lines) != 1 || lines[0] != tc.log {
				t.Errorf("log %q\nwant %q", lines, tc.log)
			}
			if !strings.Contains(raw, tc.text) {
				t.Errorf("the fault does not say %q: %s", tc.text, raw)
			}
			if tc.cause == "" {
				if len(metrics.causes) != 0 {
					t.Errorf("a served request was counted as failed: %v", metrics.causes)
				}
			} else if len(metrics.causes) != 1 || metrics.count(tc.cause) != 1 {
				t.Errorf("counted %v, want %s once", metrics.causes, tc.cause)
			}
		})
	}
}
