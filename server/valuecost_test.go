package server

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/internal/valuecheck"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// Tests for what checking and converting the values of one reply may cost: a
// request of 13 KB that named the same item of 1 MB 500 times kept a processor
// busy for up to 57 seconds, for a reply that was a fault anyway.

// countChecked counts, until the test is over, the values of more than 1000
// bytes that are checked or converted, and their bytes. during, if not nil, is
// called for each.
func countChecked(t *testing.T, during func(values int)) (values, bytes *int64) {
	t.Helper()
	values, bytes = new(int64), new(int64)
	count := func(n int) {
		if n < 1000 {
			return
		}
		*values++
		*bytes += int64(n)
		if during != nil {
			during(int(*values))
		}
	}
	valuecheck.Counter.Store(&count)
	t.Cleanup(func() { valuecheck.Counter.Store(nil) })
	return values, bytes
}

// requestTimeEnds sends body to h and lets the time for the request end once
// the test calls end, which waits for that. If the machine is so busy that it
// ends before, it tries again with more time.
//
// What end waits for is the context of the handler, not that of the request
// it is derived from: that one ends first, and for a moment the handler's has
// not ended although the other has.
func requestTimeEnds(t *testing.T, h *Handler, body string, prepare func(end func())) *http.Response {
	t.Helper()
	status := &contextOfStatus{StatusProvider: h.backend.Status}
	h.backend.Status = status
	h.cfg.StatusCacheTTL = -1 // each request asks for the status, with its context
	for timeout := 200 * time.Millisecond; timeout < 20*time.Second; timeout *= 4 {
		ctx, cancel := context.WithTimeout(t.Context(), timeout)
		defer cancel()
		reached := false
		status.ctx = nil
		prepare(func() {
			reached = reached || status.ctx.Err() == nil
			<-status.ctx.Done()
			if err := status.ctx.Err(); err != context.DeadlineExceeded {
				t.Errorf("the context of the handler ended with %v", err)
			}
		})
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)).WithContext(ctx)
		req.Header.Set("Content-Type", "text/xml")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if reached {
			return rec.Result()
		}
	}
	t.Fatal("the request never got as far as it should have")
	return nil
}

// contextOfStatus keeps the context of the first call since ctx was reset.
type contextOfStatus struct {
	backend.StatusProvider
	ctx context.Context
}

func (s *contextOfStatus) GetStatus(ctx context.Context) (backend.ServerStatus, error) {
	if s.ctx == nil {
		s.ctx = ctx
	}
	return s.StatusProvider.GetStatus(ctx)
}

// decodedValue is a value as a client could have written it.
func decodedValue(t *testing.T, xsiType, content string) xmlda.Value {
	t.Helper()
	var element wire.ValueElement
	if err := wire.Decode([]byte(`<Value xmlns:xsi="`+wire.XSINamespace+`" xmlns:xsd="`+xmlda.XSDNamespace+
		`" xmlns:opc="`+xmlda.Namespace+`" xmlns:v="urn:v" xsi:type="`+xsiType+`">`+content+`</Value>`), &element); err != nil {
		t.Fatal(err)
	}
	return element.Value
}

const (
	costItems = 500
	costSize  = 64 << 10
	costLimit = 1 << 20
)

// costHandler has an item A with value v, also as each of its 500 properties,
// and as those of each of the elements that a Browse finds.
func costHandler(t *testing.T, v xmlda.Value, cfg Config) *Handler {
	t.Helper()
	sample := goodSample(v)
	properties := make([]backend.Property, costItems)
	for i := range properties {
		properties[i] = backend.Property{Name: fmt.Sprintf("p%d", i), Namespace: "urn:v", Value: v}
	}
	elements := []backend.BrowseElement{
		{Name: "a", Ref: &backend.ItemRef{ItemName: "A"}, IsItem: true, Properties: properties[:costItems/2]},
		{Name: "b", Ref: &backend.ItemRef{ItemName: "B"}, IsItem: true, Properties: properties[costItems/2:]},
	}
	return newTestHandler(t, backend.Backend{
		Status: newTestStatus(),
		Reader: funcReader(func(_ context.Context, items []backend.ReadRequestItem) (readResults, error) {
			out := make(readResults, len(items))
			for i := range out {
				out[i].Value = sample
			}
			return out, nil
		}),
		Writer: funcWriter(func(_ context.Context, items []backend.WriteRequestItem) (writeResults, error) {
			return make(writeResults, len(items)), nil
		}),
		Browser:    &testBrowser{result: backend.BrowseResult{Elements: elements}},
		Properties: &testProperties{props: map[backend.ItemRef][]backend.Property{{ItemName: "A"}: properties}},
	}, cfg, nil)
}

