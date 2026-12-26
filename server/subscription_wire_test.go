package server

import (
	"context"
	"errors"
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
