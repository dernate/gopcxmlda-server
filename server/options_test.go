package server

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

func TestHandleRead_RequestDeadlineAlreadyPassed_Faults(t *testing.T) {
	be, _, reader := newMinimalBackend()
	reader.Set(backend.ItemRef{ItemName: "Item1"}, xmlda.NewInt32(1))
	h := newTestHandler(t, be, Config{}, clock.Real{})

	past := time.Now().Add(-time.Hour).Format(time.RFC3339Nano)
	body := soapEnvelopeOpen + `<Read xmlns="` + xmlda.Namespace + `">` +
		`<Options ClientRequestHandle="CRH1" RequestDeadline="` + past + `"/>` +
		`<ItemList><Items ItemName="Item1"/></ItemList></Read>` + soapEnvelopeClose
	resp := postSOAP(t, h, body)
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("got status %d, want 500", resp.StatusCode)
	}
	f := decodeFault(t, resp)
	if f == nil || f.Code.Local != "E_TIMEDOUT" {
		t.Fatalf("got %+v, want E_TIMEDOUT", f)
	}
}

func TestHandleRead_RequestDeadlineInFuture_Succeeds(t *testing.T) {
	be, _, reader := newMinimalBackend()
	reader.Set(backend.ItemRef{ItemName: "Item1"}, xmlda.NewInt32(1))
	h := newTestHandler(t, be, Config{}, clock.Real{})

	future := time.Now().Add(time.Hour).Format(time.RFC3339Nano)
	body := soapEnvelopeOpen + `<Read xmlns="` + xmlda.Namespace + `">` +
		`<Options ClientRequestHandle="CRH1" RequestDeadline="` + future + `"/>` +
		`<ItemList><Items ItemName="Item1"/></ItemList></Read>` + soapEnvelopeClose
	resp := postSOAP(t, h, body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("got status %d, want 200", resp.StatusCode)
	}
}

func TestHandleRead_ReturnErrorTextGating(t *testing.T) {
	be, _, _ := newMinimalBackend() // Item1 not registered: always E_UNKNOWNITEMNAME
	h := newTestHandler(t, be, Config{}, clock.Real{})

	withText := soapEnvelopeOpen + `<Read xmlns="` + xmlda.Namespace + `">` +
		`<Options ClientRequestHandle="CRH1" ReturnErrorText="true"/>` +
		`<ItemList><Items ItemName="Item1"/></ItemList></Read>` + soapEnvelopeClose
	got := decodeResponse[wire.ReadResponse](t, postSOAP(t, h, withText))
	if len(got.Errors) != 1 || got.Errors[0].Text == "" {
		t.Fatalf("expected non-empty error text when ReturnErrorText=true, got %+v", got.Errors)
	}

	withoutText := soapEnvelopeOpen + `<Read xmlns="` + xmlda.Namespace + `">` +
		`<Options ClientRequestHandle="CRH1" ReturnErrorText="false"/>` +
		`<ItemList><Items ItemName="Item1"/></ItemList></Read>` + soapEnvelopeClose
	got2 := decodeResponse[wire.ReadResponse](t, postSOAP(t, h, withoutText))
	// §3.1.9: "For each OPCError there will be a Text element." An entry
	// without one is not a reduced entry, it is one that should not have
	// been sent — and the client loses nothing, because the code it needs
	// is on the item's own ResultID (asserted below).
	if len(got2.Errors) != 0 {
		t.Fatalf("expected no Errors entries when ReturnErrorText=false, got %+v", got2.Errors)
	}
	// The per-item ResultID itself must still be present regardless.
	if got2.RItemList.Items[0].ResultID != xmlda.ErrUnknownItemName {
		t.Fatalf("got %+v, want E_UNKNOWNITEMNAME regardless of ReturnErrorText", got2.RItemList.Items[0].ResultID)
	}
}