// valueRequests are requests whose reply has 500 values, by operation. reqType
// is an attribute, or empty.
func valueRequests(reqType string) map[string]string {
	items := `<ItemList ` + reqType + `>` + strings.Repeat(`<Items ItemName="A"/>`, costItems) + `</ItemList>`
	out := map[string]string{
		"Read":               opElement("Read", "", `<Options ReturnDiagnosticInfo="true"/>`+items),
		"Subscribe":          opElement("Subscribe", `ReturnValuesOnReply="true"`, items),
		"Subscribe, checked": opElement("Subscribe", `ReturnValuesOnReply="false"`, items),
	}
	written := `<Value xsi:type="xsd:string">x</Value>`
	if reqType != "" {
		written = `<Value xsi:type="xsd:double">1</Value>`
	} else {
		out["Browse"] = opElement("Browse", `ReturnAllProperties="true" ReturnPropertyValues="true"`, "")
		out["GetProperties"] = opElement("GetProperties", `ReturnAllProperties="true" ReturnPropertyValues="true"`, `<ItemIDs ItemName="A"/>`)
	}
	out["Write"] = writeBody("true", `<Options ReturnDiagnosticInfo="true"/>`, strings.Repeat(`<Items ItemName="A">`+written+`</Items>`, costItems))
	return out
}

// TestValueCost_IsBoundedByTheReply: whatever the number of items and the size
// of their values, the bytes read to check and convert the values are no more
// than the reply could have, plus one value.
func TestValueCost_IsBoundedByTheReply(t *testing.T) {
	digits := strings.Repeat("9", costSize)
	for name, tc := range map[string]struct {
		value   xmlda.Value
		reqType string
		fault   bool // or else no item has a value
	}{
		"string":     {value: xmlda.NewString(digits), fault: true},
		"duration":   {value: duration("P" + digits + "1Y"), fault: true},
		"decimal":    {value: xmlda.NewDecimalValue(xmlda.Decimal(digits)), fault: true},
		"gYear":      {value: decodedValue(t, "xsd:gYear", digits), fault: true},
		"hexBinary":  {value: decodedValue(t, "xsd:hexBinary", digits), fault: true},
		"with entry": {value: decodedValue(t, "xsd:token", digits+"&amp;"), fault: true},
		"array": {value: xmlda.NewArrayValue(xmlda.NewStringArray([]string{digits[:costSize/2], digits[:costSize/2]})),
			fault: true},
		"no text":             {value: xmlda.NewString(digits + "\x01")},
		"no duration":         {value: duration("P" + digits)},
		"mostly comment":      {value: decodedValue(t, "xsd:token", "x<!--"+digits+"-->")},
		"converted":           {value: xmlda.NewString("0." + digits), reqType: "xsd:double"},
		"not convertible":     {value: xmlda.NewString(digits + "x"), reqType: "xsd:double"},
		"too large to fit in": {value: xmlda.NewString(digits), reqType: "xsd:int"},
	} {
		t.Run(name, func(t *testing.T) {
			attr := ""
			if tc.reqType != "" {
				attr = `ReqType="` + tc.reqType + `"`
			}
			for op, body := range valueRequests(attr) {
				h := costHandler(t, tc.value, Config{MaxResponseBytes: costLimit})
				_, read := countChecked(t, nil)
				resp := postSOAP(t, h, body)
				valuecheck.Counter.Store(nil)
				raw := readBody(t, resp)
				limit := int64(costLimit + costSize + 100)
				if op == "Write" {
					// A value that was read for a conversion that failed, or to
					// xsd:string, is read again to be sent. Each has the limit.
					limit *= 2
				}
				if *read > limit {
					t.Errorf("%s: %d bytes of values were read, want at most %d", op, *read, limit)
				}
				if tc.reqType == "" && op == "Subscribe, checked" {
					continue // has no values to look at
				}
				if *read == 0 {
					t.Errorf("%s: no value was looked at, or none was counted", op)
				}
				if wantFault := tc.fault && op != "Write"; strings.Contains(raw, "Fault>") != wantFault {
					t.Errorf("%s: want a fault: %v, got %.300s", op, wantFault, raw)
				} else if !wantFault && strings.HasPrefix(op, "Subscribe") {
					// The items are subscribed, and their values come with a refresh.
					if strings.Contains(raw, "E_OUTOFMEMORY") || strings.Contains(raw, `ServerSubHandle=""`) || !strings.Contains(raw, "ServerSubHandle=") {
						t.Errorf("%s: want a handle and no E_OUTOFMEMORY: %.300s", op, raw)
					}
				} else if !wantFault && !strings.Contains(raw, "E_OUTOFMEMORY") &&
					!strings.Contains(raw, "the item was written, but its value is not returned") && *read > costLimit {
					t.Errorf("%s: nothing says why there are no values: %.300s", op, raw)
				}
			}
		})
	}
}

