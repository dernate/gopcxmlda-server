package server

import (
	"context"
	"errors"
	"fmt"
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

// TestWriteOnlyItem: for an item that is write-only "the
// server will return E_WRITEONLY in the response for this item. The
// response will provide an empty value element and its type will be
// xsi:nil" — in the same words for Read (§3.3.2, p.49) and Write (§3.4.1,
// p.52). Whether the reply has that element is up to writeOnlyAsNil, and at
// present it does not; the backend's value does not get out either way. For
// the Write that is not a failure: E_WRITEONLY says that the value "may not be
// ... returned as part of a write response" (p.38).
func TestWriteOnlyItem(t *testing.T) {
	if writeOnlyAsNil {
		t.Error("the owner has not decided for the empty Value yet")
	}
	defer func(was bool) { writeOnlyAsNil = was }(writeOnlyAsNil)
	for _, writeOnlyAsNil = range []bool{false, true} {
		t.Run(fmt.Sprintf("writeOnlyAsNil=%v", writeOnlyAsNil), testWriteOnlyItem)
	}
}

func testWriteOnlyItem(t *testing.T) {
	written := 0
	typed := xmlda.NewNil(xmlda.QName{Space: xmlda.XSDNamespace, Local: "double"})
	be := backend.Backend{Status: newTestStatus(),
		Reader: funcReader(func(_ context.Context, items []backend.ReadRequestItem) (readResults, error) {
			out := make(readResults, len(items))
			for i, it := range items {
				out[i].ResultID = xmlda.ErrWriteOnly
				if it.Ref.ItemName == "typed" {
					out[i].Value.Value = typed
				}
				if it.Ref.ItemName == "value" { // must not get out
					out[i].Value = goodSample(xmlda.NewInt32(5))
				}
			}
			return out, nil
		}),
		Writer: funcWriter(func(_ context.Context, items []backend.WriteRequestItem) (writeResults, error) {
			written += len(items)
			out := make(writeResults, len(items))
			for i, it := range items {
				out[i].Value.Clamped = it.Ref.ItemName == "typed"
			}
			return out, nil
		})}
	h := newTestHandler(t, be, Config{}, nil)
	items := func(content string) string {
		return writeItem("plain", content) + writeItem("typed", content) + writeItem("value", content)
	}
	check := func(op, raw string, got []xmlda.ItemValue, errs xmlda.Errors) {
		t.Helper()
		for _, iv := range got {
			if iv.ResultID != xmlda.ErrWriteOnly || (iv.Value != nil) != writeOnlyAsNil || iv.Quality == nil || !iv.Quality.IsBad() {
				t.Errorf("%s: %s is %+v, want E_WRITEONLY and bad quality, a Value only if it is to be nil", op, iv.ClientItemHandle, iv)
			}
		}
		if !writeOnlyAsNil {
			if strings.Contains(raw, "<Value") {
				t.Errorf("%s: a Value for a write-only item:\n%s", op, raw)
			}
		} else if n := strings.Count(raw, `<Value xsi:nil="true"></Value>`); n != 2 {
			t.Errorf("%s: %d empty values of type xsi:nil, want 2:\n%s", op, n, raw)
		}
		if writeOnlyAsNil && !strings.Contains(raw, `<Value xsi:type="xsd:double" xsi:nil="true"></Value>`) {
			t.Errorf("%s: the type the backend declared is gone:\n%s", op, raw)
		}
		if len(errs) != 1 || errs[0].ID != xmlda.ErrWriteOnly {
			t.Errorf("%s: Errors %+v, want E_WRITEONLY", op, errs)
		}
	}
	raw := readBody(t, postSOAP(t, h, opElement("Read", "", `<ItemList>`+items("")+`</ItemList>`)))
	read := decodeResponseFrom[xmlda.ReadResponse](t, raw)
	check("Read", raw, read.RItemList.Items, read.Errors)

	raw = readBody(t, postSOAP(t, h, writeBody("true", diagOptions, items(intValue))))
	write := decodeResponseFrom[xmlda.WriteResponse](t, raw)
	check("Write", raw, write.RItemList.Items, write.Errors)
	if written != 3 {
		t.Errorf("%d items written, want 3", written)
	}
	// The code of the write has no place left but this one.
	for handle, want := range map[string]string{"plain": "was written", "typed": "S_CLAMP"} {
		if d := deref(itemByHandle(t, write.RItemList.Items, handle).DiagnosticInfo); !strings.Contains(d, want) {
			t.Errorf("Write: DiagnosticInfo of %s is %q, want it to say %q", handle, d, want)
		}
	}

	// "The Value element is only present if ReturnValuesOnReply was True."
	be.Writer = outcomeWriter{backend.Result[backend.WriteOutcome]{ResultID: xmlda.ErrWriteOnly}}
	raw = readBody(t, postSOAP(t, newTestHandler(t, be, Config{}, nil), writeBody("false", "", items(intValue))))
	if strings.Contains(raw, "<Value") {
		t.Errorf("a Value that was not asked for: %s", raw)
	}
}

// longCode is a vendor code far longer than any of the specification's.
var longCode = xmlda.QName{Space: "http://vendor.example/" + strings.Repeat("n", 300), Local: "_" + strings.Repeat("X", 200)}

// TestHandleWrite_SizeLimitIsSettledBeforeWriting: whatever the backend
// answers, a request it was given is answered with the result of each item,
// and only one whose results might not fit is refused.
func TestHandleWrite_SizeLimitIsSettledBeforeWriting(t *testing.T) {
	const limit = 10_000
	vendor := func(prefix string) xmlda.ErrorCode {
		return xmlda.ErrorCode{QName: xmlda.QName{Space: longCode.Space, Local: prefix + longCode.Local}}
	}
	for name, tc := range map[string]struct {
		code     xmlda.ErrorCode // of the write
		readBack xmlda.ErrorCode
		options  string
		failed   bool
	}{
		"written":            {},
		"standard error":     {code: xmlda.ErrUnknownItemPath, failed: true},
		"vendor error":       {code: vendor("E"), failed: true},
		"vendor success":     {code: vendor("S")},
		"without namespace":  {code: xmlda.ErrorCode{QName: xmlda.QName{Local: "E" + longCode.Local}}, failed: true},
		"long code of OPC's": {code: xmlda.ErrorCode{QName: xmlda.QName{Space: xmlda.Namespace, Local: "E" + longCode.Local}}, failed: true},
		"write-only":         {readBack: xmlda.ErrWriteOnly, failed: true},
		"not readable":       {readBack: xmlda.ErrAccessDenied},
		"all options": {code: vendor("E"), failed: true,
			options: `<Options ReturnDiagnosticInfo="true" ReturnItemName="true" ReturnItemPath="true" ReturnItemTime="true" ClientRequestHandle="&lt;&quot;&amp;"/>`},
	} {
		t.Run(name, func(t *testing.T) {
			wrote := 0
			be := backend.Backend{Status: newTestStatus(),
				Writer: funcWriter(func(_ context.Context, items []backend.WriteRequestItem) (writeResults, error) {
					wrote += len(items)
					return slices.Repeat(writeResults{{ResultID: tc.code, DiagnosticInfo: strings.Repeat("d", 50)}}, len(items)), nil
				}),
				Reader: funcReader(func(_ context.Context, items []backend.ReadRequestItem) (readResults, error) {
					return slices.Repeat(readResults{{ResultID: tc.readBack, Value: goodSample(xmlda.NewInt32(1))}}, len(items)), nil
				})}
			bounded := newTestHandler(t, be, Config{MaxResponseBytes: limit}, nil)
			unbounded := newTestHandler(t, be, Config{MaxResponseBytes: -1, MaxBufferedBytes: -1}, nil)
			const item = "&amp;&quot;"
			written, refused := 0, 0
			for n := 1; n <= 160; n++ {
				list := `<ItemList ItemPath="P">` + strings.Repeat(writeItem(item, intValue), n) + `</ItemList>`
				wrote = 0
				resp := postSOAP(t, bounded, opElement("Write", `ReturnValuesOnReply="true"`, tc.options+list))
				if wrote == 0 {
					if f := decodeFault(t, resp); f == nil || f.Code.Local != "E_OUTOFMEMORY" || !strings.Contains(f.Text, "nothing was written") {
						t.Fatalf("%d items: not written, and the answer is %+v", n, f)
					}
					refused = n
					break
				}
				written = n
				raw := readBody(t, resp)
				if len(raw) > limit {
					t.Fatalf("%d items: %d bytes", n, len(raw))
				}
				items := decodeResponseFrom[xmlda.WriteResponse](t, raw).RItemList.Items
				if len(items) != n {
					t.Fatalf("%d items written and %d reported", n, len(items))
				}
				for _, iv := range items {
					if iv.ResultID.IsError() != tc.failed || iv.ClientItemHandle != `&"` {
						t.Fatalf("%d items: got %+v, want a failure: %v", n, iv, tc.failed)
					}
				}
			}
			if refused == 0 {
				t.Fatal("no number of items is refused")
			}

			// The boundary is where the results alone, with a code for each
			// item, reach the limit.
			be.Writer = outcomeWriter{backend.Result[backend.WriteOutcome]{ResultID: xmlda.ErrUnknownItemName}}
			unbounded.backend = be
			smallest := func(n int) int {
				list := `<ItemList ItemPath="P">` + strings.Repeat(writeItem(item, intValue), n) + `</ItemList>`
				raw := readBody(t, postSOAP(t, unbounded, opElement("Write", "", strings.Replace(tc.options+list, "<Options ", `<Options ReturnErrorText="false" `, 1))))
				if tc.options == "" {
					raw = readBody(t, postSOAP(t, unbounded, opElement("Write", "", `<Options ReturnErrorText="false"/>`+list)))
				}
				return len(strings.ReplaceAll(raw, `<Quality xsi:type="opc:OPCQuality" QualityField="bad" LimitField="none"></Quality>`, ""))
			}
			if a, b := smallest(written), smallest(refused); a > limit || b <= limit {
				t.Errorf("%d items written and %d refused, whose results take up to %d and %d bytes", written, refused, a, b)
			}
			if tc.options == "" && written < 60 {
				t.Errorf("only %d items accepted", written)
			}
		})
	}
}

// TestHandleWrite_ReadBackIsReportedAsRead: what qualifies the value is
// reported with it, unless the write has something to say itself; and a
// value that is null has the type it has, there being nothing to convert.
func TestHandleWrite_ReadBackIsReportedAsRead(t *testing.T) {
	for name, tc := range map[string]struct {
		clamped bool
		want    xmlda.ErrorCode
	}{"written": {false, vendorSuccess}, "clamped": {true, xmlda.SuccessClamp}} {
		t.Run(name, func(t *testing.T) {
			null := xmlda.NewNil(xmlda.QName{Space: xmlda.XSDNamespace, Local: "double"})
			be := backend.Backend{Status: newTestStatus(), Writer: outcomeWriter{backend.Result[backend.WriteOutcome]{Value: backend.WriteOutcome{Clamped: tc.clamped}}},
				Reader: funcReader(func(context.Context, []backend.ReadRequestItem) (readResults, error) {
					return readResults{{ResultID: vendorSuccess, Value: goodSample(xmlda.NewInt32(3))}, {Value: goodSample(null)}}, nil
				})}
			got := decodeResponse[xmlda.WriteResponse](t, postSOAP(t, newTestHandler(t, be, Config{}, nil),
				writeBody("true", "", writeItem("A", intValue)+writeItem("null", intValue)))).RItemList.Items
			if iv := itemByHandle(t, got, "A"); iv.ResultID != tc.want || iv.Value == nil || !iv.Value.Equal(xmlda.NewInt32(3)) {
				t.Errorf("got %+v, want %v with the value", iv, tc.want)
			}
			if iv := itemByHandle(t, got, "null"); iv.Value == nil || !iv.Value.IsNil() || iv.Value.TypeName() != null.TypeName() {
				t.Errorf("got %+v, want the null of the item's own type", iv.Value)
			}
		})
	}
}

// TestWriteOnlyItem_UnencodableType: a type no response can name must not
// cost the items next to it.
func TestWriteOnlyItem_UnencodableType(t *testing.T) {
	be := backend.Backend{Status: newTestStatus(), Reader: funcReader(func(context.Context, []backend.ReadRequestItem) (readResults, error) {
		return readResults{{Value: goodSample(xmlda.NewInt32(1))},
			{ResultID: xmlda.ErrWriteOnly, Value: backend.ItemSample{Value: xmlda.NewNil(xmlda.QName{Space: "urn:x", Local: "a b<"})}}}, nil
	})}
	raw := readBody(t, postSOAP(t, newTestHandler(t, be, Config{}, nil), readRequestBody([]string{"fine", "write-only"})))
	got := decodeResponseFrom[xmlda.ReadResponse](t, raw).RItemList.Items
	if len(got) != 2 || got[0].Value == nil || got[1].ResultID != xmlda.ErrWriteOnly || strings.Contains(raw, "a b") {
		t.Errorf("got %s, want the value, and E_WRITEONLY without the type", raw)
	}
}

// TestHandleWrite_NothingFits: the last resort still tells that the items
// were written. The check before writing excludes it, so the limit changes
// here while they are.
func TestHandleWrite_NothingFits(t *testing.T) {
	be, _, _ := newRWBackend(t)
	h := newTestHandler(t, be, Config{}, nil)
	h.backend.Writer = funcWriter(func(_ context.Context, items []backend.WriteRequestItem) (writeResults, error) {
		h.cfg.MaxResponseBytes = 100
		return make(writeResults, len(items)), nil
	})
	f := decodeFault(t, postSOAP(t, h, writeBody("false", "", writeItem("A", intValue))))
	if f == nil || f.Code.Local != "E_FAIL" || !strings.Contains(f.Text, "the write was carried out") || !strings.Contains(f.Text, "read the items") {
		t.Errorf("got %+v, want E_FAIL saying that the write was carried out", f)
	}
}

// TestHandleWrite_LongTextsAreDropped: the texts of Errors have no bound
// either. The code each of them is for is on the item.
func TestHandleWrite_LongTextsAreDropped(t *testing.T) {
	be := backend.Backend{Status: newTestStatus(), Reader: newTestReader(), Writer: outcomeWriter{backend.Result[backend.WriteOutcome]{ResultID: xmlda.ErrRange}}}
	h := newTestHandler(t, be, Config{MaxResponseBytes: 10_000,
		ErrorText: func(xmlda.ErrorCode, string) string { return strings.Repeat("t", 20_000) }}, nil)
	got := decodeResponse[xmlda.WriteResponse](t, postSOAP(t, h, writeBody("false", "", writeItem("A", intValue))))
	iv := got.RItemList.Items[0]
	if iv.ResultID != xmlda.ErrRange || iv.Quality == nil || !iv.Quality.IsBad() || len(got.Errors) != 0 {
		t.Errorf("got %+v, Errors %d; want E_RANGE with bad quality, and no Errors", iv, len(got.Errors))
	}
}
