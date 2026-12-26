package server

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// failableReader is a testReader whose Read can be made to fail as a
// whole — how docs/backend-implementation.md tells a backend author to
// report "the device is unreachable".
type failableReader struct {
	*testReader
	errMu sync.Mutex
	err   error
}

func (r *failableReader) SetErr(err error) {
	r.errMu.Lock()
	defer r.errMu.Unlock()
	r.err = err
}

func (r *failableReader) Read(ctx context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	r.errMu.Lock()
	err := r.err
	r.errMu.Unlock()
	if err != nil {
		return nil, err
	}
	return r.testReader.Read(ctx, items)
}

// refresh posts one SubscriptionPolledRefresh without HoldTime and returns
// both the raw reply and its decoded form.
func refresh(t *testing.T, h *Handler, handle string, returnAllItems bool) (string, *xmlda.SubscriptionPolledRefreshResponse) {
	t.Helper()
	raw := readBody(t, postSOAP(t, h, polledRefreshRequestBody(handle, "", 0, returnAllItems)))
	return raw, decodeResponseFrom[xmlda.SubscriptionPolledRefreshResponse](t, raw)
}

// TestHandlePolledRefresh_FailedPollIsReported: a poll whose Reader.Read
// fails as a whole used to be logged and nothing else, so subscribers went
// on receiving the last value as good. §2.5.1: a refresh reports "value
// and/or quality changes", and losing the device is one.
//
// The item looks exactly like one whose own ResultID is critical (§2.6
// p. 22): the code, a bad quality, no value.
func TestHandlePolledRefresh_FailedPollIsReported(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want xmlda.ErrorCode
	}{
		{"plain error", errors.New("secret device address 10.0.0.7"), xmlda.ErrFail},
		{"deadline", context.DeadlineExceeded, xmlda.ErrTimedOut},
		{"backend error", &backend.BackendError{Fault: backend.FaultAccessDenied}, xmlda.ErrAccessDenied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := clocktest.New(testEpoch)
			r := &failableReader{testReader: newTestReader()}
			r.Set(backend.ItemRef{ItemName: "Item1"}, xmlda.NewInt32(7))
			h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r},
				Config{ReapInterval: time.Hour, DefaultSamplingRate: time.Second}, fake)
			sub := decodeResponse[xmlda.SubscribeResponse](t, postSOAP(t, h, subscribeRequestBody("Item1", "CIH1", true)))

			assertFailed := func(raw string, got *xmlda.SubscriptionPolledRefreshResponse) {
				t.Helper()
				if len(got.RItemList) != 1 || len(got.RItemList[0].Items) != 1 {
					t.Fatalf("want exactly one reported item, got %s", raw)
				}
				item := got.RItemList[0].Items[0]
				if item.ResultID != tc.want {
					t.Errorf("ResultID = %v, want %v", item.ResultID, tc.want)
				}
				if item.Value != nil {
					t.Errorf("the item still carries a value: %+v", item.Value)
				}
				if item.Quality == nil || item.Quality.QualityField() != xmlda.QualityBad {
					t.Errorf("Quality = %+v, want bad", item.Quality)
				}
				if strings.Contains(raw, "10.0.0.7") {
					t.Error("the backend's internal error text reached the client")
				}
			}

			r.SetErr(tc.err)
			fake.Advance(time.Second)
			assertFailed(refresh(t, h, sub.ServerSubHandle, false))

			// A persistent failure is one change, not one per poll ...
			fake.Advance(3 * time.Second)
			if raw, got := refresh(t, h, sub.ServerSubHandle, false); len(got.RItemList) != 0 {
				t.Errorf("a persisting failure was reported again: %s", raw)
			}
			// ... but it is the item's current state.
			assertFailed(refresh(t, h, sub.ServerSubHandle, true))

			// Recovery delivers the value again, although it never changed.
			r.SetErr(nil)
			fake.Advance(time.Second)
			raw, got := refresh(t, h, sub.ServerSubHandle, false)
			if len(got.RItemList) != 1 || len(got.RItemList[0].Items) != 1 {
				t.Fatalf("recovery was not reported: %s", raw)
			}
			item := got.RItemList[0].Items[0]
			if !item.ResultID.IsZero() || item.Value == nil {
				t.Fatalf("after recovery: %s", raw)
			}
			if v, err := item.Value.Int32(); err != nil || v != 7 {
				t.Errorf("after recovery: value %v (err %v), want 7", v, err)
			}
		})
	}
}

