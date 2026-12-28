package server

import (
	"context"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/internal/wire"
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
				sub := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, opElement("Subscribe", fmt.Sprintf(`ReturnValuesOnReply="%v"`, returned),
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
		sub := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, opElement("Subscribe",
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
			handle := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, opElement("Subscribe", `ReturnValuesOnReply="false"`, list+`</ItemList>`))).ServerSubHandle

			// take returns what one refresh has, as "item letter".
			take := func() []string {
				t.Helper()
				raw := readBody(t, postSOAP(t, h, refreshBody("false", handle)))
				if len(raw) > limit || strings.Contains(raw, "Fault") {
					t.Fatalf("a reply of %d bytes: %.300s", len(raw), raw)
				}
				got := decodeResponseFrom[wire.SubscriptionPolledRefreshResponse](t, raw)
				if got.DataBufferOverflow || len(got.Errors) != 0 {
					t.Errorf("nothing is lost, but DataBufferOverflow is %v and Errors %+v", got.DataBufferOverflow, got.Errors)
				}
				var out []string
				for _, l := range got.RItemList {
					if len(l.Items) == 0 {
						t.Error("an empty item list")
					}
					for _, iv := range l.Items {
						s, err := iv.Value.StringValue()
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
			// What waits comes before a change of an item the client already has,
			// which has no room until the last reply, and a lost one is repeated.
			set("i0", "b", 1000)
			set("i9", "b", 1000)
			clk.Advance(time.Second)
			postLossy(h, refreshBody("false", handle, "gone"), "while writing", func() {})
			got := first
			for n := 0; ; n++ {
				next := take()
				if n == 0 && strings.Join(next, ",") != "i3 a,i4 a,i5 a" {
					t.Errorf("the second refresh has %v, want the next three initial values", next)
				}
				got = append(got, next...)
				if len(next) == 0 {
					break
				}
				if n > items {
					t.Fatalf("no end: %v", got)
				}
			}
			want := "i0 a,i1 a,i2 a,i3 a,i4 a,i5 a,i6 a,i7 a,i8 a,i0 b,i9 b"
			if buffering {
				want = "i0 a,i1 a,i2 a,i3 a,i4 a,i5 a,i6 a,i7 a,i8 a,i0 b,i9 a,i9 b"
			}
			if s := strings.Join(got, ","); s != want {
				t.Errorf("got  %s\nwant %s", s, want)
			}
		})
	}
}

// TestHandlePolledRefresh_InitialValuesAreNotStarved: changes of the other items
// that fill every reply do not keep a value waiting that the client has not had
// yet. What waits comes first the next time, so with n items it is there after n
// refreshes at the latest, and what had to give way for it is not lost either.
func TestHandlePolledRefresh_InitialValuesAreNotStarved(t *testing.T) {
	const items, refreshes = 6, 100
	clk, r := clocktest.New(testEpoch), newTestReader()
	change := func(v int) {
		for i := range items {
			if i < items-1 || v == 0 { // the last one never changes
				r.Set(backend.ItemRef{ItemName: fmt.Sprint(i)}, xmlda.NewString(fmt.Sprintf("%0900d", v)))
			}
		}
	}
	var list strings.Builder
	for i := range items {
		fmt.Fprintf(&list, `<Items ItemName="%d" ClientItemHandle="%d"/>`, i, i)
	}
	change(0)
	h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r},
		Config{ReapInterval: time.Hour, DefaultSamplingRate: time.Second, MaxResponseBytes: 5000}, clk)
	handle := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, opElement("Subscribe", `ReturnValuesOnReply="false"`,
		`<ItemList>`+list.String()+`</ItemList>`))).ServerSubHandle
	seen := map[string][]int{} // the refreshes with the item
	for n := range refreshes {
		raw := readBody(t, postSOAP(t, h, refreshBody("false", handle)))
		got := decodeResponseFrom[wire.SubscriptionPolledRefreshResponse](t, raw)
		if len(got.RItemList) != 1 || got.DataBufferOverflow {
			t.Fatalf("refresh %d: %s", n, raw)
		}
		for _, it := range got.RItemList[0].Items {
			seen[it.ClientItemHandle] = append(seen[it.ClientItemHandle], n)
		}
		change(n + 1)
		clk.Advance(time.Second)
	}
	for i := range items {
		last := -1
		for _, n := range append(seen[fmt.Sprint(i)], refreshes) {
			if (i < items-1 || last < 0) && n-last > items {
				t.Errorf("item %d waited from refresh %d to %d, want at most %d", i, last, n, items)
			}
			last = n
		}
	}
	if n := len(seen[fmt.Sprint(items-1)]); n != 1 {
		t.Errorf("the item that never changes was sent %d times", n)
	}
}