func TestHandleRead_ReturnDiagnosticInfoGating(t *testing.T) {
	be := backend.Backend{Status: newTestStatus(),
		Reader: funcReader(func(context.Context, []backend.ReadRequestItem) (readResults, error) {
			return readResults{{Value: goodSample(xmlda.NewInt32(1)), DiagnosticInfo: "PLC 7, 3 ms"}}, nil
		})}
	h := newTestHandler(t, be, Config{}, clock.Real{})

	withDiag := soapEnvelopeOpen + `<Read xmlns="` + xmlda.Namespace + `">` +
		`<Options ClientRequestHandle="CRH1" ReturnDiagnosticInfo="true"/>` +
		`<ItemList><Items ItemName="Item1"/></ItemList></Read>` + soapEnvelopeClose
	got := decodeResponse[wire.ReadResponse](t, postSOAP(t, h, withDiag)).RItemList.Items[0]
	if got.DiagnosticInfo == nil || *got.DiagnosticInfo != "PLC 7, 3 ms" {
		t.Errorf("DiagnosticInfo %q, want the backend's", deref(got.DiagnosticInfo))
	}

	withoutDiag := soapEnvelopeOpen + `<Read xmlns="` + xmlda.Namespace + `">` +
		`<Options ClientRequestHandle="CRH1" ReturnDiagnosticInfo="false"/>` +
		`<ItemList><Items ItemName="Item1"/></ItemList></Read>` + soapEnvelopeClose
	resp := postSOAP(t, h, withoutDiag)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("got status %d, want 200", resp.StatusCode)
	}
	if raw := readBody(t, resp); strings.Contains(raw, "DiagnosticInfo") {
		t.Errorf("a DiagnosticInfo that was not asked for: %s", raw)
	}
}

// TestItemOptions_AreOffByDefault: ReturnItemTime, ReturnItemPath,
// ReturnItemName and ReturnDiagnosticInfo have default="false" (§3.1.6,
// p.34), in every operation with RequestOptions that returns values.
func TestItemOptions_AreOffByDefault(t *testing.T) {
	be, _, r := newRWBackend(t)
	ref := backend.ItemRef{ItemPath: "P", ItemName: "A"}
	r.Set(ref, xmlda.NewInt32(1))
	h := newTestHandler(t, be, Config{}, nil)
	list := `<ItemList><Items ItemPath="P" ItemName="A" ClientItemHandle="A">` + intValue + `</Items></ItemList>`
	const on = `<Options ReturnItemTime="true" ReturnItemPath="true" ReturnItemName="true"/>`
	for _, op := range []string{"Read", "Write", "Subscribe"} {
		for options, want := range map[string]bool{"": false, "<Options/>": false, on: true} {
			raw := readBody(t, postSOAP(t, h, opElement(op, `ReturnValuesOnReply="true"`, options+list)))
			if !strings.Contains(raw, "<Value") {
				t.Fatalf("%s: no value: %s", op, raw)
			}
			for _, attr := range []string{` Timestamp="2024-01-01T00:00:00`, ` ItemPath="P"`, ` ItemName="A"`} {
				if strings.Contains(raw, attr) != want {
					t.Errorf("%s with %q: %s is there: %v, want %v", op, options, attr, !want, want)
				}
			}
		}
	}
}

// TestReplyTime_FollowsRcvTime: RcvTime is when the request arrived and
// ReplyTime when it was answered (§3.1.8, p.36), so what the backend takes
// lies between them.
func TestReplyTime_FollowsRcvTime(t *testing.T) {
	clk := clocktest.New(testEpoch)
	took := 3 * time.Second
	be := backend.Backend{Status: slowStatus{newTestStatus(), clk, time.Second},
		Reader: funcReader(func(context.Context, []backend.ReadRequestItem) (readResults, error) {
			clk.Advance(took)
			return readResults{{Value: goodSample(xmlda.NewInt32(1))}}, nil
		})}
	h := newTestHandler(t, be, Config{}, clk)
	got := decodeResponse[wire.ReadResponse](t, postSOAP(t, h, readRequestBody([]string{"A"}))).Result
	if !got.RcvTime.Equal(testEpoch) || !got.ReplyTime.Equal(testEpoch.Add(time.Second+took)) {
		t.Errorf("Read: RcvTime %v, ReplyTime %v", got.RcvTime, got.ReplyTime)
	}
	arrived := clk.Now()
	got = decodeResponse[wire.GetStatusResponse](t, postSOAP(t, h, getStatusRequestBody("c"))).Result
	if !got.RcvTime.Equal(arrived) || !got.ReplyTime.Equal(arrived.Add(time.Second)) {
		t.Errorf("GetStatus: RcvTime %v, ReplyTime %v", got.RcvTime, got.ReplyTime)
	}
}
