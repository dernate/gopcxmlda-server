package server

import (
	"context"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/internal/wire"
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
			h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r}, Config{DefaultSamplingRate: def, MinSamplingRate: -1}, nil)
			got := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, opElement("Subscribe", `ReturnValuesOnReply="true"`,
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

// TestHandleSubscribe_MinSamplingRate: a client could have an item read every
// millisecond. "The server can only support 1 second update rates, so it
// returns RevisedSamplingRate=1 second" (§2.5.3, p.16), with
// S_UNSUPPORTEDRATE (§3.1.9, p.37). The backend is not asked for less either,
// and what it offers does not count if it is less.
func TestHandleSubscribe_MinSamplingRate(t *testing.T) {
	ms := func(n int) time.Duration { return time.Duration(n) * time.Millisecond }
	for name, tc := range map[string]struct {
		cfg     Config
		cycle   time.Duration // of the backend, 0 for none
		request string
		asked   time.Duration
		rate    int32
		code    xmlda.ErrorCode
	}{
		"built-in":                      {Config{}, 0, "1", ms(100), 100, xmlda.SuccessUnsupportedRate},
		"built-in, just as fast":        {Config{}, 0, "100", ms(100), 100, xmlda.ErrorCode{}},
		"configured":                    {Config{MinSamplingRate: ms(250)}, 0, "200", ms(250), 250, xmlda.SuccessUnsupportedRate},
		"slower backend":                {Config{MinSamplingRate: ms(250)}, ms(400), "200", ms(250), 400, xmlda.SuccessUnsupportedRate},
		"faster backend, fastest":       {Config{MinSamplingRate: ms(250)}, ms(10), "0", 0, 250, xmlda.ErrorCode{}},
		"slower backend, fastest":       {Config{MinSamplingRate: ms(250)}, ms(400), "0", 0, 400, xmlda.ErrorCode{}},
		"no opinion, fastest":           {Config{MinSamplingRate: ms(250)}, 0, "0", 0, 250, xmlda.ErrorCode{}},
		"no limit":                      {Config{MinSamplingRate: -1}, 0, "1", ms(1), 1, xmlda.ErrorCode{}},
		"no limit, no opinion, fastest": {Config{MinSamplingRate: -1}, 0, "0", 0, 1000, xmlda.ErrorCode{}},
	} {
		t.Run(name, func(t *testing.T) {
			r := &cycleReader{testReader: newTestReader(), cycle: tc.cycle}
			r.Set(backend.ItemRef{ItemName: "A"}, xmlda.NewInt32(1))
			h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r}, tc.cfg, nil)
			got := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, opElement("Subscribe", `ReturnValuesOnReply="true"`,
				`<ItemList><Items ItemName="A" RequestedSamplingRate="`+tc.request+`"/></ItemList>`)))
			it := got.RItemList.Items[0]
			if it.RevisedSamplingRate != tc.rate || it.ItemValue.ResultID != tc.code {
				t.Errorf("got rate %d and %v, want %d and %v", it.RevisedSamplingRate, it.ItemValue.ResultID, tc.rate, tc.code)
			}
			if len(r.asked) != 1 || r.asked[0].RequestedSamplingRate != tc.asked {
				t.Errorf("the backend was asked %+v, want %v", r.asked, tc.asked)
			}
		})
	}
}