// TestValueCost_MemoryBudget: the same limit follows from Config.MaxBufferedBytes.
func TestValueCost_MemoryBudget(t *testing.T) {
	h := costHandler(t, xmlda.NewString(strings.Repeat("a", costSize)), Config{})
	h.memory.limit = 2 * costLimit // less than New allows
	_, read := countChecked(t, nil)
	resp := postSOAP(t, h, valueRequests("")["Read"])
	if limit := int64(2*costLimit + requestAllowance + costSize); *read > limit {
		t.Errorf("%d bytes of values were read, want at most %d", *read, limit)
	}
	if f := decodeFault(t, resp); f.Code.Local != xmlda.ErrOutOfMemory.Local {
		t.Errorf("fault %+v", f)
	}
}

// TestValueCost_OneValueIsAlwaysLookedAt: a value above the limit can still
// become one that is not.
func TestValueCost_OneValueIsAlwaysLookedAt(t *testing.T) {
	h := costHandler(t, xmlda.NewString("1."+strings.Repeat("0", 3*costLimit)), Config{MaxResponseBytes: costLimit})
	resp := decodeResponse[wire.ReadResponse](t, postSOAP(t, h,
		opElement("Read", "", `<ItemList ReqType="xsd:double"><Items ItemName="A"/></ItemList>`)))
	if v := resp.RItemList.Items[0].Value; v == nil || !v.Equal(xmlda.NewFloat64(1)) {
		t.Errorf("value %v, want 1", v)
	}
}

// TestValueCost_PolledRefresh: a refresh that is too large is put together
// again, reduced, after measuring what there is. Each step has the limit for
// itself, and may exceed it by a value; the measuring has four times the limit, and what was checked once is not
// checked again.
func TestValueCost_PolledRefresh(t *testing.T) {
	for name, tc := range map[string]struct {
		value   xmlda.Value
		reqType string
	}{
		"string":          {value: xmlda.NewString(strings.Repeat("a", costSize))},
		"gYear":           {value: decodedValue(t, "xsd:gYear", strings.Repeat("9", costSize))},
		"converted":       {value: xmlda.NewDecimalValue(xmlda.Decimal(strings.Repeat("9", costSize))), reqType: "xsd:string"},
		"not convertible": {value: xmlda.NewString(strings.Repeat("a", costSize)), reqType: "xsd:double"},
		"each too large":  {value: xmlda.NewString(strings.Repeat("a", 2*costLimit))},
	} {
		t.Run(name, func(t *testing.T) {
			h := costHandler(t, tc.value, Config{MaxResponseBytes: costLimit})
			attr := ""
			if tc.reqType != "" {
				attr = `ReqType="` + tc.reqType + `"`
			}
			sub := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, valueRequests(attr)["Subscribe, checked"]))
			_, read := countChecked(t, nil)
			_ = readBody(t, postSOAP(t, h, refreshBody("true", sub.ServerSubHandle)))
			_, size := valuecheck.Size(&tc.value)
			if limit := 8*costLimit + 4*size; *read > limit {
				t.Errorf("%d bytes of values were read, want at most %d", *read, limit)
			}
		})
	}
}