// TestHandlePolledRefresh_InitialValueThatNeverFits: one that is too large on
// its own does not keep the others and their changes from the client, and is a
// fault only when it is all there is, or the client would never learn of it. A
// change of that size is a fault at once, and the other items of the subscription
// get nothing either, those of another one do. Both are over with the next value
// of the item, buffered or not, and of all others nothing is lost by then.
func TestHandlePolledRefresh_InitialValueThatNeverFits(t *testing.T) {
	for _, returned := range []string{"false", "true"} { // "true": huge becomes so by a change
		for _, buffering := range []string{"false", "true"} {
			t.Run("ReturnValuesOnReply="+returned+"/EnableBuffering="+buffering, func(t *testing.T) {
				clk, r := clocktest.New(testEpoch), newTestReader()
				set := func(name, value string) {
					r.Set(backend.ItemRef{ItemName: name}, xmlda.NewString(value))
				}
				huge := strings.Repeat("h", 9000)
				set("small", "a")
				set("huge", huge)
				if returned == "true" {
					set("huge", "h")
				}
				h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r},
					Config{ReapInterval: time.Hour, DefaultSamplingRate: time.Second, MaxResponseBytes: 5000}, clk)
				subscribe := func(items string) string {
					return decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, opElement("Subscribe", `ReturnValuesOnReply="`+returned+`"`,
						`<ItemList EnableBuffering="`+buffering+`">`+items+`</ItemList>`))).ServerSubHandle
				}
				handle := subscribe(`<Items ItemName="huge"/><Items ItemName="small"/>`)
				other := subscribe(`<Items ItemName="small"/>`)
				set("huge", huge)
				for n, small := range []string{"b", "c", "d", ""} {
					if small != "" {
						set("small", small)
					}
					clk.Advance(time.Second)
					if returned == "false" && small != "" {
						want := small
						if n == 0 && buffering == "true" {
							want = "ab"
						}
						if s := texts(t, decodeResponse[wire.SubscriptionPolledRefreshResponse](t, postSOAP(t, h, refreshBody("false", handle)))); s != want {
							t.Errorf("next to the huge value: got %q, want %q", s, want)
						}
						continue
					}
					if f := decodeFault(t, postSOAP(t, h, refreshBody("false", handle))); f == nil || f.Code.Local != "E_OUTOFMEMORY" {
						t.Errorf("with the huge value: %+v, want E_OUTOFMEMORY", f)
					}
				}
				if s := texts(t, decodeResponse[wire.SubscriptionPolledRefreshResponse](t, postSOAP(t, h, refreshBody("false", other)))); !strings.HasSuffix(s, "d") {
					t.Errorf("the other subscription got %q", s)
				}
				set("huge", "i")
				clk.Advance(time.Second)
				want := map[string]string{"false/false": "i", "false/true": "!i", "true/false": "id",
					"true/true": "!ibcd"}[returned+"/"+buffering] // "!": the item says that a change is missing
				got := decodeResponse[wire.SubscriptionPolledRefreshResponse](t, postSOAP(t, h, refreshBody("false", handle)))
				if s := texts(t, got); s != want {
					t.Errorf("got %q, want %q", s, want)
				}
				if got.DataBufferOverflow != (buffering == "true") {
					t.Errorf("DataBufferOverflow is %v", got.DataBufferOverflow)
				}
			})
		}
	}
}

