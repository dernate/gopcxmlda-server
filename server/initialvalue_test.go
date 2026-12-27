package server

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestHandlePolledRefresh_FirstOneHasTheInitialValues: with
// ReturnValuesOnReply="false" "the server must not deliver any item values in
// the SubscribeResponse" (§3.5.1, p.57). A client that subscribed like that
// never heard of an item whose value does not change. Its first refresh has
// all of them, once.
func TestHandlePolledRefresh_FirstOneHasTheInitialValues(t *testing.T) {
	vendor := vendorCode("S_SIMULATED")
	for _, returned := range []bool{false, true} {
		for _, buffering := range []bool{false, true} {
			t.Run(fmt.Sprintf("returned=%v buffering=%v", returned, buffering), func(t *testing.T) {
				clk, r := clocktest.New(testEpoch), newTestReader()
				r.Set(backend.ItemRef{ItemName: "still"}, xmlda.NewInt32(1))
				r.Set(backend.ItemRef{ItemName: "moving"}, xmlda.NewInt32(10))
				be := backend.Backend{Status: newTestStatus(), Reader: codedReader{r, "still", vendor}}
				h := newTestHandler(t, be, Config{ReapInterval: time.Hour, DefaultSamplingRate: time.Second}, clk)
				sub := decodeResponse[xmlda.SubscribeResponse](t, postSOAP(t, h, opElement("Subscribe", fmt.Sprintf(`ReturnValuesOnReply="%v"`, returned),
					fmt.Sprintf(`<ItemList EnableBuffering="%v"><Items ItemName="still" ClientItemHandle="still"/><Items ItemName="moving" ClientItemHandle="moving"/></ItemList>`, buffering))))
				r.Set(backend.ItemRef{ItemName: "moving"}, xmlda.NewInt32(11))
				clk.Advance(2 * time.Second)

				want := map[[2]bool]string{ // returned, buffering
					{false, false}: "still 1 S_SIMULATED; moving 11 ",
					{false, true}:  "still 1 S_SIMULATED; moving 10 ; moving 11 ",
					{true, false}:  "moving 11 ",
					{true, true}:   "moving 11 ",
				}[[2]bool{returned, buffering}]
				for n, want := range []string{want, ""} {
					_, got := refresh(t, h, sub.ServerSubHandle, false)
					var entries []string
					for _, l := range got.RItemList {
						for _, it := range l.Items {
							v, _ := it.Value.Int32()
							entries = append(entries, fmt.Sprintf("%s %d %s", it.ClientItemHandle, v, it.ResultID.Local))
						}
					}
					if s := strings.Join(entries, "; "); s != want {
						t.Errorf("refresh %d has %q, want %q", n+1, s, want)
					}
				}
			})
		}
	}
}

// TestHandleSubscribe_UnconvertibleInitialValue: a text "offline" for an item
// that the client wants as an int is no reason to reject the item, since the
// next one may be "42". But it is an error condition "detected by the server",
// so there is an item element for it (§3.5.2, p.60), whether values were asked
// for or not, and the first refresh repeats what the state of the item is.
func TestHandleSubscribe_UnconvertibleInitialValue(t *testing.T) {
	for _, returned := range []bool{false, true} {
		clk, r, ref := clocktest.New(testEpoch), newTestReader(), backend.ItemRef{ItemName: "A"}
		r.Set(ref, xmlda.NewString("offline"))
		h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r}, Config{ReapInterval: time.Hour, DefaultSamplingRate: time.Second}, clk)
		sub := decodeResponse[xmlda.SubscribeResponse](t, postSOAP(t, h, opElement("Subscribe",
			fmt.Sprintf(`ReturnValuesOnReply="%v"`, returned),
			`<ItemList><Items ItemName="A" ReqType="xsd:int"/></ItemList>`)))
		if items := sub.RItemList.Items; sub.ServerSubHandle == "" || len(items) != 1 || items[0].ItemValue.ResultID != xmlda.ErrBadType ||
			items[0].ItemValue.Value != nil || items[0].RevisedSamplingRate != 1000 || len(sub.Errors) != 1 {
			t.Errorf("returned=%v: handle %q, items %+v, errors %+v", returned, sub.ServerSubHandle, items, sub.Errors)
		}
		raw, _ := refresh(t, h, sub.ServerSubHandle, false)
		if got := strings.Contains(raw, "E_BADTYPE"); got == returned {
			t.Errorf("returned=%v: the first refresh reports E_BADTYPE: %v: %s", returned, got, raw)
		}
		r.Set(ref, xmlda.NewString("42"))
		clk.Advance(time.Second)
		if raw, _ := refresh(t, h, sub.ServerSubHandle, false); !strings.Contains(raw, `xsi:type="xsd:int">42<`) {
			t.Errorf("returned=%v: want 42 in %s", returned, raw)
		}
	}
}

// codedReader reports one item with a code.
type codedReader struct {
	*testReader
	item string
	code xmlda.ErrorCode
}

func (r codedReader) Read(ctx context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	out, err := r.testReader.Read(ctx, items)
	for i := range out {
		if items[i].Ref.ItemName == r.item {
			out[i].ResultID = r.code
		}
	}
	return out, err
}

