package server

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

func vendorCode(local string) xmlda.ErrorCode {
	return xmlda.ErrorCode{QName: xmlda.QName{Space: "urn:vendor", Local: local}}
}

// TestHandleBrowse_FaultCodesOfTheBackend: a backend can answer with every
// fault that §3.8.2 (p.74) lists, and with codes of its own (§3.1.9, p.38).
// The client can cause the first six, so they are not logged as errors.
func TestHandleBrowse_FaultCodesOfTheBackend(t *testing.T) {
	for code, clients := range map[xmlda.ErrorCode]bool{
		xmlda.ErrInvalidContinuationPoint: true,
		xmlda.ErrInvalidFilter:            true,
		xmlda.ErrInvalidItemName:          true,
		xmlda.ErrInvalidItemPath:          true,
		xmlda.ErrUnknownItemName:          true,
		xmlda.ErrUnknownItemPath:          true,
		xmlda.ErrFail:                     false,
		xmlda.ErrOutOfMemory:              false,
		xmlda.ErrServerState:              false,
		xmlda.ErrTimedOut:                 false,
		vendorCode("E_BUS_OFF"):           false,
	} {
		t.Run(code.Local, func(t *testing.T) {
			f, log := failingBackend{&backend.BackendError{Code: code, Err: errors.New("cause")}}, &recordingLogger{}
			h, err := New(Deps{Backend: backend.Backend{Status: newTestStatus(), Reader: f, Browser: f}, Logger: log}, Config{})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = h.Shutdown(context.Background()) })
			resp := postSOAP(t, h, browseRequestBody())
			if resp.StatusCode != http.StatusInternalServerError {
				t.Errorf("got status %d, want 500", resp.StatusCode)
			}
			got := decodeFault(t, resp)
			if got == nil || got.Code != toSoapQName(code) || !strings.Contains(got.Text, builtInText(code)) || strings.Contains(got.Text, "cause") {
				t.Errorf("got %+v, want %v with its text", got, code)
			}
			if logged := strings.Contains(strings.Join(log.Lines(), "\n"), "ERROR"); logged == clients {
				t.Errorf("logged as an error: %v, want %v: %v", logged, !clients, log.Lines())
			}
		})
	}
}

// TestHandleGetProperties_ItemCodesOfTheBackend: "If unknown or invalid an
// error is returned in ResultID" (§3.9.2, p.78), next to an item without one.
func TestHandleGetProperties_ItemCodesOfTheBackend(t *testing.T) {
	codes := []xmlda.ErrorCode{{}, xmlda.ErrUnknownItemName, xmlda.ErrUnknownItemPath, xmlda.ErrInvalidItemName,
		xmlda.ErrInvalidItemPath, vendorCode("E_BUS_OFF"), vendorCode("S_ESTIMATED")}
	be := backend.Backend{Status: newTestStatus(), Reader: newTestReader(),
		Properties: funcProperties(func(reqs []backend.PropertyRequest) []backend.Result[[]backend.Property] {
			out := make([]backend.Result[[]backend.Property], len(reqs))
			for i := range out {
				out[i].ResultID = codes[i]
			}
			return out
		})}
	got := decodeResponse[wire.GetPropertiesResponse](t, postSOAP(t, newTestHandler(t, be, Config{}, nil),
		opElement("GetProperties", `ReturnAllProperties="true"`, strings.Repeat(`<ItemIDs ItemName="A"/>`, len(codes)))))
	for i, l := range got.PropertyLists {
		if l.ResultID != codes[i] {
			t.Errorf("item %d: got %v, want %v", i, l.ResultID, codes[i])
		}
	}
}

// eventReader is a ChangeNotifier whose events the test sends.
type eventReader struct {
	*testReader
	ch chan backend.ChangeEvent
}

func (r *eventReader) WatchItems(ctx context.Context, _ []backend.WatchRequest) (<-chan backend.ChangeEvent, error) {
	return r.ch, nil
}

// TestHandlePolledRefresh_CodesOfPushedChanges: an event can carry any code.
// With one that is not critical "the returned value is useful" (§2.6, p.21),
// with a critical one there is no value.
func TestHandlePolledRefresh_CodesOfPushedChanges(t *testing.T) {
	ref := backend.ItemRef{ItemName: "Item1"}
	sample := func(v int32) backend.ItemSample {
		return backend.ItemSample{Value: xmlda.NewInt32(v), Quality: xmlda.NewGoodQuality()}
	}
	r := &eventReader{testReader: newTestReader(), ch: make(chan backend.ChangeEvent)}
	r.Set(ref, xmlda.NewInt32(1))
	h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r}, Config{ReapInterval: time.Hour}, clock.Real{})
	sub := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, subscribeRequestBody("Item1", "c", true)))

	for _, tc := range []struct {
		name string
		ev   backend.ChangeEvent
		want xmlda.ErrorCode
		val  int32 // 0: none
	}{
		{"success code", backend.ChangeEvent{Sample: sample(2), ResultID: vendorCode("S_ESTIMATED")}, vendorCode("S_ESTIMATED"), 2},
		{"the same value without it", backend.ChangeEvent{Sample: sample(2)}, xmlda.ErrorCode{}, 2},
		{"error code", backend.ChangeEvent{ResultID: xmlda.ErrUnknownItemName}, xmlda.ErrUnknownItemName, 0},
		{"the sample of an error is ignored", backend.ChangeEvent{Sample: sample(9), ResultID: xmlda.ErrAccessDenied}, xmlda.ErrAccessDenied, 0},
		{"recovery", backend.ChangeEvent{Sample: sample(2)}, xmlda.ErrorCode{}, 2},
		{"Err decides the code", backend.ChangeEvent{Err: &backend.BackendError{Code: vendorCode("E_BUS_OFF")}}, vendorCode("E_BUS_OFF"), 0},
		{"ResultID goes before Err", backend.ChangeEvent{ResultID: xmlda.ErrAccessDenied, Err: errors.New("x")}, xmlda.ErrAccessDenied, 0},
		{"Err goes before a success code", backend.ChangeEvent{Sample: sample(3), ResultID: vendorCode("S_ESTIMATED"), Err: errors.New("x")}, xmlda.ErrFail, 0},
	} {
		tc.ev.Ref = ref
		r.ch <- tc.ev
		r.ch <- backend.ChangeEvent{Ref: backend.ItemRef{ItemName: "nobody's"}} // taken once tc.ev has been dealt with
		raw, got := refresh(t, h, sub.ServerSubHandle, false)
		if len(got.RItemList) != 1 || len(got.RItemList[0].Items) != 1 {
			t.Fatalf("%s: want one item, got %s", tc.name, raw)
		}
		iv := got.RItemList[0].Items[0]
		var val int32
		if iv.Value != nil {
			val, _ = iv.Value.Int32()
		}
		if iv.ResultID != tc.want || val != tc.val {
			t.Errorf("%s: got %v and %d, want %v and %d", tc.name, iv.ResultID, val, tc.want, tc.val)
		}
		if listed := len(got.Errors) == 1 && got.Errors[0].ID == tc.want && got.Errors[0].Text != ""; listed == tc.want.IsZero() {
			t.Errorf("%s: Errors is %+v", tc.name, got.Errors)
		}
	}
}
