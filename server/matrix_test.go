package server

import (
	"context"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestHandlePolledRefresh_AChangeOfTheQualityAlone: "The server responds
// immediately returning all value and/or quality changes since the previous
// poll" (§2.5.1, p.12), whether the change is polled or pushed.
func TestHandlePolledRefresh_AChangeOfTheQualityAlone(t *testing.T) {
	ref, one := backend.ItemRef{ItemName: "A"}, xmlda.NewInt32(1)
	uncertain := backend.ItemSample{Value: one, Quality: xmlda.NewQuality(xmlda.QualityUncertain, xmlda.LimitNone, 0), Timestamp: testEpoch}
	for _, path := range []string{"poll", "push"} {
		t.Run(path, func(t *testing.T) {
			clk := clocktest.New(testEpoch)
			r := &outcomeReader{testReader: newTestReader(), res: backend.Result[backend.ItemSample]{Value: uncertain}, events: make(chan backend.ChangeEvent)}
			r.Set(ref, one)
			be := backend.Backend{Status: newTestStatus(), Reader: r}
			if path == "push" {
				be.Reader = outcomePusher{r}
			}
			h := newTestHandler(t, be, Config{ReapInterval: time.Hour, DefaultSamplingRate: time.Second}, clk)
			handle := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, subscribeRequestBody("A", "c", true))).ServerSubHandle
			if path == "push" {
				r.events <- backend.ChangeEvent{Ref: ref, Sample: uncertain}
				r.events <- backend.ChangeEvent{Ref: backend.ItemRef{ItemName: "other"}} // taken once the first is dealt with
			} else {
				r.now = true
				clk.Advance(time.Second)
			}
			_, res := refresh(t, h, handle, false)
			if len(res.RItemList) != 1 || len(res.RItemList[0].Items) != 1 {
				t.Fatalf("got %+v, want the item", res.RItemList)
			}
			it := res.RItemList[0].Items[0]
			if got := it.QualityOrDefault().QualityField(); got != xmlda.QualityUncertain || it.Value == nil || !it.Value.Equal(one) {
				t.Errorf("quality %q, value %v; want uncertain and 1", got, it.Value)
			}
		})
	}
}

// TestHandleWrite_ReturnsTheQualityWithTheValue: "If a Value is returned, then
// the associated QualityField will also be returned, and as appropriate the
// LimitField, and VendorField" (§3.4.1, p.52), whether the writer gives the
// value or the server reads it back.
func TestHandleWrite_ReturnsTheQualityWithTheValue(t *testing.T) {
	value, quality := xmlda.NewInt32(1), xmlda.NewQuality(xmlda.QualityUncertain, xmlda.LimitHigh, 7)
	at := testEpoch
	for name, be := range map[string]backend.Backend{
		"from the writer": {Reader: newTestReader(), Writer: funcWriter(func(context.Context, []backend.WriteRequestItem) (writeResults, error) {
			return writeResults{{Value: backend.WriteOutcome{Value: &value, Quality: &quality, Timestamp: &at}}}, nil
		})},
		"read back": {Reader: sampleReader{backend.ItemSample{Value: value, Quality: quality, Timestamp: at}}, Writer: echoWriter{}},
	} {
		be.Status = newTestStatus()
		h := newTestHandler(t, be, Config{}, nil)
		iv := decodeResponse[wire.WriteResponse](t, postSOAP(t, h, writeBody("true", "", writeItem("A", intValue)))).RItemList.Items[0]
		if iv.Value == nil || iv.Quality == nil {
			t.Errorf("%s: value %v, quality %v; want both", name, iv.Value, iv.Quality)
			continue
		}
		if q := *iv.Quality; q.QualityField() != xmlda.QualityUncertain || q.LimitField() != xmlda.LimitHigh || q.VendorField() != 7 {
			t.Errorf("%s: quality %q, limit %q, vendor %d", name, q.QualityField(), q.LimitField(), q.VendorField())
		}
	}
}

