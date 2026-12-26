package server

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// Tests for what a Write reports with ReturnValuesOnReply="true": "the
// value which would be returned by the server to the client if the client
// had performed a read request directly after the write request" (§3.4.1,
// p.52).

type readResults = []backend.Result[backend.ItemSample]
type writeResults = []backend.Result[backend.WriteOutcome]

// funcReader and funcWriter make a backend of functions.
type funcReader func(context.Context, []backend.ReadRequestItem) (readResults, error)

func (f funcReader) Read(ctx context.Context, items []backend.ReadRequestItem) (readResults, error) {
	return f(ctx, items)
}

type funcWriter func(context.Context, []backend.WriteRequestItem) (writeResults, error)

func (f funcWriter) Write(ctx context.Context, items []backend.WriteRequestItem) (writeResults, error) {
	return f(ctx, items)
}

func goodSample(v xmlda.Value) backend.ItemSample {
	return backend.ItemSample{Value: v, Quality: xmlda.NewGoodQuality(), Timestamp: testEpoch}
}

const (
	intValue    = `<Value xsi:type="xsd:int">1</Value>`
	diagOptions = `<Options ReturnDiagnosticInfo="true" ReturnItemTime="true"/>`
)

func writeBody(returnValues, options, items string) string {
	return opElement("Write", `ReturnValuesOnReply="`+returnValues+`"`, options+`<ItemList>`+items+`</ItemList>`)
}

func writeItem(name, value string) string {
	return `<Items ItemName="` + name + `" ClientItemHandle="` + name + `">` + value + `</Items>`
}

func TestHandleWrite_ReadsTheItemsBack(t *testing.T) {
	var order []string
	var asked []backend.ReadRequestItem
	stuck := time.Date(2024, 5, 1, 12, 0, 0, 0, time.UTC)
	be := backend.Backend{
		Status: newTestStatus(),
		Writer: funcWriter(func(_ context.Context, items []backend.WriteRequestItem) (writeResults, error) {
			order = append(order, "write")
			out := make(writeResults, len(items))
			for i, it := range items {
				if it.Ref.ItemName == "refused" {
					out[i].ResultID = xmlda.ErrReadOnly
				}
			}
			return out, nil
		}),
		// The device holds something other than what was written, of
		// uncertain quality and older than the request.
		Reader: funcReader(func(_ context.Context, items []backend.ReadRequestItem) (readResults, error) {
			order = append(order, "read")
			asked = append(asked, items...)
			out := make(readResults, len(items))
			for i := range items {
				out[i].Value = backend.ItemSample{Value: xmlda.NewInt32(int32(70 + i)),
					Quality: xmlda.NewQuality(xmlda.QualityUncertain, xmlda.LimitHigh, 3), Timestamp: stuck}
			}
			return out, nil
		}),
	}
	h := newTestHandler(t, be, Config{}, nil)
	body := func(returnValues, options string) string {
		return opElement("Write", `ReturnValuesOnReply="`+returnValues+`"`, options+`<ItemList ItemPath="P">`+
			writeItem("A", intValue)+writeItem("refused", intValue)+writeItem("B", intValue)+`</ItemList>`)
	}

	got := decodeResponse[xmlda.WriteResponse](t, postSOAP(t, h, body("true", diagOptions))).RItemList.Items
	if !slices.Equal(order, []string{"write", "read"}) {
		t.Fatalf("backend calls %v, want one Write and then one Read", order)
	}
	want := []backend.ReadRequestItem{{Ref: backend.ItemRef{ItemPath: "P", ItemName: "A"}}, {Ref: backend.ItemRef{ItemPath: "P", ItemName: "B"}}}
	if !slices.Equal(asked, want) {
		t.Errorf("read back %+v, want %+v: only what was written, and from the device", asked, want)
	}
	for i, handle := range []string{"A", "B"} {
		iv := itemByHandle(t, got, handle)
		if iv.Value == nil || !iv.Value.Equal(xmlda.NewInt32(int32(70+i))) {
			t.Errorf("%s: Value %v, want the %d the item has now", handle, iv.Value, 70+i)
		}
		if iv.Quality == nil || iv.Quality.QualityField() != xmlda.QualityUncertain {
			t.Errorf("%s: Quality %+v, want the item's own", handle, iv.Quality)
		}
		if iv.Timestamp == nil || !iv.Timestamp.Equal(stuck) {
			t.Errorf("%s: Timestamp %v, want the item's own", handle, iv.Timestamp)
		}
	}
	// "Values are never returned if the Write fails."
	if iv := itemByHandle(t, got, "refused"); iv.ResultID != xmlda.ErrReadOnly || iv.Value != nil {
		t.Errorf("refused: ResultID %v, Value %v; want E_READONLY and none", iv.ResultID, iv.Value)
	}

	// "Timestamp is only present if ReturnItemTime was True" (p.54).
	for _, iv := range decodeResponse[xmlda.WriteResponse](t, postSOAP(t, h, body("true", ""))).RItemList.Items {
		if iv.Timestamp != nil {
			t.Errorf("%s: a Timestamp that was not asked for", iv.ClientItemHandle)
		}
	}

	order = nil
	postSOAP(t, h, body("false", ""))
	if !slices.Equal(order, []string{"write"}) {
		t.Errorf("backend calls %v without ReturnValuesOnReply, want just the Write", order)
	}
}

