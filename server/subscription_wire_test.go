package server

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/internal/wire"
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
func refresh(t *testing.T, h *Handler, handle string, returnAllItems bool) (string, *wire.SubscriptionPolledRefreshResponse) {
	t.Helper()
	raw := readBody(t, postSOAP(t, h, polledRefreshRequestBody(handle, "", 0, returnAllItems)))
	return raw, decodeResponseFrom[wire.SubscriptionPolledRefreshResponse](t, raw)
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
		{"backend error", &backend.Error{Code: xmlda.ErrAccessDenied}, xmlda.ErrAccessDenied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := clocktest.New(testEpoch)
			r := &failableReader{testReader: newTestReader()}
			r.Set(backend.ItemRef{ItemName: "Item1"}, xmlda.NewInt32(7))
			h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r},
				Config{ReapInterval: time.Hour, DefaultSamplingRate: time.Second}, fake)
			sub := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, subscribeRequestBody("Item1", "CIH1", true)))

			assertFailed := func(raw string, got *wire.SubscriptionPolledRefreshResponse) {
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
	sub := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, soapEnvelopeOpen+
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
		raw := readBody(t, postSOAP(t, h, strings.Replace(subscribeRequestBody("Item1", "c", returnValues),
			"<Items ", `<Items RequestedSamplingRate="1000" `, 1)))
		got := decodeResponseFrom[wire.SubscribeResponse](t, raw)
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
		if refreshed, _ := refresh(t, h, got.ServerSubHandle, true); strings.Contains(refreshed, "S_UNSUPPORTEDRATE") {
			t.Errorf("the answer to the Subscribe is repeated as a condition of the value: %s", refreshed)
		}
		if !returnValues && strings.Contains(raw, "<Quality") {
			t.Errorf("a quality was sent although no item values were requested: %s", raw)
		}
	}
}

// TestHandleSubscribe_ImpossibleReqTypeRejectsTheItem pins §3.5.2 (p. 60):
// E_BADTYPE is one of Subscribe's item codes, "error conditions … are
// detected by the server, then Item Elements will be returned", and "if all
// items are rejected … no subscription will be created and an empty string
// will be returned as ServerSubHandle". The check used to happen after the
// subscription had been created, and not at all without ReturnValuesOnReply.
func TestHandleSubscribe_ImpossibleReqTypeRejectsTheItem(t *testing.T) {
	r := newTestReader()
	r.Set(backend.ItemRef{ItemName: "Str"}, xmlda.NewString("text"))
	r.Set(backend.ItemRef{ItemName: "Int"}, xmlda.NewInt32(70000))
	r.Set(backend.ItemRef{ItemName: "NoValueYet"}, xmlda.NewNil(xmlda.NewInt32(0).TypeName()))

	item := func(name, reqType string) string {
		return `<Items ItemName="` + name + `" ClientItemHandle="` + name + `" ReqType="` + reqType + `"/>`
	}
	for _, tc := range []struct {
		name  string
		items string
		// rejected and subscribed are ClientItemHandles.
		rejected, subscribed []string
	}{
		{"wrong kind of type", item("Str", "xsd:base64Binary"), []string{"Str"}, nil},
		{"unknown type", item("Int", "xsd:nosuch"), []string{"Int"}, nil},
		{"unknown type, no value yet", item("NoValueYet", "xsd:nosuch"), []string{"NoValueYet"}, nil},
		{"one of two", item("Str", "xsd:base64Binary") + item("Int", "xsd:double"), []string{"Str"}, []string{"Int"}},
		{"possible, no value yet", item("NoValueYet", "xsd:double"), nil, []string{"NoValueYet"}},
		// "text" is no number, but the item's next value may be one.
		{"present text not a number", item("Str", "xsd:int"), nil, []string{"Str"}},
		// 70000 does not fit a short, but the item's next value may.
		{"present value out of range", item("Int", "xsd:short"), nil, []string{"Int"}},
	} {
		for _, returnValues := range []string{"true", "false"} {
			t.Run(tc.name+"/ReturnValuesOnReply="+returnValues, func(t *testing.T) {
				h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r}, Config{ReapInterval: time.Hour}, nil)
				raw := readBody(t, postSOAP(t, h, soapEnvelopeOpen+`<Subscribe xmlns="`+xmlda.Namespace+
					`" xmlns:xsd="`+xmlda.XSDNamespace+`" ReturnValuesOnReply="`+returnValues+`"><ItemList>`+
					tc.items+`</ItemList></Subscribe>`+soapEnvelopeClose))
				got := decodeResponseFrom[wire.SubscribeResponse](t, raw)

				reported := map[string]xmlda.ErrorCode{}
				for _, it := range got.RItemList.Items {
					reported[it.ItemValue.ClientItemHandle] = it.ItemValue.ResultID
				}
				for _, handle := range tc.rejected {
					if reported[handle] != xmlda.ErrBadType {
						t.Errorf("%s is not reported with E_BADTYPE: %s", handle, raw)
					}
				}
				if len(tc.subscribed) == 0 {
					if got.ServerSubHandle != "" || h.subs.Count() != 0 {
						t.Errorf("handle %q and %d subscriptions although every item was rejected", got.ServerSubHandle, h.subs.Count())
					}
					return
				}
				if got.ServerSubHandle == "" {
					t.Fatalf("no subscription for the valid item: %s", raw)
				}
				_, ref := refresh(t, h, got.ServerSubHandle, true)
				var inSub []string
				for _, iv := range ref.RItemList[0].Items {
					inSub = append(inSub, iv.ClientItemHandle)
				}
				if !reflect.DeepEqual(inSub, tc.subscribed) {
					t.Errorf("subscribed items are %v, want %v", inSub, tc.subscribed)
				}
			})
		}
	}
}