// TestHandleBrowse_PropertyCodesOfTheBackend: the codes a property of a Browse
// can have (§3.8.2, p.74), a vendor's own included, reach the client as the
// backend gave them, at the property and in Errors.
func TestHandleBrowse_PropertyCodesOfTheBackend(t *testing.T) {
	codes := []xmlda.ErrorCode{xmlda.ErrInvalidPID, xmlda.ErrWriteOnly, vendorError}
	h := newBrowseHandler(t, Config{}, func(backend.BrowseRequest) backend.BrowseResult {
		var props []backend.Property
		for i, c := range codes {
			props = append(props, backend.Property{ID: []xmlda.PropertyID{xmlda.PropHighEU, xmlda.PropLowEU, xmlda.PropDescription}[i], ResultID: c})
		}
		return backend.BrowseResult{Elements: []backend.BrowseElement{{Name: "A", IsItem: true, Ref: &backend.ItemRef{ItemName: "A"}, Properties: props}}}
	})
	got := decodeResponse[wire.BrowseResponse](t, postSOAP(t, h, opElement("Browse", `ReturnAllProperties="true" ReturnErrorText="true"`, "")))
	var atProperties, inErrors []xmlda.ErrorCode
	for _, p := range got.Elements[0].Properties {
		atProperties = append(atProperties, p.ResultID)
	}
	for _, e := range got.Errors {
		inErrors = append(inErrors, e.ID)
	}
	if !slices.Equal(atProperties, codes) || !slices.Equal(inErrors, codes) {
		t.Errorf("at the properties %v, in Errors %v; want %v in both", atProperties, inErrors, codes)
	}
}

// TestErrors_OnlyWithResultCodes: "Errors are only present if Items contain
// result codes" (§3.3.2, p.49; §3.4.2, p.54; §3.5.2, p.60), and every code of
// an item has its text there.
func TestErrors_OnlyWithResultCodes(t *testing.T) {
	be, _, r := newRWBackend(t)
	r.Set(backend.ItemRef{ItemName: "A"}, xmlda.NewInt32(1))
	h := newTestHandler(t, be, Config{}, nil)
	for name, request := range map[string]func(item string) string{
		"Read":  func(item string) string { return readRequestBody([]string{item}) },
		"Write": func(item string) string { return writeBody("false", "", writeItem(item, intValue)) },
		"Subscribe": func(item string) string {
			return subscribeRequestBody(item, "c", true)
		},
	} {
		if raw := readBody(t, postSOAP(t, h, request("A"))); strings.Contains(raw, "Errors") || strings.Contains(raw, "ResultID") {
			t.Errorf("%s of a good item: %s", name, raw)
		}
		raw := readBody(t, postSOAP(t, h, request("None")))
		var got []wire.OPCError
		switch name {
		case "Read":
			got = decodeResponseFrom[wire.ReadResponse](t, raw).Errors
		case "Write":
			got = decodeResponseFrom[wire.WriteResponse](t, raw).Errors
		default:
			got = decodeResponseFrom[wire.SubscribeResponse](t, raw).Errors
		}
		if len(got) != 1 || got[0].ID != xmlda.ErrUnknownItemName || got[0].Text == "" {
			t.Errorf("%s of an unknown item: Errors %+v, want E_UNKNOWNITEMNAME with its text", name, got)
		}
	}
}

// TestHandleSubscribe_UnlistedItemIsNotToldItsRate: "If ReturnValuesOnReply is
// “false” and no errors are found, RItemList will be empty" (§3.5.2,
// pp.59-60). That goes for an item that asked for no rate or for 0, too: the
// rate it got is in no RevisedSamplingRate of its own, only the list has one.
func TestHandleSubscribe_UnlistedItemIsNotToldItsRate(t *testing.T) {
	r := &cycleReader{testReader: newTestReader(), cycle: 200 * time.Millisecond}
	r.Set(backend.ItemRef{ItemName: "A"}, xmlda.NewInt32(1))
	h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r}, Config{}, nil)
	got := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, opElement("Subscribe", `ReturnValuesOnReply="false"`,
		`<ItemList><Items ItemName="A"/><Items ItemName="A" RequestedSamplingRate="0"/></ItemList>`)))
	if len(got.RItemList.Items) != 0 || len(got.Errors) != 0 || got.RItemList.RevisedSamplingRate != 200 || got.ServerSubHandle == "" {
		t.Errorf("got %+v, want no item, no error and a list rate of 200", got)
	}
}

// TestHandlePolledRefresh_HoldAndWaitShareTheMaximum: HoldTime and WaitTime
// together stay within Config.MaxPolledRefreshWait; the WaitTime is shortened.
func TestHandlePolledRefresh_HoldAndWaitShareTheMaximum(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		be, _, r := newRWBackend(t)
		r.Set(backend.ItemRef{ItemName: "A"}, xmlda.NewInt32(1))
		h := newTestHandler(t, be, Config{MaxPolledRefreshWait: 150 * time.Millisecond}, bubbleClock{})
		sub := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, subscribeRequestBody("A", "c", true)))

		start := time.Now()
		hold := start.Add(100 * time.Millisecond).Format(time.RFC3339Nano)
		decodeResponse[wire.SubscriptionPolledRefreshResponse](t, postSOAP(t, h, polledRefreshRequestBody(sub.ServerSubHandle, hold, 60_000, false)))
		if elapsed := time.Since(start); elapsed != 150*time.Millisecond {
			t.Errorf("answered after %v, want after the 150ms of the maximum", elapsed)
		}
	})
}