// TestHandleWrite_CompleteOutcomeNeedsNoRead: a backend that knows value,
// quality and timestamp of what it wrote spares the extra read. One that
// knows only part of it does not, or the rest would have to be invented.
func TestHandleWrite_CompleteOutcomeNeedsNoRead(t *testing.T) {
	v, q, ts := xmlda.NewInt32(100), xmlda.NewQuality(xmlda.QualityUncertain, xmlda.LimitNone, 0), testEpoch.Add(time.Minute)
	for name, tc := range map[string]struct {
		outcome backend.WriteOutcome
		reads   int
	}{
		"complete":     {backend.WriteOutcome{Clamped: true, Value: &v, Quality: &q, Timestamp: &ts}, 0},
		"no quality":   {backend.WriteOutcome{Clamped: true, Value: &v, Timestamp: &ts}, 1},
		"no timestamp": {backend.WriteOutcome{Clamped: true, Value: &v, Quality: &q}, 1},
		"flag only":    {backend.WriteOutcome{Clamped: true}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			reads := 0
			be := backend.Backend{Status: newTestStatus(), Writer: outcomeWriter{backend.Result[backend.WriteOutcome]{Value: tc.outcome}},
				Reader: funcReader(func(context.Context, []backend.ReadRequestItem) (readResults, error) {
					reads++
					return readResults{{Value: backend.ItemSample{Value: v, Quality: q, Timestamp: ts}}}, nil
				})}
			h := newTestHandler(t, be, Config{}, nil)
			iv := decodeResponse[xmlda.WriteResponse](t, postSOAP(t, h, writeBody("true", diagOptions,
				writeItem("A", `<Value xsi:type="xsd:int">1000</Value>`)))).RItemList.Items[0]
			if reads != tc.reads {
				t.Errorf("%d reads, want %d", reads, tc.reads)
			}
			if iv.ResultID != xmlda.SuccessClamp || iv.Value == nil || !iv.Value.Equal(v) ||
				iv.Quality == nil || iv.Quality.QualityField() != q.QualityField() || iv.Timestamp == nil || !iv.Timestamp.Equal(ts) {
				t.Errorf("got %+v, want S_CLAMP with the clamped value, its quality and its time", iv)
			}
		})
	}
}

