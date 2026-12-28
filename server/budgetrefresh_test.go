package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/internal/soap"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestMemoryBudget_RefusedRefreshLosesNothing: while other requests hold all
// of Config.MaxBufferedBytes, a refresh is told to come back. The changes it
// was to deliver must still be there then, all of them: reducing the reply
// instead would lose changes over a shortage that lasts for a moment.
func TestMemoryBudget_RefusedRefreshLosesNothing(t *testing.T) {
	for _, all := range []string{"false", "true"} {
		h, r, fake, handles := undeliveredSetup(t, Config{}, "A")
		// One of them fits into requestAllowance.
		for _, letter := range []string{"a", "b", "c"} {
			r.Set(backend.ItemRef{ItemName: "A"}, xmlda.NewString(letter+strings.Repeat("v", 60<<10)))
			fake.Advance(time.Second)
		}
		others := h.memory.limit
		h.memory.take(others)
		for range 3 {
			wantOverload(t, postSOAP(t, h, refreshBody(all, handles[0])))
		}
		h.memory.used.Add(-others)
		got := decodeResponse[wire.SubscriptionPolledRefreshResponse](t, postSOAP(t, h, refreshBody(all, handles[0])))
		if s := texts(t, got); s != "abc" || got.DataBufferOverflow {
			t.Errorf("ReturnAllItems=%s: then %q (overflow %v), want all of abc", all, s, got.DataBufferOverflow)
		}
		if used := h.memory.used.Load(); used != 0 {
			t.Errorf("%d bytes still counted with no request in flight", used)
		}
	}
}

// TestMemoryBudget_RefreshIsReducedToIt: a reply that would not even fit if
// the server were idle is not a matter of coming back. As with
// Config.MaxResponseBytes, the oldest changes are left out, or the client
// would never get past them.
func TestMemoryBudget_RefreshIsReducedToIt(t *testing.T) {
	for name, maxResponse := range map[string]int64{"no other limit": -1, "MaxResponseBytes above it": 10 << 20} {
		t.Run(name, func(t *testing.T) {
			h, r, fake, handles := undeliveredSetup(t, Config{MaxResponseBytes: maxResponse, MaxBufferedBytes: -1}, "Large", "Small")
			log := &recordingLogger{}
			h.log = log
			h.memory.limit = 1 << 20
			for i := range 20 {
				letter := string(rune('a' + i))
				r.Set(backend.ItemRef{ItemName: "Large"}, xmlda.NewString(letter+strings.Repeat("v", 100<<10)))
				r.Set(backend.ItemRef{ItemName: "Small"}, xmlda.NewString(letter))
				fake.Advance(time.Second)
			}
			raw := readBody(t, postSOAP(t, h, refreshBody("false", handles...)))
			got := decodeResponseFrom[wire.SubscriptionPolledRefreshResponse](t, raw)
			large, small, _ := strings.Cut(texts(t, got), "t")
			if small != "abcdefghijklmnopqrst" {
				t.Errorf("the small subscription lost changes: %q", small)
			}
			// 1 MiB and the allowance, less the unfinished last chunk.
			if !strings.HasPrefix(large, "!") || !strings.HasSuffix("abcdefghijklmnopqrs", large[1:]) || !got.DataBufferOverflow || len(large) < 6 {
				t.Errorf("large subscription: %q (overflow %v), want its latest changes, marked", large, got.DataBufferOverflow)
			}
			if logged := strings.Join(log.Lines(), "\n"); !strings.Contains(logged, "reply reduced") || !strings.Contains(logged, "limit Config.MaxBufferedBytes") {
				t.Errorf("the log does not name the limit: %s", logged)
			}
		})
	}
}

// TestMemoryBudget_RefusedSubscribeLeavesNoSubscription: the client does not
// get the handle.
func TestMemoryBudget_RefusedSubscribeLeavesNoSubscription(t *testing.T) {
	r := newTestReader()
	r.Set(backend.ItemRef{ItemName: "Big"}, xmlda.NewString(strings.Repeat("v", 1<<20)))
	h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r}, Config{ReapInterval: time.Hour}, nil)
	body := opElement("Subscribe", `ReturnValuesOnReply="true"`, `<ItemList><Items ItemName="Big"/></ItemList>`)
	limit := h.memory.limit
	h.memory.take(limit)
	wantOverload(t, postSOAP(t, h, body))
	h.memory.used.Add(-limit)
	h.memory.limit = 512 << 10
	if f := decodeFault(t, postSOAP(t, h, body)); f == nil || f.Code.Local != "E_OUTOFMEMORY" {
		t.Errorf("got %+v, want E_OUTOFMEMORY", f)
	}
	if n := h.subs.Count(); n != 0 {
		t.Errorf("%d subscriptions exist that no client knows of", n)
	}
	h.memory.limit = limit
	if resp := postSOAP(t, h, body); resp.StatusCode != http.StatusOK || h.subs.Count() != 1 {
		t.Errorf("status %d and %d subscriptions with memory to spare", resp.StatusCode, h.subs.Count())
	}
}