// TestValueCost_CheckedOnce: the encoder does not check again what has been
// checked for the reply.
func TestValueCost_CheckedOnce(t *testing.T) {
	// xmllint has to understand the replies, and has no large numbers.
	digits := strings.Repeat("0", 4<<10)
	for name, v := range map[string]xmlda.Value{
		"string":        xmlda.NewString(digits),
		"decimal":       xmlda.NewDecimalValue(xmlda.Decimal(digits)),
		"duration":      duration("P" + digits + "Y"), // goes out as a string, with a ValueTypeQualifier
		"hexBinary":     decodedValue(t, "xsd:hexBinary", digits),
		"array of any":  decodedValue(t, "opc:ArrayOfAnyType", `<opc:anyType xsi:type="xsd:token">`+digits+`</opc:anyType>`),
		"array":         xmlda.NewArrayValue(xmlda.NewStringArray([]string{digits})),
		"with a prefix": decodedValue(t, "xsd:token", digits+"&lt;"),
	} {
		h := costHandler(t, v, Config{})
		for op, body := range map[string]string{
			"Read":          opElement("Read", "", `<ItemList><Items ItemName="A"/></ItemList>`),
			"Write":         writeBody("true", "", `<Items ItemName="A"><Value xsi:type="xsd:anyURI">x</Value></Items>`),
			"Subscribe":     opElement("Subscribe", `ReturnValuesOnReply="true"`, `<ItemList><Items ItemName="A"/></ItemList>`),
			"GetProperties": opElement("GetProperties", `ReturnPropertyValues="true"`, `<ItemIDs ItemName="A"/><PropertyNames xmlns:v="urn:v">v:p0</PropertyNames>`),
		} {
			values, _ := countChecked(t, nil)
			raw := readBody(t, postSOAP(t, h, body))
			sent := int64(strings.Count(raw, digits))
			if sent == 0 || *values != sent {
				t.Errorf("%s, %s: %d values were checked for %d that were sent", name, op, *values, sent)
			}
		}
	}
}

// TestValueCost_DeadlineStopsIt: once the time for the request is over, no
// further value is looked at, and the reply is E_TIMEDOUT. A Write reports its
// results nevertheless.
func TestValueCost_DeadlineStopsIt(t *testing.T) {
	v := xmlda.NewString(strings.Repeat("a", 1000))
	requests := valueRequests("")
	delete(requests, "Subscribe, checked")
	for op, body := range requests {
		t.Run(op, func(t *testing.T) {
			h := costHandler(t, v, Config{})
			var values *int64
			reply := requestTimeEnds(t, h, body, func(end func()) {
				values, _ = countChecked(t, func(n int) {
					if n == 3 {
						end()
					}
				})
			})
			if *values != 3 {
				t.Errorf("%d values were checked, want none after the third", *values)
			}
			if op == "Write" {
				resp := decodeResponse[wire.WriteResponse](t, reply)
				if len(resp.RItemList.Items) != costItems {
					t.Fatalf("%d results", len(resp.RItemList.Items))
				}
				for _, it := range resp.RItemList.Items {
					if !it.ResultID.IsZero() || it.Value != nil || !strings.Contains(deref(it.DiagnosticInfo), "the time for the request was over") {
						t.Fatalf("got %+v, want a successful write without a value, and why", it)
					}
				}
				return
			}
			if f := decodeFault(t, reply); f.Code.Local != xmlda.ErrTimedOut.Local {
				t.Errorf("fault %+v", f)
			}
			if n := h.subs.Count(); n != 0 {
				t.Errorf("%d subscriptions are left that nobody knows of", n)
			}
		})
	}
}

