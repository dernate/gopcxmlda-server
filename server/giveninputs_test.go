package server

import (
	"context"
	"regexp"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// inputsBackend answers each call the same, and before it does so it changes all
// it was given, if clears.
type inputsBackend struct{ clears bool }

func wipe[T any](b inputsBackend, items []T) {
	if b.clears {
		clear(items)
	}
}

func (b inputsBackend) sample(ref backend.ItemRef) backend.ItemSample {
	return backend.ItemSample{Value: xmlda.NewString("value of " + ref.ItemName), Timestamp: testEpoch}
}

func (b inputsBackend) Read(_ context.Context, items []backend.ReadRequestItem) (readResults, error) {
	out := make(readResults, len(items))
	for i, it := range items {
		out[i].Value = b.sample(it.Ref)
	}
	wipe(b, items)
	return out, nil
}

func (b inputsBackend) Write(_ context.Context, items []backend.WriteRequestItem) (writeResults, error) {
	out := make(writeResults, len(items))
	for _, it := range items {
		if b.clears && it.Quality != nil && it.Timestamp != nil {
			*it.Quality, *it.Timestamp = xmlda.NewQuality(xmlda.QualityBad, xmlda.LimitNone, 0), time.Time{}
		}
	}
	wipe(b, items)
	return out, nil
}

func (b inputsBackend) Browse(_ context.Context, req backend.BrowseRequest) (backend.BrowseResult, error) {
	wipe(b, req.PropertyNames)
	return backend.BrowseResult{Elements: []backend.BrowseElement{{Name: "A", IsItem: true, Ref: &backend.ItemRef{ItemName: "A"}}}}, nil
}

func (b inputsBackend) GetProperties(_ context.Context, reqs []backend.PropertyRequest) ([]backend.Result[[]backend.Property], error) {
	out := make([]backend.Result[[]backend.Property], len(reqs))
	for i, r := range reqs {
		out[i].Value = []backend.Property{{ID: xmlda.PropHighEU, Value: xmlda.NewFloat64(10)}, {ID: xmlda.PropLowEU, Value: xmlda.NewFloat64(0)}}
		wipe(b, r.Names)
	}
	wipe(b, reqs)
	return out, nil
}

func (b inputsBackend) ReviseSamplingRates(_ context.Context, reqs []backend.RateRequest) ([]time.Duration, error) {
	wipe(b, reqs)
	return make([]time.Duration, len(reqs)), nil // no opinion
}

type watchedInputs struct{ inputsBackend }

func (b watchedInputs) WatchItems(ctx context.Context, items []backend.WatchRequest) (<-chan backend.ChangeEvent, error) {
	wipe(b.inputsBackend, items)
	ch := make(chan backend.ChangeEvent)
	go func() { <-ctx.Done(); close(ch) }()
	return ch, nil
}

// TestInputs_AreTheBackends: package backend promises that what a method is given
// may be changed. No reply may show it.
func TestInputs_AreTheBackends(t *testing.T) {
	handle := regexp.MustCompile(`ServerSubHandle="([^"]+)"`)
	const list = `<ItemList><Items ItemName="A" ClientItemHandle="a" RequestedSamplingRate="700" Deadband="10"/><Items ItemName="B" ClientItemHandle="b"/></ItemList>`
	const written = `<Value xsi:type="xsd:int">1</Value><Quality QualityField="uncertain"/>`
	replies := func(b inputsBackend, r backend.Reader) (all []string) {
		clk := clocktest.New(testEpoch)
		h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r, Writer: b, Browser: b, Properties: b}, Config{}, clk)
		do := func(body string) string { return readBody(t, postSOAP(t, h, body)) }
		all = append(all,
			do(opElement("Read", "", list)),
			do(writeBody("true", diagOptions, writeItem("A", written)+`<Items ItemName="B" Timestamp="2024-01-01T00:00:00Z">`+written+`</Items>`)),
			do(opElement("Browse", "", `<PropertyNames>quality</PropertyNames>`)),
			do(opElement("GetProperties", "", `<ItemIDs ItemName="A"/><ItemIDs ItemName="B"/><PropertyNames>quality</PropertyNames>`)))
		sub := do(opElement("Subscribe", `ReturnValuesOnReply="true"`, list))
		m := handle.FindStringSubmatch(sub)
		if m == nil {
			t.Fatal("no subscription:\n", sub)
		}
		clk.Advance(time.Second)
		for _, s := range []string{sub, do(refreshBody("true", m[1]))} {
			all = append(all, regexp.MustCompile(m[1]).ReplaceAllString(s, "HANDLE"))
		}
		return all
	}
	for name, reader := range map[string]func(inputsBackend) backend.Reader{
		"polled":  func(b inputsBackend) backend.Reader { return b },
		"watched": func(b inputsBackend) backend.Reader { return watchedInputs{b} },
	} {
		kept, changed := inputsBackend{}, inputsBackend{clears: true}
		want, got := replies(kept, reader(kept)), replies(changed, reader(changed))
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("%s: a backend that changes what it was given gets\n%s\nwant\n%s", name, got[i], want[i])
			}
		}
	}
}