// TestHandleWrite_ReadBackProblemIsNotAWriteFailure: a client repeats a
// write it is told has failed. If the write took effect and only its value
// cannot be shown, that is what the reply has to say.
func TestHandleWrite_ReadBackProblemIsNotAWriteFailure(t *testing.T) {
	bad := xmlda.NewDuration("secret-garbage")
	cases := map[string]struct {
		read   funcReader
		reason string
		log    string
	}{
		"call fails": {func(context.Context, []backend.ReadRequestItem) (readResults, error) {
			return nil, errors.New("PLC 7 unreachable")
		}, "could not be read back", "PLC 7 unreachable"},
		"panic": {func(context.Context, []backend.ReadRequestItem) (readResults, error) { panic("boom") },
			"could not be read back", "panic recovered"},
		"wrong number of results": {func(context.Context, []backend.ReadRequestItem) (readResults, error) { return nil, nil },
			"E_FAIL", "wrong number of results"},
		"item error": {func(_ context.Context, items []backend.ReadRequestItem) (readResults, error) {
			return readResults{{ResultID: xmlda.ErrAccessDenied, DiagnosticInfo: "locked"}}, nil
		}, "E_ACCESS_DENIED: locked", "could not be read back"},
		"unencodable": {func(context.Context, []backend.ReadRequestItem) (readResults, error) {
			return readResults{{Value: goodSample(bad)}}, nil
		}, "cannot be represented", "cannot be encoded"},
	}
	for name, tc := range cases {
		for code, res := range map[string]backend.Result[backend.WriteOutcome]{
			"written": {DiagnosticInfo: "by hand"},
			"clamped": {DiagnosticInfo: "by hand", Value: backend.WriteOutcome{Clamped: true}},
		} {
			t.Run(name+"/"+code, func(t *testing.T) {
				h, log := newLoggedHandler(t, backend.Backend{Status: newTestStatus(), Reader: tc.read, Writer: outcomeWriter{res}})
				got := decodeResponse[xmlda.WriteResponse](t, postSOAP(t, h, writeBody("true", diagOptions, writeItem("A", intValue))))
				iv := got.RItemList.Items[0]
				want := xmlda.ErrorCode{}
				if code == "clamped" {
					want = xmlda.SuccessClamp
				}
				if iv.ResultID != want || iv.Value != nil || iv.Timestamp != nil {
					t.Errorf("ResultID %v, Value %v, Timestamp %v; want the result of the write, %v, and nothing else", iv.ResultID, iv.Value, iv.Timestamp, want)
				}
				// Without a value the schema's default quality, good, is
				// the one thing the item must not claim.
				if iv.Quality == nil || !iv.Quality.IsBad() {
					t.Errorf("Quality %+v, want an explicit bad", iv.Quality)
				}
				if d := deref(iv.DiagnosticInfo); !strings.Contains(d, "by hand") || !strings.Contains(d, tc.reason) ||
					strings.Contains(d, "secret") || strings.Contains(d, "PLC 7") {
					t.Errorf("DiagnosticInfo %q, want the write's own text and %q", d, tc.reason)
				}
				if logged := strings.Join(log.Lines(), "\n"); !strings.Contains(logged, tc.log) {
					t.Errorf("the log does not say %q:\n%s", tc.log, logged)
				}
			})
		}
	}
}

// TestHandleWrite_ReturnedTypeIsTheWrittenOne: "The data type of the
// returned value(s) shall match the data type of the value(s) being
// supplied in the Write request" (§3.4.2, p.54). A value that type cannot
// hold comes as it is: the write succeeded, and there is a value to show.
func TestHandleWrite_ReturnedTypeIsTheWrittenOne(t *testing.T) {
	for name, tc := range map[string]struct {
		written string
		has     xmlda.Value
		want    xmlda.Value
	}{
		"converted":     {`<Value xsi:type="xsd:int">42</Value>`, xmlda.NewFloat64(42), xmlda.NewInt32(42)},
		"out of range":  {`<Value xsi:type="xsd:byte">42</Value>`, xmlda.NewInt32(4200), xmlda.NewInt32(4200)},
		"no conversion": {`<Value xsi:type="xsd:int">42</Value>`, xmlda.NewArrayValue(xmlda.NewInt32Array([]int32{1})), xmlda.NewArrayValue(xmlda.NewInt32Array([]int32{1}))},
	} {
		t.Run(name, func(t *testing.T) {
			r := newTestReader()
			r.Set(backend.ItemRef{ItemName: "A"}, tc.has)
			h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r, Writer: echoWriter{}}, Config{}, nil)
			iv := decodeResponse[xmlda.WriteResponse](t, postSOAP(t, h, writeBody("true", "", writeItem("A", tc.written)))).RItemList.Items[0]
			if !iv.ResultID.IsZero() || iv.Value == nil || !iv.Value.Equal(tc.want) {
				t.Errorf("ResultID %v, Value %v; want none and %v", iv.ResultID, iv.Value, tc.want)
			}
		})
	}
}