// TestHandleSubscribe_UntypedNilDoesNotDecideReqType: an item that has no
// value yet, and whose data type is not known either, cannot be told to be
// inconvertible. It is subscribed, and the ReqType is judged by the values
// that come.
func TestHandleSubscribe_UntypedNilDoesNotDecideReqType(t *testing.T) {
	fake := clocktest.New(testEpoch)
	r := newTestReader()
	ref := backend.ItemRef{ItemName: "Item1"}
	r.Set(ref, xmlda.NewNil(xmlda.QName{Space: xmlda.XSDNamespace, Local: "anyType"}))
	h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r}, Config{ReapInterval: time.Hour}, fake)
	sub := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, soapEnvelopeOpen+`<Subscribe xmlns="`+xmlda.Namespace+
		`" xmlns:xsd="`+xmlda.XSDNamespace+`" ReturnValuesOnReply="true"><ItemList>`+
		`<Items ItemName="Item1" ClientItemHandle="c" ReqType="xsd:int" RequestedSamplingRate="1000"/></ItemList></Subscribe>`+soapEnvelopeClose))
	if sub.ServerSubHandle == "" || len(sub.RItemList.Items) != 1 || !sub.RItemList.Items[0].ItemValue.ResultID.IsZero() {
		t.Fatalf("got %+v, want the item subscribed without an error", sub)
	}

	for _, step := range []struct {
		value xmlda.Value
		want  xmlda.ErrorCode
	}{
		{xmlda.NewString("text"), xmlda.ErrBadType},
		{xmlda.NewInt16(5), xmlda.ErrorCode{}},
	} {
		r.Set(ref, step.value)
		fake.Advance(time.Second)
		_, got := refresh(t, h, sub.ServerSubHandle, false)
		if len(got.RItemList) != 1 || len(got.RItemList[0].Items) != 1 {
			t.Fatalf("value %v: got %+v, want one entry", step.value, got.RItemList)
		}
		iv := got.RItemList[0].Items[0]
		if iv.ResultID != step.want || (iv.Value == nil) != step.want.IsError() {
			t.Errorf("value %v: got %+v, want result %v", step.value, iv, step.want)
		} else if iv.Value != nil && iv.Value.Type() != xmlda.TypeInt {
			t.Errorf("value %v was delivered as %v, want the requested int", step.value, iv.Value.Type())
		}
	}
}

// TestHandlePolledRefresh_InvalidHandleHasAnErrorsEntry pins §3.6.2 (p. 65):
// "OPCError elements are only present if Item Elements contain result codes
// or if 1 or more ServerSubHandles were invalid."
func TestHandlePolledRefresh_InvalidHandleHasAnErrorsEntry(t *testing.T) {
	be, _, r := newMinimalBackend()
	r.Set(backend.ItemRef{ItemName: "Item1"}, xmlda.NewInt32(1))
	h := newTestHandler(t, be, Config{ReapInterval: time.Hour}, nil)
	sub := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, subscribeRequestBody("Item1", "c", true)))

	post := func(options, handles string) *wire.SubscriptionPolledRefreshResponse {
		return decodeResponse[wire.SubscriptionPolledRefreshResponse](t, postSOAP(t, h, soapEnvelopeOpen+
			`<SubscriptionPolledRefresh xmlns="`+xmlda.Namespace+`" WaitTime="0">`+options+handles+
			`</SubscriptionPolledRefresh>`+soapEnvelopeClose))
	}
	valid := `<ServerSubHandles>` + sub.ServerSubHandle + `</ServerSubHandles>`
	invalid := `<ServerSubHandles>gone1</ServerSubHandles><ServerSubHandles>gone2</ServerSubHandles>`

	got := post("", valid+invalid)
	if len(got.InvalidServerSubHandles) != 2 {
		t.Errorf("InvalidServerSubHandles = %v, want both", got.InvalidServerSubHandles)
	}
	// The specification's own text (§3.1.9, p. 38), true also if some are valid.
	const text = "An invalid set of subscription handles was passed to the request."
	if len(got.Errors) != 1 || got.Errors[0].ID != xmlda.ErrNoSubscription || got.Errors[0].Text != text {
		t.Errorf("Errors = %+v, want one E_NOSUBSCRIPTION with the text %q", got.Errors, text)
	}
	if got := post(`<Options ReturnErrorText="false"/>`, valid+invalid); len(got.Errors) != 0 {
		t.Errorf("Errors = %+v although the client switched the texts off", got.Errors)
	}
	if got := post("", valid); len(got.Errors) != 0 {
		t.Errorf("Errors = %+v without an invalid handle", got.Errors)
	}
}

