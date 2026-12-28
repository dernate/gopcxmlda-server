package server

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// outcomeReader reads a healthy 1 for each item and, once told, res instead.
// As a ChangeNotifier it sends res as an event.
type outcomeReader struct {
	*testReader
	res    backend.Result[backend.ItemSample]
	now    bool
	events chan backend.ChangeEvent
}

func (r *outcomeReader) Read(ctx context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	out, err := r.testReader.Read(ctx, items)
	if r.now {
		for i := range out {
			out[i] = r.res
		}
	}
	return out, err
}

type outcomePusher struct{ *outcomeReader }

func (r outcomePusher) WatchItems(context.Context, []backend.WatchRequest) (<-chan backend.ChangeEvent, error) {
	return r.events, nil
}

// TestItemOutcome_ReadAndPushAgree: an outcome means the same whether the
// backend is asked for it, by a Read or a poll, or sends it as an event.
func TestItemOutcome_ReadAndPushAgree(t *testing.T) {
	ref, one := backend.ItemRef{ItemName: "A"}, goodSample(xmlda.NewInt32(7))
	noValue := backend.ItemSample{Quality: xmlda.NewGoodQuality(), Timestamp: testEpoch}
	uncertain := noValue
	uncertain.Quality = xmlda.NewQuality(xmlda.QualityUncertain, xmlda.LimitNone, 0)
	bare := xmlda.ErrorCode{QName: xmlda.QName{Space: "urn:vendor", Local: "JAMMED"}}
	for name, tc := range map[string]struct {
		res  backend.Result[backend.ItemSample]
		want string // code, quality, value
		logs bool
	}{
		"value":                     {backend.Result[backend.ItemSample]{Value: one}, " good 7", false},
		"S_ code":                   {backend.Result[backend.ItemSample]{Value: one, ResultID: vendorSuccess}, "S_VENDOR good 7", false},
		"E_ code":                   {backend.Result[backend.ItemSample]{Value: one, ResultID: vendorError}, "E_VENDOR bad none", false},
		"code of neither kind":      {backend.Result[backend.ItemSample]{Value: one, ResultID: bare}, "JAMMED bad none", false},
		"nothing at all":            {backend.Result[backend.ItemSample]{}, " bad none", true},
		"no value, good quality":    {backend.Result[backend.ItemSample]{Value: noValue}, " bad none", true},
		"no value, uncertain":       {backend.Result[backend.ItemSample]{Value: uncertain}, " bad none", true},
		"S_ code without a value":   {backend.Result[backend.ItemSample]{Value: noValue, ResultID: vendorSuccess}, "S_VENDOR bad none", true},
		"no value, says why":        {backend.Result[backend.ItemSample]{Value: backend.ItemSample{Quality: xmlda.NewQuality(xmlda.QualityBadCommFailure, xmlda.LimitNone, 0)}}, " badCommFailure none", false},
		"nil value of good quality": {backend.Result[backend.ItemSample]{Value: goodSample(xmlda.NewNil(xmlda.NewInt32(0).TypeName()))}, " good none", false},
	} {
		describe := func(iv wire.ItemValue) string {
			v := "none"
			if iv.Value != nil {
				n, _ := iv.Value.Int32()
				v = fmt.Sprint(n)
			}
			return fmt.Sprintf("%s %s %s", iv.ResultID.Local, iv.Quality.QualityField(), v)
		}
		for _, path := range []string{"Read", "poll", "push"} {
			t.Run(name+"/"+path, func(t *testing.T) {
				clk, log := clocktest.New(testEpoch), &recordingLogger{}
				r := &outcomeReader{testReader: newTestReader(), res: tc.res, events: make(chan backend.ChangeEvent)}
				r.Set(ref, xmlda.NewInt32(1))
				be := backend.Backend{Status: newTestStatus(), Reader: r}
				if path == "push" {
					be.Reader = outcomePusher{r}
				}
				h := newTestHandler(t, be, Config{ReapInterval: time.Hour, DefaultSamplingRate: time.Second}, clk)
				h.log = log
				var got []wire.ItemValue
				if path == "Read" {
					r.now = true
					got = decodeResponse[wire.ReadResponse](t, postSOAP(t, h, readRequestBody([]string{"A"}))).RItemList.Items
				} else {
					handle := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, opElement("Subscribe", `ReturnValuesOnReply="true"`,
						`<ItemList><Items ItemName="A"/></ItemList>`))).ServerSubHandle
					if path == "push" {
						r.events <- backend.ChangeEvent{Ref: ref, Sample: tc.res.Value, ResultID: tc.res.ResultID}
						r.events <- backend.ChangeEvent{Ref: backend.ItemRef{ItemName: "other"}} // taken once the first is dealt with
					} else {
						r.now = true
						clk.Advance(time.Second)
					}
					if _, res := refresh(t, h, handle, false); len(res.RItemList) == 1 {
						got = res.RItemList[0].Items
					}
				}
				if len(got) != 1 || describe(got[0]) != tc.want {
					t.Fatalf("got %+v, want one item with %q", got, tc.want)
				}
				if logged := strings.Contains(strings.Join(log.Lines(), "\n"), "without a value"); logged != tc.logs {
					t.Errorf("logged as a mistake: %v, want %v: %q", logged, tc.logs, log.Lines())
				}
			})
		}
	}
}