// TestHandleWrite_ResponseTooLarge: a fault says that the operation "fails
// entirely" (§2.6, p.21). Once the items are written, that is not true, so
// the reply is cut down to the results of the writes instead; and a request
// for which even those would not fit is refused before anything is written.
func TestHandleWrite_ResponseTooLarge(t *testing.T) {
	const limit = 10_000
	big := strings.Repeat("v", 2*limit)
	run := func(t *testing.T, w backend.Writer, body string) (*http.Response, *recordingLogger, *causeMetrics) {
		t.Helper()
		r := newTestReader()
		r.Set(backend.ItemRef{ItemName: "A"}, xmlda.NewString(big))
		log, metrics := &recordingLogger{}, newCauseMetrics()
		h, err := New(Deps{Backend: backend.Backend{Status: newTestStatus(), Reader: r, Writer: w}, Logger: log, Metrics: metrics},
			Config{MaxResponseBytes: limit})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = h.Shutdown(context.Background()) })
		return postSOAP(t, h, body), log, metrics
	}
	logsLimit := func(t *testing.T, log *recordingLogger) {
		t.Helper()
		if lines := log.Lines(); len(lines) != 1 || !strings.HasPrefix(lines[0], "WARN ") || !strings.Contains(lines[0], "limit Config.MaxResponseBytes value 10000") {
			t.Errorf("log %q, want one warning naming the limit", lines)
		}
	}

	t.Run("values", func(t *testing.T) {
		resp, log, metrics := run(t, echoWriter{}, writeBody("true", diagOptions, writeItem("A", intValue)))
		iv := decodeResponse[xmlda.WriteResponse](t, resp).RItemList.Items[0]
		if !iv.ResultID.IsZero() || iv.Value != nil || iv.Quality == nil || !iv.Quality.IsBad() ||
			!strings.Contains(deref(iv.DiagnosticInfo), "too large") {
			t.Errorf("got %+v, want a successful write without a value, and why", iv)
		}
		logsLimit(t, log)
		if len(metrics.causes) != 0 {
			t.Errorf("a served request was counted as failed: %v", metrics.causes)
		}
	})
	t.Run("diagnostics", func(t *testing.T) {
		resp, log, _ := run(t, outcomeWriter{backend.Result[backend.WriteOutcome]{ResultID: xmlda.ErrReadOnly, DiagnosticInfo: big}},
			writeBody("false", diagOptions, writeItem("A", intValue)))
		if iv := decodeResponse[xmlda.WriteResponse](t, resp).RItemList.Items[0]; iv.ResultID != xmlda.ErrReadOnly || deref(iv.DiagnosticInfo) != "" {
			t.Errorf("got %+v, want E_READONLY and a blank DiagnosticInfo", iv)
		}
		logsLimit(t, log)
	})
	t.Run("results alone", func(t *testing.T) {
		resp, log, metrics := run(t, funcWriter(func(context.Context, []backend.WriteRequestItem) (writeResults, error) {
			t.Error("the items were written although the reply could never say so")
			return nil, errors.New("called")
		}), writeBody("false", "", strings.Repeat(writeItem(strings.Repeat("A", 500), intValue), 20)))
		if f := decodeFault(t, resp); f == nil || f.Code.Local != "E_OUTOFMEMORY" {
			t.Errorf("got %+v, want E_OUTOFMEMORY", f)
		}
		logsLimit(t, log)
		if metrics.count("Write:response_too_large") != 1 {
			t.Errorf("counted %v, want Write:response_too_large", metrics.causes)
		}
	})
}
