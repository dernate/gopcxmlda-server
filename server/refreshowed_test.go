package server

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// owedServer has items whose values are 64 KiB of text each, "0.<n>000...", and
// become the number n/1000 for a client that asks for xsd:double. The limit for
// what is read of values without being sent is 200 KB, so 4 of them in a reply.
type owedServer struct {
	t      *testing.T
	h      *Handler
	clk    *clocktest.Fake
	reader *testReader
	handle string
	items  int
}

func newOwedServer(t *testing.T, items int, attrs string) *owedServer {
	t.Helper()
	s := &owedServer{t: t, clk: clocktest.New(testEpoch), reader: newTestReader(), items: items}
	s.h = newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: s.reader},
		Config{MaxResponseBytes: 200_000, MaxBufferedSamplesPerItem: 5, ReapInterval: 24 * time.Hour}, s.clk)
	s.set(100)
	var list strings.Builder
	for i := range items {
		fmt.Fprintf(&list, `<Items ItemName="I%d" ClientItemHandle="%d"/>`, i, i)
	}
	sub := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, s.h, opElement("Subscribe", `ReturnValuesOnReply="false"`,
		`<ItemList ReqType="xsd:double" RequestedSamplingRate="1000" `+attrs+`>`+list.String()+`</ItemList>`)))
	s.handle = sub.ServerSubHandle
	return s
}

// set gives item i the value (from+i)/1000.
func (s *owedServer) set(from int) {
	for i := range s.items {
		s.reader.Set(backend.ItemRef{ItemName: fmt.Sprint("I", i)}, xmlda.NewString(fmt.Sprintf("0.%03d", from+i)+strings.Repeat("0", 64<<10)))
	}
}

// poll lets the server sample the items once.
func (s *owedServer) poll() { s.clk.Advance(time.Second) }

// refresh returns the values of each item in the reply, or its result code.
func (s *owedServer) refresh(all string) (map[string][]string, *wire.SubscriptionPolledRefreshResponse) {
	s.t.Helper()
	resp := decodeResponse[wire.SubscriptionPolledRefreshResponse](s.t, postSOAP(s.t, s.h, refreshBody(all, s.handle)))
	out := map[string][]string{}
	for _, l := range resp.RItemList {
		for _, iv := range l.Items {
			text := iv.ResultID.Local
			if iv.Value != nil {
				f, err := iv.Value.Float64()
				if err != nil {
					s.t.Fatal(err)
				}
				text = fmt.Sprintf("%s%.0f", strings.TrimPrefix(text, "S_DATAQUEUE"), 1000*f)
			}
			out[iv.ClientItemHandle] = append(out[iv.ClientItemHandle], text)
		}
	}
	return out, resp
}

// TestRefresh_ValueNotLookedAtStaysOwed: once the values of a refresh take too
// much work, the rest got E_OUTOFMEMORY, and the next refresh had nothing to say
// about them. They have to come with it instead.
func TestRefresh_ValueNotLookedAtStaysOwed(t *testing.T) {
	s := newOwedServer(t, 10, "")
	got := map[string]int{}
	for i := range 3 {
		values, resp := s.refresh("false")
		if resp.DataBufferOverflow {
			t.Errorf("refresh %d: DataBufferOverflow, but nothing is lost", i)
		}
		for handle, v := range values {
			if len(v) != 1 || strings.HasPrefix(v[0], "E_") {
				t.Errorf("refresh %d: item %s has %q, want a value or to be left out", i, handle, v)
			}
			got[handle]++
		}
	}
	if len(got) != 10 {
		t.Errorf("%d of 10 items have delivered their value: %v", len(got), got)
	}
	if values, _ := s.refresh("false"); len(values) != 0 {
		t.Errorf("then %v, want nothing", values)
	}
}

// TestRefresh_OwedValuesGoFirst: items that change all the time must not keep
// those behind them from ever being looked at.
func TestRefresh_OwedValuesGoFirst(t *testing.T) {
	s := newOwedServer(t, 10, "")
	got := map[string]int{}
	for i := range 9 {
		s.set(100 + 10*i)
		s.poll()
		values, _ := s.refresh("false")
		for handle := range values {
			got[handle]++
		}
	}
	for i := range 10 {
		if n := got[fmt.Sprint(i)]; n < 3 {
			t.Errorf("item %d had %d of 9 refreshes, want at least 3: %v", i, n, got)
		}
	}
}