// TestHandlePolledRefresh_OverflowMarksTheAffectedItem pins §3.6.2 (p. 65):
// next to the response's DataBufferOverflow, "the individual items will
// indicate whether they were impacted by this resource limitation". The
// code for it is S_DATAQUEUEOVERFLOW (§3.1.9 p. 37: "Not every detected
// change has been returned since the server's buffer reached its limit").
func TestHandlePolledRefresh_OverflowMarksTheAffectedItem(t *testing.T) {
	fake := clocktest.New(testEpoch)
	busy, quiet := backend.ItemRef{ItemName: "Busy"}, backend.ItemRef{ItemName: "Quiet"}
	r := newTestReader()
	r.Set(busy, xmlda.NewInt32(0))
	r.Set(quiet, xmlda.NewInt32(0))
	h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r},
		Config{ReapInterval: time.Hour, DefaultSamplingRate: time.Second, MaxBufferedSamplesPerItem: 3}, fake)
	sub := decodeResponse[xmlda.SubscribeResponse](t, postSOAP(t, h, soapEnvelopeOpen+
		`<Subscribe xmlns="`+xmlda.Namespace+`" ReturnValuesOnReply="true" SubscriptionPingRate="0">`+
		`<ItemList EnableBuffering="true"><Items ItemName="Busy" ClientItemHandle="busy"/>`+
		`<Items ItemName="Quiet" ClientItemHandle="quiet"/></ItemList></Subscribe>`+soapEnvelopeClose))

	for i := int32(1); i <= 5; i++ {
		r.Set(busy, xmlda.NewInt32(i))
		if i == 5 {
			r.Set(quiet, xmlda.NewInt32(i))
		}
		fake.Advance(time.Second)
	}
	raw, got := refresh(t, h, sub.ServerSubHandle, false)
	if !got.DataBufferOverflow || len(got.RItemList) != 1 {
		t.Fatalf("want DataBufferOverflow and one RItemList, got %s", raw)
	}
	type entry struct {
		handle string
		value  int32
		code   xmlda.ErrorCode
	}
	var entries []entry
	for _, iv := range got.RItemList[0].Items {
		if iv.Value == nil || iv.Quality == nil || iv.Quality.QualityField() != xmlda.QualityGood {
			t.Fatalf("an S_ code must not cost the item its value or quality: %s", raw)
		}
		v, _ := iv.Value.Int32()
		entries = append(entries, entry{iv.ClientItemHandle, v, iv.ResultID})
	}
	// The mark sits on the oldest remaining value: the gap is before it.
	want := []entry{{"busy", 3, xmlda.SuccessDataQueueOverflow}, {"busy", 4, xmlda.ErrorCode{}},
		{"busy", 5, xmlda.ErrorCode{}}, {"quiet", 5, xmlda.ErrorCode{}}}
	if !reflect.DeepEqual(entries, want) {
		t.Errorf("got %+v, want %+v", entries, want)
	}
	if len(got.Errors) != 1 || got.Errors[0].ID != xmlda.SuccessDataQueueOverflow {
		t.Errorf("Errors = %+v, want the code's text once", got.Errors)
	}

	// Reported once: the next overflow-free refresh carries neither.
	r.Set(busy, xmlda.NewInt32(6))
	fake.Advance(time.Second)
	raw, got = refresh(t, h, sub.ServerSubHandle, false)
	if got.DataBufferOverflow || len(got.RItemList) != 1 || !got.RItemList[0].Items[0].ResultID.IsZero() {
		t.Errorf("the overflow is still reported after its delivery: %s", raw)
	}
}

// halfRateReader can only sample at twice the requested interval.
type halfRateReader struct{ *testReader }

func (halfRateReader) ReviseSamplingRates(_ context.Context, reqs []backend.RateRequest) ([]time.Duration, error) {
	out := make([]time.Duration, len(reqs))
	for i, r := range reqs {
		out[i] = 2 * r.RequestedSamplingRate
	}
	return out, nil
}

// TestHandleSubscribe_UnsupportedRateDoesNotClaimBadQuality: S_UNSUPPORTEDRATE
// is a non-critical exception of a healthy item (§2.6 p. 21), reported even
// with ReturnValuesOnReply="false" (§3.5.2: "If error conditions (like …
// unsupported rate) are detected by the server, then Item Elements will be
// returned"). Its missing value is due to the request, not to the item, so
// it must not come with a quality of "bad".
func TestHandleSubscribe_UnsupportedRateDoesNotClaimBadQuality(t *testing.T) {
	r := halfRateReader{newTestReader()}
	r.Set(backend.ItemRef{ItemName: "Item1"}, xmlda.NewInt32(1))
	h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r}, Config{}, nil)

	for _, returnValues := range []bool{false, true} {
		raw := readBody(t, postSOAP(t, h, subscribeRequestBody("Item1", "c", returnValues)))
		got := decodeResponseFrom[xmlda.SubscribeResponse](t, raw)
		if len(got.RItemList.Items) != 1 {
			t.Fatalf("got %d items, want 1: %s", len(got.RItemList.Items), raw)
		}
		it := got.RItemList.Items[0]
		if it.ItemValue.ResultID != xmlda.SuccessUnsupportedRate || it.RevisedSamplingRate != 2000 {
			t.Errorf("ResultID %v at rate %d, want S_UNSUPPORTEDRATE at 2000", it.ItemValue.ResultID, it.RevisedSamplingRate)
		}
		if strings.Contains(raw, `QualityField="bad"`) {
			t.Errorf("ReturnValuesOnReply=%v: a healthy item is reported with quality bad: %s", returnValues, raw)
		}
		if hasValue := it.ItemValue.Value != nil; hasValue != returnValues {
			t.Errorf("ReturnValuesOnReply=%v but value present = %v", returnValues, hasValue)
		}
		if !returnValues && strings.Contains(raw, "<Quality") {
			t.Errorf("a quality was sent although no item values were requested: %s", raw)
		}
	}
}