// TestHandlePolledRefresh_OversizeEntryDoesNotBlock: a buffered value that is too
// large for any reply goes as soon as its item has another one. It stayed the
// oldest, which goes first of an item that waits, and so the first in line, until
// its buffer overflowed; if the item did not change that often, for ever.
func TestHandlePolledRefresh_OversizeEntryDoesNotBlock(t *testing.T) {
	const items, refreshes = 6, 200
	for name, tc := range map[string]struct {
		oversize, last int // the steps at which item 2 is too large, and all change for the last time
	}{
		"as the first value":       {0, 0},
		"as a change, in the line": {20, 20},
	} {
		t.Run(name, func(t *testing.T) {
			clk, r := clocktest.New(testEpoch), newTestReader()
			change := func(step int) {
				for i := range items {
					size := 900
					if i == 2 && step == tc.oversize {
						size = 9000
					}
					if step <= tc.last || i == 2 && step == tc.oversize+1 {
						r.Set(backend.ItemRef{ItemName: fmt.Sprint(i)}, xmlda.NewString(fmt.Sprintf("%0*d", size, step)))
					}
				}
			}
			var list strings.Builder
			for i := range items {
				fmt.Fprintf(&list, `<Items ItemName="%d" ClientItemHandle="%d"/>`, i, i)
			}
			change(0)
			h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r},
				Config{ReapInterval: time.Hour, DefaultSamplingRate: time.Second, MaxResponseBytes: 5000}, clk)
			handle := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, opElement("Subscribe", `ReturnValuesOnReply="false"`,
				`<ItemList EnableBuffering="true">`+list.String()+`</ItemList>`))).ServerSubHandle
			faults, overflows := 0, 0
			var marked, got, want [items][]int
			for step := range refreshes {
				resp := postSOAP(t, h, refreshBody("false", handle))
				raw := readBody(t, resp)
				if strings.Contains(raw, "E_OUTOFMEMORY") {
					faults++
				} else {
					res := decodeResponseFrom[wire.SubscriptionPolledRefreshResponse](t, raw)
					marks := 0
					for _, l := range res.RItemList {
						for _, it := range l.Items {
							i, _ := strconv.Atoi(it.ClientItemHandle)
							s, _ := it.Value.StringValue()
							v, _ := strconv.Atoi(s)
							got[i] = append(got[i], v)
							if it.ResultID == xmlda.SuccessDataQueueOverflow {
								marked[i] = append(marked[i], v)
								marks++
							}
						}
					}
					if res.DataBufferOverflow != (marks > 0) {
						t.Errorf("refresh %d: DataBufferOverflow is %v, but %d items say so", step, res.DataBufferOverflow, marks)
					}
					if res.DataBufferOverflow {
						overflows++
					}
				}
				change(step + 1)
				clk.Advance(time.Second)
			}
			if faults > 0 || overflows != 1 {
				t.Errorf("%d faults, want none; an overflow in %d replies, want 1", faults, overflows)
			}
			for i := range items {
				for v := range tc.last + 1 {
					if i != 2 || v != tc.oversize {
						want[i] = append(want[i], v)
					}
				}
			}
			want[2] = append(want[2], tc.oversize+1)
			if !reflect.DeepEqual(got, want) {
				t.Errorf("got  %v\nwant %v", got, want)
			}
			if want := [items][]int{2: {tc.oversize + 1}}; !reflect.DeepEqual(marked, want) {
				t.Errorf("S_DATAQUEUEOVERFLOW at %v, want %v", marked, want)
			}
		})
	}
}