// TestRefresh_OwedChangesKeepTheirOrder: of an item with several changes, those
// that were looked at are delivered and the others follow.
func TestRefresh_OwedChangesKeepTheirOrder(t *testing.T) {
	s := newOwedServer(t, 2, `EnableBuffering="true"`)
	for i := 1; i < 5; i++ {
		s.set(100 + 10*i)
		s.poll()
	}
	got := map[string][]string{}
	for range 4 {
		values, resp := s.refresh("false")
		if resp.DataBufferOverflow {
			t.Error("DataBufferOverflow, but nothing is lost")
		}
		for handle, v := range values {
			got[handle] = append(got[handle], v...)
		}
	}
	for i := range 2 {
		want := fmt.Sprint([]int{100 + i, 110 + i, 120 + i, 130 + i, 140 + i})
		if g := fmt.Sprint(got[fmt.Sprint(i)]); g != want {
			t.Errorf("item %d delivered %s, want %s", i, g, want)
		}
	}
}

// TestRefresh_OwedOverflowIsReportedOnce: with the reply that has the first
// change after those that are lost.
func TestRefresh_OwedOverflowIsReportedOnce(t *testing.T) {
	s := newOwedServer(t, 6, `EnableBuffering="true"`)
	for range 5 {
		s.set(200)
		s.poll()
		s.set(100)
		s.poll()
	}
	marks, flags := map[string]int{}, 0
	for range 20 {
		values, resp := s.refresh("false")
		if len(values) == 0 {
			break
		}
		if resp.DataBufferOverflow {
			flags++
		}
		marked := 0
		for handle, v := range values {
			for _, text := range v {
				if strings.HasPrefix(text, "OVERFLOW") {
					marks[handle]++
					marked++
				}
			}
		}
		if resp.DataBufferOverflow != (marked > 0) {
			t.Errorf("DataBufferOverflow is %v, but %d items say that they have lost something", resp.DataBufferOverflow, marked)
		}
	}
	for i := range 6 {
		if n := marks[fmt.Sprint(i)]; n != 1 {
			t.Errorf("item %d reported the overflow %d times", i, n)
		}
	}
	if flags == 0 {
		t.Error("no reply had DataBufferOverflow")
	}
}

// TestRefresh_AllItemsWithoutAValue: a refresh with ReturnAllItems has to have
// every item. One that was not looked at says so, and its value comes with the
// next refresh, also if it has not changed.
func TestRefresh_AllItemsWithoutAValue(t *testing.T) {
	for _, buffering := range []string{"", `EnableBuffering="true"`} {
		s := newOwedServer(t, 10, buffering)
		for range 4 { // until the client has all values
			s.refresh("false")
		}
		for _, changed := range []bool{false, true} {
			if changed {
				s.set(300)
				s.poll()
			}
			got := map[string]string{}
			values, resp := s.refresh("true")
			if len(values) != 10 {
				t.Fatalf("%d items, want all 10", len(values))
			}
			missing := 0
			for handle, v := range values {
				if last := v[len(v)-1]; last == "E_OUTOFMEMORY" {
					missing++
				} else {
					got[handle] = last
				}
			}
			if missing == 0 || len(got) == 0 || len(resp.Errors) != 1 {
				t.Fatalf("%d items without a value, Errors %v", missing, resp.Errors)
			}
			for range 3 {
				values, _ := s.refresh("false")
				for handle, v := range values {
					if _, ok := got[handle]; ok || strings.HasPrefix(v[len(v)-1], "E_") {
						t.Errorf("item %s: %v, but it has delivered %q", handle, v, got[handle])
					}
					got[handle] = v[len(v)-1]
				}
			}
			if len(got) != 10 {
				t.Errorf("changed %v, %s: only %d items have delivered a value", changed, buffering, len(got))
			}
		}
	}
}