// TestValueCost_DeadlineStopsARefresh: the changes stay for the next one.
func TestValueCost_DeadlineStopsARefresh(t *testing.T) {
	h := costHandler(t, xmlda.NewString(strings.Repeat("a", 1000)), Config{})
	sub := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, valueRequests("")["Subscribe, checked"]))
	var values *int64
	reply := requestTimeEnds(t, h, refreshBody("false", sub.ServerSubHandle), func(end func()) {
		values, _ = countChecked(t, func(n int) {
			if n == 3 {
				end()
			}
		})
	})
	if f := decodeFault(t, reply); f.Code.Local != xmlda.ErrTimedOut.Local || *values != 3 {
		t.Errorf("%d values were checked, fault %+v", *values, f)
	}
	valuecheck.Counter.Store(nil)
	resp := decodeResponse[wire.SubscriptionPolledRefreshResponse](t, postSOAP(t, h, refreshBody("false", sub.ServerSubHandle)))
	if len(resp.RItemList) != 1 || len(resp.RItemList[0].Items) != costItems {
		t.Errorf("the next refresh does not have all items: %+v", resp.RItemList)
	}
}

// TestValueCost_DeadlineStopsTheEncoder: the time can also be over while the
// reply is written.
func TestValueCost_DeadlineStopsTheEncoder(t *testing.T) {
	h := costHandler(t, xmlda.NewString(strings.Repeat("a", 1000)), Config{})
	body := strings.Replace(valueRequests("")["Read"], `<Items ItemName="A"/>`, `<Items ItemName="A" ReqType="xsd:nonsense"/>`, 1)
	reply := requestTimeEnds(t, h, body, func(end func()) {
		h.cfg.ErrorText = func(xmlda.ErrorCode, string) string {
			end() // it is asked when all values have been checked
			return "text"
		}
	})
	if f := decodeFault(t, reply); f.Code.Local != xmlda.ErrTimedOut.Local {
		t.Errorf("fault %+v", f)
	}
}

// TestRead_RequestDeadlineBetweenValues: "E_TIMEDOUT errors for unprocessed
// items" (§3.1.6, p.34), also if it passes while the values are checked.
func TestRead_RequestDeadlineBetweenValues(t *testing.T) {
	h := costHandler(t, xmlda.NewString(strings.Repeat("a", 1000)), Config{})
	var values *int64
	var reply *http.Response
	for timeout, reached := 300*time.Millisecond, false; !reached; timeout *= 4 { // more if the machine is too busy
		deadline := time.Now().Add(timeout)
		values, _ = countChecked(t, func(n int) {
			if n == 3 {
				reached = time.Now().Before(deadline)
				time.Sleep(time.Until(deadline) + 50*time.Millisecond)
			}
		})
		reply = postSOAP(t, h, strings.Replace(valueRequests("")["Read"],
			`<Options `, `<Options RequestDeadline="`+deadline.UTC().Format(time.RFC3339Nano)+`" `, 1))
		if timeout > 20*time.Second {
			t.Fatal("the request never got as far as it should have")
		}
	}
	valuecheck.Counter.Store(nil)
	resp := decodeResponse[wire.ReadResponse](t, reply)
	if *values != 3 {
		t.Errorf("%d values were checked, want 3", *values)
	}
	for i, it := range resp.RItemList.Items {
		if processed := i < 3; processed != it.ResultID.IsZero() || processed != (it.Value != nil) || !processed && it.ResultID != xmlda.ErrTimedOut {
			t.Fatalf("item %d: %+v", i, it)
		}
	}
}

// TestValueCost_SubscribeDecidesByType: whether an item can have the ReqType
// is a question about its type, for which its value is not read. Each of the
// 500 items would add to that, outside of the limit and past the deadline.
func TestValueCost_SubscribeDecidesByType(t *testing.T) {
	digits := strings.Repeat("9", costSize)
	for name, tc := range map[string]struct {
		value   xmlda.Value
		reqType string
	}{
		"decimal":  {xmlda.NewDecimalValue(xmlda.Decimal("0." + digits)), "xsd:dateTime"},
		"duration": {duration("P" + digits + "Y"), "xsd:int"},
		"string":   {xmlda.NewString(digits), "xsd:base64Binary"},
		"token":    {decodedValue(t, "xsd:token", digits), "xsd:string"},
		"array":    {xmlda.NewArrayValue(xmlda.NewStringArray([]string{digits})), "xsd:string"},
	} {
		h := costHandler(t, tc.value, Config{MaxResponseBytes: costLimit})
		for op, body := range valueRequests(`ReqType="` + tc.reqType + `"`) {
			if !strings.HasPrefix(op, "Subscribe") {
				continue
			}
			_, read := countChecked(t, nil)
			raw := readBody(t, postSOAP(t, h, body))
			if *read != 0 {
				t.Errorf("%s, %s: %d bytes of values were read, want none", op, name, *read)
			}
			if n := strings.Count(raw, `ResultID="opc:E_BADTYPE"`); n != costItems {
				t.Errorf("%s, %s: E_BADTYPE for %d items: %.300s", op, name, n, raw)
			}
		}
	}
}