// gatedStatus is a testStatus whose GetStatus can be made to hang.
type gatedStatus struct {
	*testStatus
	gate *hangGate
}

func (s *gatedStatus) GetStatus(ctx context.Context) (backend.ServerStatus, error) {
	s.gate.pass()
	return s.testStatus.GetStatus(ctx)
}

// TestHandlePolledRefresh_ReportsTheStateAtReply: ReplyBase's ServerState
// is "the current state of the server" (§3.1.8 p. 36), but a long poll
// answered with the one from before its hold, up to two minutes old.
func TestHandlePolledRefresh_ReportsTheStateAtReply(t *testing.T) {
	synctest.Test(t, testHandlePolledRefreshReportsTheStateAtReply)
}

func testHandlePolledRefreshReportsTheStateAtReply(t *testing.T) {
	for _, hang := range []bool{false, true} {
		st := &gatedStatus{newTestStatus(), newHangGate(t)}
		r := newTestReader()
		r.Set(backend.ItemRef{ItemName: "Item1"}, xmlda.NewInt32(1))
		h := newTestHandler(t, backend.Backend{Status: st, Reader: r},
			Config{ReapInterval: time.Hour, StatusCacheTTL: time.Millisecond}, bubbleClock{})
		sub := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, subscribeRequestBody("Item1", "c", true)))

		hold := time.Now().Add(300 * time.Millisecond).UTC().Format(time.RFC3339Nano)
		time.AfterFunc(100*time.Millisecond, func() {
			st.SetState(xmlda.ServerStateCommFault)
			st.gate.Set(hang)
		})
		start := time.Now()
		got := decodeResponse[wire.SubscriptionPolledRefreshResponse](t,
			postSOAP(t, h, polledRefreshRequestBody(sub.ServerSubHandle, hold, 0, true)))
		want := xmlda.ServerStateCommFault
		if hang {
			// The data must not be held back, let alone lost, over the
			// question what state the server is in.
			want = xmlda.ServerStateRunning
			if d := time.Since(start); d > 5*time.Second {
				t.Errorf("a stuck GetStatus delayed the reply by %v", d)
			}
		}
		if got.Result.ServerState != want {
			t.Errorf("GetStatus hanging=%v: ServerState = %q, want %q", hang, got.Result.ServerState, want)
		}
		if len(got.RItemList) != 1 {
			t.Errorf("GetStatus hanging=%v: got %d RItemLists, want 1", hang, len(got.RItemList))
		}
	}
}

// qualifiedReader reports every sample with a success code of its own.
type qualifiedReader struct{ *testReader }

func (r qualifiedReader) Read(ctx context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	out, err := r.testReader.Read(ctx, items)
	for i := range out {
		out[i].ResultID, out[i].DiagnosticInfo = vendorSuccess, "simulated"
	}
	return out, err
}

// TestSubscribe_InitialConditionIsKept: a success code of the read that a
// Subscribe makes describes the item's present value (§2.6 p. 21), so a
// ReturnAllItems refresh that reports this value has to report the code
// too. It was forgotten, and the next poll then took the same code for a
// change that nobody had made.
func TestSubscribe_InitialConditionIsKept(t *testing.T) {
	fake, r := clocktest.New(testEpoch), qualifiedReader{newTestReader()}
	r.Set(backend.ItemRef{ItemName: "A"}, xmlda.NewInt32(1))
	h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r}, Config{ReapInterval: time.Hour, DefaultSamplingRate: time.Second}, fake)
	const options = `<Options ReturnDiagnosticInfo="true"/>`
	sub := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, opElement("Subscribe", `ReturnValuesOnReply="true"`,
		options+`<ItemList><Items ItemName="A"/></ItemList>`)))
	poll := func(all string) *wire.SubscriptionPolledRefreshResponse {
		return decodeResponse[wire.SubscriptionPolledRefreshResponse](t, postSOAP(t, h, opElement("SubscriptionPolledRefresh",
			`ReturnAllItems="`+all+`"`, options+`<ServerSubHandles>`+sub.ServerSubHandle+`</ServerSubHandles>`)))
	}

	inReply := sub.RItemList.Items[0].ItemValue
	inRefresh := poll("true").RItemList[0].Items[0]
	for what, iv := range map[string]wire.ItemValue{"Subscribe": inReply, "refresh": inRefresh} {
		if iv.ResultID != vendorSuccess || iv.DiagnosticInfo == nil || *iv.DiagnosticInfo != "simulated" || iv.Value == nil {
			t.Errorf("%s reports %+v, want the value with S_VENDOR and its diagnostic text", what, iv)
		}
	}
	fake.Advance(time.Second)
	if got := poll("false"); len(got.RItemList) != 0 {
		t.Errorf("an unchanged item is reported as changed: %+v", got.RItemList)
	}
}