// TestRequestMemory_Room: a response of the size it promises does fit, and
// it does not leave much unused.
func TestRequestMemory_Room(t *testing.T) {
	for _, limit := range []int64{1, 10 << 10, 300 << 10, 1 << 20, 5 << 20} {
		for _, held := range []int64{0, 50 << 10, 128 << 10} {
			mem := &requestMemory{budget: &memoryBudget{limit: limit}}
			if err := mem.reserve(held); err != nil {
				continue
			}
			room := mem.roomForResponse()
			b := &responseBuffer{mem: mem}
			var err error
			for int64(b.Len()) < room && err == nil {
				_, err = b.Write(make([]byte, min(1000, room-int64(b.Len()))))
			}
			if err != nil {
				t.Errorf("limit %d, held %d: refused after %d of %d bytes: %v", limit, held, b.Len(), room, err)
			}
			if total := limit + requestAllowance - held; room < total/2-minBufferChunk || room < total-maxBufferChunk-minBufferChunk {
				t.Errorf("limit %d, held %d: room for %d of %d bytes", limit, held, room, total)
			}
		}
	}
	if room := (*requestMemory)(nil).roomForResponse(); room < 1<<60 {
		t.Errorf("no budget: room for %d bytes", room)
	}
}

// TestMemoryBudget_WriteIsRefusedBeforehand: a Write whose results could not
// be returned was carried out all the same, and the client was told that it
// would never learn which items had failed.
func TestMemoryBudget_WriteIsRefusedBeforehand(t *testing.T) {
	t.Parallel() // the budget is that of its own handler, nothing global
	const n = 900
	r := newTestReader()
	r.Set(backend.ItemRef{ItemName: "A"}, xmlda.NewString(strings.Repeat("v", 3000)))
	written := 0
	var during func()
	w := funcWriter(func(_ context.Context, items []backend.WriteRequestItem) (writeResults, error) {
		written += len(items)
		during()
		return slices.Repeat(writeResults{{ResultID: xmlda.ErrRange, DiagnosticInfo: strings.Repeat("d", 1000)}}, len(items)), nil
	})
	h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r, Writer: w}, Config{}, nil)
	body := opElement("Write", `ReturnValuesOnReply="true"`, `<Options ReturnItemName="true" ReturnDiagnosticInfo="true"/><ItemList>`+
		strings.Repeat(`<Items ItemName="A" ClientItemHandle="c">`+intValue+`</Items>`, n)+`</ItemList>`)
	limit, refused := h.memory.limit, 0
	for free := int64(0); free <= 4<<20; free += 64 << 10 {
		// Others hold all but free of the budget, and take the rest, too,
		// as soon as the items are being written.
		h.memory.take(limit - free)
		taken := limit - free
		during = func() {
			for step := int64(1 << 20); step > 0; step /= 2 {
				for h.memory.take(step) {
					taken += step
				}
			}
		}
		written = 0
		resp := postSOAP(t, h, body)
		if resp.StatusCode != http.StatusOK {
			refused++
			wantOverload(t, resp)
			if written != 0 {
				t.Fatalf("%d bytes free: refused after %d items were written", free, written)
			}
		} else if got := decodeResponse[wire.WriteResponse](t, resp); written != n || len(got.RItemList.Items) != n || got.RItemList.Items[n-1].ResultID != xmlda.ErrRange {
			t.Fatalf("%d bytes free: %d written, %d results", free, written, len(got.RItemList.Items))
		}
		h.memory.used.Add(-taken)
		if used := h.memory.used.Load(); used != 0 {
			t.Fatalf("%d bytes still counted with no request in flight", used)
		}
	}
	if refused < 3 || refused > 60 {
		t.Errorf("%d requests refused: want some with little memory, and none with enough", refused)
	}
}

// TestRequestMemory_Keep: what is kept stays when a first attempt at a
// response is given up, however much others want of the budget.
func TestRequestMemory_Keep(t *testing.T) {
	b := &memoryBudget{limit: 1000}
	mem := &requestMemory{budget: b}
	if err := mem.reserve(requestAllowance); err != nil {
		t.Fatal(err)
	}
	if err := mem.keep(400); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := mem.reserve(500); err != nil {
			t.Fatal(err)
		}
		mem.release(500)
		if used := b.used.Load(); used != 400 {
			t.Fatalf("%d bytes are taken from the budget, want the 400 kept", used)
		}
	}
	b.take(600)
	if err := mem.reserve(400); err != nil {
		t.Errorf("the memory kept is not there: %v", err)
	}
	mem.close()
	if used := b.used.Load(); used != 600 {
		t.Errorf("%d bytes are taken after the request, want the 600 of others", used)
	}
}

// TestRoomForItems_HoldsNothing: what is encoded to find out how much room
// there is must not take any of it, or more changes are left out than need be.
func TestRoomForItems_HoldsNothing(t *testing.T) {
	h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: newTestReader()}, Config{}, nil)
	mem := &requestMemory{budget: &memoryBudget{limit: 1 << 20}}
	w := &deadlineWriter{ResponseWriter: httptest.NewRecorder(), mem: mem}
	text := func(xmlda.ErrorCode) string { return strings.Repeat("t", 200<<10) }
	first, _ := h.roomForItems(w, soap.Version11, wire.SubscriptionPolledRefreshResponse{}, text)
	if again, _ := h.roomForItems(w, soap.Version11, wire.SubscriptionPolledRefreshResponse{}, text); mem.held != 0 || again != first || first < 500<<10 {
		t.Errorf("room for %d bytes, then for %d, with %d held", first, again, mem.held)
	}
}