// TestHandleSubscribe_ListSamplingRate: "If RqtSR-List > Minimum (Fastest
// Supported Item Sampling Rates) Then RevisedSamplingRate-List = RqtSR-List
// Else RevisedSamplingRate-List = Minimum (Fastest Supported Item Sampling
// Rates)" (§2.5.3, p.17). It was the rate of the slowest item, and without
// ReturnValuesOnReply it is the only one a client gets.
func TestHandleSubscribe_ListSamplingRate(t *testing.T) {
	for name, tc := range map[string]struct {
		list, items string
		want        int32
	}{
		"requested":                   {"500", `<Items ItemName="A"/><Items ItemName="A" RequestedSamplingRate="5000"/>`, 500},
		"requested, faster item":      {"500", `<Items ItemName="A"/><Items ItemName="A" RequestedSamplingRate="0"/>`, 500},
		"faster than supported":       {"50", `<Items ItemName="A"/><Items ItemName="A" RequestedSamplingRate="5000"/>`, 200},
		"fastest":                     {"0", `<Items ItemName="A"/><Items ItemName="A" RequestedSamplingRate="5000"/>`, 200},
		"none, items differ":          {"", `<Items ItemName="A" RequestedSamplingRate="700"/><Items ItemName="A" RequestedSamplingRate="5000"/>`, 700},
		"every item has its own":      {"50", `<Items ItemName="A" RequestedSamplingRate="5000"/><Items ItemName="A" RequestedSamplingRate="7000"/>`, 5000},
		"none at all":                 {"", `<Items ItemName="A"/>`, 1000},
		"refused item does not count": {"", `<Items ItemName="None" RequestedSamplingRate="300"/><Items ItemName="A" RequestedSamplingRate="700"/>`, 700},
		"no item":                     {"500", `<Items ItemName="None"/>`, 0},
	} {
		t.Run(name, func(t *testing.T) {
			for _, returned := range []string{"true", "false"} {
				r := &cycleReader{testReader: newTestReader(), cycle: 200 * time.Millisecond}
				r.Set(backend.ItemRef{ItemName: "A"}, xmlda.NewInt32(1))
				h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r}, Config{}, nil)
				list := ""
				if tc.list != "" {
					list = `RequestedSamplingRate="` + tc.list + `"`
				}
				got := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, opElement("Subscribe",
					`ReturnValuesOnReply="`+returned+`"`, `<ItemList `+list+`>`+tc.items+`</ItemList>`)))
				if got.RItemList.RevisedSamplingRate != tc.want {
					t.Errorf("ReturnValuesOnReply=%s: the list's rate is %d, want %d", returned, got.RItemList.RevisedSamplingRate, tc.want)
				}
			}
		})
	}
}

// TestHandleSubscribe_RevisedRateIsTheRealOne: a client that asks for the
// fastest rate at a backend without a SamplingRateReviser gets MinSamplingRate.
// It is told so, for the item and for the list, and the item is read that often.
func TestHandleSubscribe_RevisedRateIsTheRealOne(t *testing.T) {
	for min, want := range map[time.Duration]int32{0: 100, 400 * time.Millisecond: 400, -1: 1000} {
		clk, reads := clocktest.New(testEpoch), 0
		var mu sync.Mutex
		r := funcReader(func(_ context.Context, items []backend.ReadRequestItem) (readResults, error) {
			mu.Lock()
			defer mu.Unlock()
			reads++
			return readResults{{Value: goodSample(xmlda.NewInt32(int32(reads)))}}, nil
		})
		count := func() int { mu.Lock(); defer mu.Unlock(); return reads }
		h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r}, Config{ReapInterval: time.Hour, MinSamplingRate: min}, clk)
		got := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, opElement("Subscribe", `ReturnValuesOnReply="true"`,
			`<ItemList><Items ItemName="A" RequestedSamplingRate="0"/></ItemList>`)))
		if it := got.RItemList.Items[0]; it.RevisedSamplingRate != want || got.RItemList.RevisedSamplingRate != want || !it.ItemValue.ResultID.IsZero() {
			t.Errorf("MinSamplingRate %v: rate %d, %d for the list, and %v; want %d", min, it.RevisedSamplingRate, got.RItemList.RevisedSamplingRate, it.ItemValue.ResultID, want)
		}
		before := count()
		for range 10 {
			clk.Advance(time.Duration(want) * time.Millisecond)
		}
		if n := count() - before; n != 10 {
			t.Errorf("MinSamplingRate %v: %d reads in 10 intervals of %d ms", min, n, want)
		}
	}
}
