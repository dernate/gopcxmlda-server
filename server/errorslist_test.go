package server

import (
	"context"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// conditionBackend answers for each item, and for each property of the item
// "props", with the condition the item's name stands for.
type conditionBackend struct {
	// started says that the item "text later" has a value; nil means yes.
	started *atomic.Bool
}

var (
	vendorSuccess = xmlda.ErrorCode{QName: xmlda.QName{Space: "urn:vendor", Local: "S_VENDOR"}}
	vendorError   = xmlda.ErrorCode{QName: xmlda.QName{Space: "urn:vendor", Local: "E_VENDOR"}}
)

func (b conditionBackend) sample(name string) backend.Result[backend.ItemSample] {
	good := func(v xmlda.Value) backend.ItemSample {
		return backend.ItemSample{Value: v, Quality: xmlda.NewGoodQuality(), Timestamp: testEpoch}
	}
	switch name {
	case "unknown":
		return backend.Result[backend.ItemSample]{ResultID: xmlda.ErrUnknownItemName}
	case "vendor error":
		return backend.Result[backend.ItemSample]{ResultID: vendorError}
	case "vendor success":
		return backend.Result[backend.ItemSample]{ResultID: vendorSuccess, Value: good(xmlda.NewInt32(1))}
	case "unencodable":
		return backend.Result[backend.ItemSample]{Value: good(xmlda.NewDuration("garbage"))}
	case "text later":
		// No value, and no type to judge a ReqType by, until it started.
		if b.started != nil && !b.started.Load() {
			return backend.Result[backend.ItemSample]{Value: good(xmlda.NewNil(xmlda.QName{Space: xmlda.XSDNamespace, Local: "anyType"}))}
		}
		return backend.Result[backend.ItemSample]{Value: good(xmlda.NewString("text"))}
	case "text":
		return backend.Result[backend.ItemSample]{Value: good(xmlda.NewString("text"))}
	}
	return backend.Result[backend.ItemSample]{Value: good(xmlda.NewInt32(1))}
}

func (b conditionBackend) Read(_ context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	out := make([]backend.Result[backend.ItemSample], len(items))
	for i, it := range items {
		out[i] = b.sample(it.Ref.ItemName)
	}
	return out, nil
}

func (b conditionBackend) Write(_ context.Context, items []backend.WriteRequestItem) ([]backend.Result[backend.WriteOutcome], error) {
	out := make([]backend.Result[backend.WriteOutcome], len(items))
	for i, it := range items {
		s := b.sample(it.Ref.ItemName)
		out[i].ResultID = s.ResultID
		if s.Value.Value.IsValid() {
			out[i].Value.Value = &s.Value.Value
		}
		out[i].Value.Clamped = it.Ref.ItemName == "clamped"
	}
	return out, nil
}

func (b conditionBackend) properties() []backend.Property {
	var out []backend.Property
	for _, name := range []string{"unknown", "vendor error", "vendor success", "unencodable", "fine"} {
		s := b.sample(name)
		out = append(out, backend.Property{ID: xmlda.PropDescription, ResultID: s.ResultID, Value: s.Value.Value})
	}
	return out
}

func (b conditionBackend) GetProperties(_ context.Context, reqs []backend.PropertyRequest) ([]backend.Result[[]backend.Property], error) {
	out := make([]backend.Result[[]backend.Property], len(reqs))
	for i, r := range reqs {
		if r.Ref.ItemName == "props" {
			out[i].Value = b.properties()
		} else {
			out[i].ResultID = xmlda.ErrUnknownItemPath
		}
	}
	return out, nil
}

var (
	resultIDPattern = regexp.MustCompile(` ResultID="(?:\w+:)?(\w+)"`)
	errorsPattern   = regexp.MustCompile(`<Errors[^>]* ID="(?:\w+:)?(\w+)"[^>]*><Text>[^<]+</Text>`)
)

// checkErrorsEntries checks that raw reports exactly the conditions want, and
// has, if texts is set, one entry in Errors for each of them, or else none.
// An invalid handle counts as an E_NOSUBSCRIPTION (§3.6.2 p. 65).
func checkErrorsEntries(t *testing.T, what, raw string, texts bool, want ...string) {
	t.Helper()
	reported, explained := map[string]bool{}, map[string]bool{}
	for _, m := range resultIDPattern.FindAllStringSubmatch(raw, -1) {
		reported[m[1]] = true
	}
	if strings.Contains(raw, "<InvalidServerSubHandles") {
		reported["E_NOSUBSCRIPTION"] = true
	}
	entries := errorsPattern.FindAllStringSubmatch(raw, -1)
	for _, m := range entries {
		explained[m[1]] = true
	}
	slices.Sort(want)
	if got := slices.Sorted(maps.Keys(reported)); !slices.Equal(got, want) {
		t.Errorf("%s: ResultIDs %v, want %v", what, got, want)
	}
	if !texts {
		want = nil
	}
	if got := slices.Sorted(maps.Keys(explained)); !slices.Equal(got, want) || len(entries) != len(want) ||
		strings.Count(raw, "<Errors") != len(want) {
		t.Errorf("%s with ReturnErrorText=%v: %d Errors for %v, want one each for %v\n%s", what, texts,
			strings.Count(raw, "<Errors"), got, want, raw)
	}
}

// TestEveryResultIDHasItsErrorsEntry pins for all operations with item
// results that the two halves of an error agree. §2.6 (p.22) has each
// ResultID point "to one verbose representation of the error" in Errors,
// and a client looks the text up there by the code. It does not matter who
// found the condition: the backend, the server in the request, or the
// server in what the backend returned.
func TestEveryResultIDHasItsErrorsEntry(t *testing.T) {
	const long = `ItemName="LONG"`
	items := func(content string) string {
		var sb strings.Builder
		for _, name := range []string{"unknown", "vendor error", "vendor success", "unencodable", "clamped", "fine"} {
			sb.WriteString(`<Items ItemName="` + name + `">` + content + `</Items>`)
		}
		sb.WriteString(`<Items ` + long + `>` + content + `</Items>`)
		return sb.String()
	}
	reqTypes := `<Items ItemName="text" ReqType="xsd:int"/><Items ItemName="fine" ReqType="nope:x"/><Items ItemName="fine" MaxAge="soon" Deadband="wide"/>`
	common := []string{"E_UNKNOWNITEMNAME", "E_VENDOR", "S_VENDOR", "E_FAIL", "E_INVALIDITEMNAME"}

	for _, errorText := range []string{"true", "false"} {
		clk, started := clocktest.New(testEpoch), new(atomic.Bool)
		h, err := New(Deps{Clock: clk, Backend: backend.Backend{
			Status: newTestStatus(), Reader: conditionBackend{started: started}, Writer: conditionBackend{}, Properties: conditionBackend{},
			Browser: &testBrowser{result: backend.BrowseResult{Elements: []backend.BrowseElement{
				{Name: "a", Properties: conditionBackend{}.properties()}}}},
		}}, Config{MaxIdentifierLength: 50, ErrorText: func(c xmlda.ErrorCode, _ string) string { return "about " + c.Local }})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = h.Shutdown(context.Background()) })

		attr := `ReturnErrorText="` + errorText + `"`
		options := `<Options ` + attr + `/>`
		check := func(op, body string, want ...string) string {
			t.Helper()
			raw := readBody(t, postSOAP(t, h, strings.ReplaceAll(body, "LONG", strings.Repeat("x", 51))))
			checkErrorsEntries(t, op, raw, errorText == "true", want...)
			return raw
		}

		check("Read", opElement("Read", "", options+`<ItemList>`+items("")+reqTypes+`</ItemList>`),
			append(common, "E_BADTYPE")...)
		const value = `<Value xsi:type="xsd:int">1</Value>`
		check("Write", opElement("Write", `ReturnValuesOnReply="true"`, options+`<ItemList>`+items(value)+
			`<Items ItemName="fine"/><Items ItemName="fine"><Value xsi:type="xsd:byte">300</Value></Items></ItemList>`),
			// No E_FAIL: "unencodable" was written; only its value is missing.
			"E_UNKNOWNITEMNAME", "E_VENDOR", "S_VENDOR", "E_INVALIDITEMNAME", "E_BADTYPE", "E_RANGE", "S_CLAMP")
		check("Write without values", opElement("Write", `ReturnValuesOnReply="false"`, options+`<ItemList>`+items(value)+`</ItemList>`),
			"E_UNKNOWNITEMNAME", "E_VENDOR", "S_VENDOR", "E_INVALIDITEMNAME", "S_CLAMP")
		raw := check("Subscribe", opElement("Subscribe", `ReturnValuesOnReply="true"`, options+`<ItemList>`+items("")+reqTypes+
			`<Items ItemName="text later" ReqType="xsd:int"/></ItemList>`),
			append(common, "E_BADTYPE")...)
		handle := regexp.MustCompile(`ServerSubHandle="([^"]+)"`).FindStringSubmatch(raw)
		if handle == nil {
			t.Fatalf("no subscription: %s", raw)
		}
		// The poll finds a text where an int was asked for. At the Subscribe
		// that would have been a reason to reject the item.
		started.Store(true)
		clk.Advance(time.Second)
		check("SubscriptionPolledRefresh", opElement("SubscriptionPolledRefresh", `ReturnAllItems="true"`,
			options+`<ServerSubHandles>`+handle[1]+`</ServerSubHandles><ServerSubHandles>gone</ServerSubHandles>`),
			"E_BADTYPE", "E_FAIL", "E_NOSUBSCRIPTION", "S_VENDOR")

		const all = `ReturnAllProperties="true" ReturnPropertyValues="true" `
		check("Browse", opElement("Browse", all+attr, ""), "E_UNKNOWNITEMNAME", "E_VENDOR", "S_VENDOR", "E_FAIL")
		check("GetProperties", opElement("GetProperties", all+attr, `<ItemIDs ItemName="props"/><ItemIDs ItemName="x"/><ItemIDs `+long+`/>`),
			append(common, "E_UNKNOWNITEMPATH")...)
		check("GetProperties by name", opElement("GetProperties", attr, `<ItemIDs ItemName="props"/><PropertyNames>nope</PropertyNames>`),
			"E_UNKNOWNITEMNAME", "E_VENDOR", "S_VENDOR", "E_INVALIDPID")
	}
}