// TestValueCost_RefreshMeasuresNoMoreThanTheLimit: what a refresh that is too
// large encodes, to find out what of it fits, depends on the size of a reply
// and not on the number of items. The values are such that they look much
// smaller than they are.
func TestValueCost_RefreshMeasuresNoMoreThanTheLimit(t *testing.T) {
	for name, v := range map[string]xmlda.Value{
		"small elements":     xmlda.NewArrayValue(xmlda.NewAnyArray(slices.Repeat([]xmlda.Value{xmlda.NewInt32(1)}, 1000))),
		"entities":           xmlda.NewString(strings.Repeat(`"`, 20_000)),
		"entities, too many": xmlda.NewString(strings.Repeat(`"`, costLimit/3)), // larger than a reply, but it does not look like it
	} {
		t.Run(name, func(t *testing.T) {
			h := costHandler(t, v, Config{MaxResponseBytes: costLimit})
			sub := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, valueRequests("")["Subscribe, checked"]))
			for _, all := range []string{"false", "true"} {
				refreshIsMeasured(t, h, refreshBody(all, sub.ServerSubHandle))
			}
		})
	}
}

// refreshIsMeasured sends body, a refresh that is too large, and checks how
// much was encoded to measure its items.
func refreshIsMeasured(t *testing.T, h *Handler, body string) {
	t.Helper()
	var sum, largest int64
	count := func(n int64) { sum, largest = sum+n, max(largest, n) }
	valuecheck.Measured.Store(&count)
	defer valuecheck.Measured.Store(nil)
	_ = readBody(t, postSOAP(t, h, body))
	if limit := 8*costLimit + 2*largest; sum > limit || sum == 0 {
		t.Errorf("%d bytes were encoded to measure items, want at most %d", sum, limit)
	}
}

// TestValueCost_RefreshOfABacklog: the same for items with several buffered
// changes, whether the server polled them or the backend pushed them.
func TestValueCost_RefreshOfABacklog(t *testing.T) {
	ref := backend.ItemRef{ItemName: "A"}
	for _, pushed := range []bool{false, true} {
		t.Run(fmt.Sprintf("pushed=%v", pushed), func(t *testing.T) {
			clk, r := clocktest.New(testEpoch), &eventReader{testReader: newTestReader(), ch: make(chan backend.ChangeEvent)}
			be := backend.Backend{Status: newTestStatus(), Reader: r.testReader}
			if pushed {
				be.Reader = r
			}
			value := func(i int32) xmlda.Value { return xmlda.NewString(strings.Repeat(`"`, 20_000) + fmt.Sprint(i)) }
			r.Set(ref, value(0))
			h := newTestHandler(t, be, Config{ReapInterval: time.Hour, DefaultSamplingRate: time.Second, MaxResponseBytes: costLimit}, clk)
			sub := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, strings.Replace(valueRequests("")["Subscribe, checked"],
				"<ItemList ", `<ItemList EnableBuffering="true" `, 1)))
			for i := range int32(5) {
				v := value(i + 1)
				if pushed {
					r.ch <- backend.ChangeEvent{Ref: ref, Sample: goodSample(v)}
					r.ch <- backend.ChangeEvent{Ref: backend.ItemRef{ItemName: "nobody's"}} // taken once the other has been dealt with
				} else {
					r.Set(ref, v)
				}
				clk.Advance(time.Second)
			}
			// The first refresh takes what waits, and the next ones go on with it.
			for _, all := range []string{"false", "false", "true"} {
				refreshIsMeasured(t, h, refreshBody(all, sub.ServerSubHandle))
			}
		})
	}
}