// TestHandlePolledRefresh_InitialValuesInSeveralReplies: the initial values of
// a large subscription can be more than a reply may have, though no change ever
// is. Each refresh has as many as fit, until the client has every one, once.
// The refresh used to be refused, and each after it, so that no change arrived
// either.
func TestHandlePolledRefresh_InitialValuesInSeveralReplies(t *testing.T) {
	const items, limit = 10, 5000
	for _, buffering := range []bool{false, true} {
		t.Run(fmt.Sprintf("buffering=%v", buffering), func(t *testing.T) {
			clk, r := clocktest.New(testEpoch), newTestReader()
			set := func(name, letter string, n int) {
				r.Set(backend.ItemRef{ItemName: name}, xmlda.NewString(letter+strings.Repeat("v", n)))
			}
			list := fmt.Sprintf(`<ItemList EnableBuffering="%v">`, buffering)
			for i := range items {
				name := fmt.Sprint("i", i)
				set(name, "a", 1000)
				list += `<Items ItemName="` + name + `" ClientItemHandle="` + name + `"/>`
			}
			h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r},
				Config{ReapInterval: time.Hour, DefaultSamplingRate: time.Second, MaxResponseBytes: limit}, clk)
			handle := decodeResponse[xmlda.SubscribeResponse](t, postSOAP(t, h, opElement("Subscribe", `ReturnValuesOnReply="false"`, list+`</ItemList>`))).ServerSubHandle

			// take returns what one refresh has, as "item letter".
			take := func() []string {
				t.Helper()
				raw := readBody(t, postSOAP(t, h, refreshBody("false", handle)))
				if len(raw) > limit || strings.Contains(raw, "Fault") {
					t.Fatalf("a reply of %d bytes: %.300s", len(raw), raw)
				}
				got := decodeResponseFrom[xmlda.SubscriptionPolledRefreshResponse](t, raw)
				if got.DataBufferOverflow || len(got.Errors) != 0 {
					t.Errorf("nothing is lost, but DataBufferOverflow is %v and Errors %+v", got.DataBufferOverflow, got.Errors)
				}
				var out []string
				for _, l := range got.RItemList {
					if len(l.Items) == 0 {
						t.Error("an empty item list")
					}
					for _, iv := range l.Items {
						s, err := iv.Value.String()
						if err != nil {
							t.Fatal(err)
						}
						out = append(out, iv.ClientItemHandle+" "+s[:1])
					}
				}
				return out
			}
			first := take()
			if len(first) != 3 {
				t.Errorf("the first refresh has %v, want the three that fit", first)
			}
			// A change of an item the client already has comes at once, one of
			// another that it has not in its turn, and a lost reply is repeated.
			set("i0", "b", 1000)
			set("i9", "b", 1000)
			clk.Advance(time.Second)
			postLossy(h, refreshBody("false", handle, "gone"), "while writing", func() {})
			got := first
			for n := 0; ; n++ {
				next := take()
				if n == 0 && (len(next) != 3 || next[0] != "i0 b") {
					t.Errorf("the second refresh has %v, want the change and two initial values", next)
				}
				got = append(got, next...)
				if len(next) == 0 {
					break
				}
				if n > items {
					t.Fatalf("no end: %v", got)
				}
			}
			want := "i0 a,i1 a,i2 a,i0 b,i3 a,i4 a,i5 a,i6 a,i7 a,i8 a,i9 b"
			if buffering {
				want = "i0 a,i1 a,i2 a,i0 b,i3 a,i4 a,i5 a,i6 a,i7 a,i8 a,i9 a,i9 b"
			}
			if s := strings.Join(got, ","); s != want {
				t.Errorf("got  %s\nwant %s", s, want)
			}
		})
	}
}

// TestHandlePolledRefresh_InitialValueThatNeverFits: one that is too large on
// its own does not keep the others and their changes from the client, and is a
// fault only when it is all there is, or the client would never learn of it.
func TestHandlePolledRefresh_InitialValueThatNeverFits(t *testing.T) {
	clk, r := clocktest.New(testEpoch), newTestReader()
	r.Set(backend.ItemRef{ItemName: "huge"}, xmlda.NewString(strings.Repeat("h", 9000)))
	r.Set(backend.ItemRef{ItemName: "small"}, xmlda.NewString("a"))
	h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r},
		Config{ReapInterval: time.Hour, DefaultSamplingRate: time.Second, MaxResponseBytes: 5000}, clk)
	handle := decodeResponse[xmlda.SubscribeResponse](t, postSOAP(t, h, opElement("Subscribe", `ReturnValuesOnReply="false"`,
		`<ItemList><Items ItemName="huge"/><Items ItemName="small"/></ItemList>`))).ServerSubHandle
	for _, want := range []string{"a", "", "b", ""} {
		if want == "b" {
			r.Set(backend.ItemRef{ItemName: "small"}, xmlda.NewString("b"))
			clk.Advance(time.Second)
		}
		resp := postSOAP(t, h, refreshBody("false", handle))
		if want == "" {
			if f := decodeFault(t, resp); f == nil || f.Code.Local != "E_OUTOFMEMORY" {
				t.Errorf("with only the huge value left: %+v, want E_OUTOFMEMORY", f)
			}
		} else if s := texts(t, decodeResponse[xmlda.SubscriptionPolledRefreshResponse](t, resp)); s != want {
			t.Errorf("got %q, want %q", s, want)
		}
	}
}