// engineReader makes the subscription engine itself assign result codes.
type engineReader struct {
	*testReader
	read func(ctx context.Context, items int) (extra int, err error)
}

func (r *engineReader) Read(ctx context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	out, _ := r.testReader.Read(ctx, items)
	if r.read == nil {
		return out, nil
	}
	extra, err := r.read(ctx, len(items))
	return append(out, make([]backend.Result[backend.ItemSample], extra)...), err
}

func (*engineReader) ReviseSamplingRates(_ context.Context, reqs []backend.RateRequest) ([]time.Duration, error) {
	out := make([]time.Duration, len(reqs))
	for i, r := range reqs {
		out[i] = 2 * r.RequestedSamplingRate
	}
	return out, nil
}

// TestEngineResultIDsHaveTheirErrorsEntry is TestEveryResultIDHasItsErrorsEntry
// for the codes that come from the subscription engine: no Reader returned
// them as an item's result.
func TestEngineResultIDsHaveTheirErrorsEntry(t *testing.T) {
	for _, texts := range []bool{true, false} {
		clk, r, hung := clocktest.New(testEpoch), &engineReader{testReader: newTestReader()}, make(chan struct{})
		h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r}, Config{
			ReapInterval: time.Hour, DefaultSamplingRate: time.Second, MaxBufferedSamplesPerItem: 1, BackendTimeout: 100 * time.Millisecond,
		}, clk)
		t.Cleanup(func() { close(hung) }) // before the Shutdown of newTestHandler
		ref := backend.ItemRef{ItemName: "A"}
		r.Set(ref, xmlda.NewInt32(0))
		options := `<Options ReturnErrorText="` + strconv.FormatBool(texts) + `"/>`

		raw := readBody(t, postSOAP(t, h, opElement("Subscribe", `ReturnValuesOnReply="false"`,
			options+`<ItemList EnableBuffering="true" RequestedSamplingRate="1000"><Items ItemName="A"/></ItemList>`)))
		checkErrorsEntries(t, "Subscribe", raw, texts, "S_UNSUPPORTEDRATE")
		handle := decodeResponseFrom[wire.SubscribeResponse](t, raw).ServerSubHandle

		check := func(what string, want ...string) {
			t.Helper()
			clk.Advance(2 * time.Second)
			raw := readBody(t, postSOAP(t, h, opElement("SubscriptionPolledRefresh", "",
				options+`<ServerSubHandles>`+handle+`</ServerSubHandles><ServerSubHandles>gone</ServerSubHandles>`)))
			checkErrorsEntries(t, what, raw, texts, append(want, "E_NOSUBSCRIPTION")...)
		}
		r.Set(ref, xmlda.NewInt32(1))
		clk.Advance(2 * time.Second)
		r.Set(ref, xmlda.NewInt32(2))
		check("overflow", "S_DATAQUEUEOVERFLOW")
		check("nothing new")
		r.read = func(context.Context, int) (int, error) {
			return 0, &backend.BackendError{Code: xmlda.ErrAccessDenied}
		}
		check("failed read, mapped", "E_ACCESS_DENIED")
		r.read = func(context.Context, int) (int, error) { return 1, nil }
		check("wrong number of results", "E_FAIL")
		r.read = func(context.Context, int) (int, error) { <-hung; return 0, nil }
		check("stuck read", "E_TIMEDOUT")
	}
}
