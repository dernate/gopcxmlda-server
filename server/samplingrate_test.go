package server

import (
	"context"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// cycleReader samples once in cycle at best, and records what it is asked.
type cycleReader struct {
	*testReader
	cycle time.Duration
	mu    sync.Mutex
	asked []backend.RateRequest
}

func (r *cycleReader) ReviseSamplingRates(_ context.Context, reqs []backend.RateRequest) ([]time.Duration, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.asked = reqs
	out := make([]time.Duration, len(reqs))
	if r.cycle > 0 {
		for i, req := range reqs {
			out[i] = max(req.RequestedSamplingRate, r.cycle)
		}
	}
	return out, nil
}

// TestHandleSubscribe_SamplingRateZeroIsTheFastest: the table of §2.5.3
// (p.16). A rate of 0 is the "fastest practical rate" and a missing one "some
// server default rate", and the backend is told which it is. Only a client
// that named a rate can be told that this one is not supported.
func TestHandleSubscribe_SamplingRateZeroIsTheFastest(t *testing.T) {
	const cycle, def = 100 * time.Millisecond, 3 * time.Second
	list, item := func(r string) string { return `RequestedSamplingRate="` + r + `"` }, func(r string) string { return `RequestedSamplingRate="` + r + `"` }
	for name, tc := range map[string]struct {
		list, item string
		asked      backend.RateRequest // without Ref
		rate       int32
		code       xmlda.ErrorCode
	}{
		"none":                        {"", "", backend.RateRequest{RequestedSamplingRate: def, Default: true}, 3000, xmlda.ErrorCode{}},
		"negative":                    {"", item("-5"), backend.RateRequest{RequestedSamplingRate: def, Default: true}, 3000, xmlda.ErrorCode{}},
		"list 0":                      {list("0"), "", backend.RateRequest{}, 100, xmlda.ErrorCode{}},
		"item 0":                      {"", item("0"), backend.RateRequest{}, 100, xmlda.ErrorCode{}},
		"item 0 overrides the list":   {list("500"), item("0"), backend.RateRequest{}, 100, xmlda.ErrorCode{}},
		"item overrides the list's 0": {list("0"), item("500"), backend.RateRequest{RequestedSamplingRate: 500 * time.Millisecond}, 500, xmlda.ErrorCode{}},
		"list":                        {list("500"), "", backend.RateRequest{RequestedSamplingRate: 500 * time.Millisecond}, 500, xmlda.ErrorCode{}},
		"too fast":                    {"", item("50"), backend.RateRequest{RequestedSamplingRate: 50 * time.Millisecond}, 100, xmlda.SuccessUnsupportedRate},
		"named the default":           {"", item("3000"), backend.RateRequest{RequestedSamplingRate: def}, 3000, xmlda.ErrorCode{}},
	} {
		t.Run(name, func(t *testing.T) {
			r := &cycleReader{testReader: newTestReader(), cycle: cycle}
			ref := backend.ItemRef{ItemName: "A"}
			r.Set(ref, xmlda.NewInt32(1))
			h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r}, Config{DefaultSamplingRate: def}, nil)
			got := decodeResponse[xmlda.SubscribeResponse](t, postSOAP(t, h, opElement("Subscribe", `ReturnValuesOnReply="true"`,
				`<ItemList `+tc.list+`><Items ItemName="A" `+tc.item+`/></ItemList>`)))
			it := got.RItemList.Items[0]
			if it.RevisedSamplingRate != tc.rate || it.ItemValue.ResultID != tc.code {
				t.Errorf("got rate %d and %v, want %d and %v", it.RevisedSamplingRate, it.ItemValue.ResultID, tc.rate, tc.code)
			}
			tc.asked.Ref = ref
			if want := []backend.RateRequest{tc.asked}; !reflect.DeepEqual(r.asked, want) {
				t.Errorf("the backend was asked %+v, want %+v", r.asked, want)
			}
		})
	}
}
