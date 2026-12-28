package server

import (
	"context"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// The schema requires ReturnValuesOnReply of Write (p.51) and Subscribe (p.56),
// and p.21 names "missing required attributes" as what a SOAP fault "would
// occur" for. That a request without it is answered all the same, as if it were
// false, deviates from that by a decision of this library's owner; these tests
// pin the deviation.

func TestWrite_WithoutReturnValuesOnReply(t *testing.T) {
	be, _, r := newRWBackend(t)
	r.Set(backend.ItemRef{ItemName: "A"}, xmlda.NewInt32(0))
	h := newTestHandler(t, be, Config{}, nil)
	got := decodeResponse[wire.WriteResponse](t, postSOAP(t, h, opElement("Write", "",
		`<ItemList>`+writeItem("A", intValue)+`</ItemList>`)))
	if len(got.RItemList.Items) != 1 || !got.RItemList.Items[0].ResultID.IsZero() || got.RItemList.Items[0].Value != nil {
		t.Errorf("got %+v, want one item, written, without its value", got.RItemList.Items)
	}
	read, err := r.Read(context.Background(), []backend.ReadRequestItem{{Ref: backend.ItemRef{ItemName: "A"}}})
	if err != nil || !read[0].Value.Value.Equal(xmlda.NewInt32(1)) {
		t.Errorf("the item was not written: %+v, %v", read, err)
	}
}

func TestSubscribe_WithoutReturnValuesOnReply(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newTestReader()
		r.Set(backend.ItemRef{ItemName: "A"}, xmlda.NewInt32(1))
		h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r},
			Config{ReapInterval: time.Hour}, bubbleClock{})
		defer h.BeginShutdown()
		sub := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, opElement("Subscribe", "",
			`<ItemList><Items ItemName="A" ClientItemHandle="h"/></ItemList>`)))
		if sub.ServerSubHandle == "" {
			t.Fatalf("no subscription: %+v", sub)
		}
		for _, it := range sub.RItemList.Items {
			if it.ItemValue.Value != nil {
				t.Errorf("the reply has the value %+v", it.ItemValue)
			}
		}
		// The client has not been given the value, so the first refresh does.
		_, got := refresh(t, h, sub.ServerSubHandle, false)
		if len(got.RItemList) != 1 || len(got.RItemList[0].Items) != 1 || got.RItemList[0].Items[0].Value == nil {
			t.Errorf("first refresh %+v, want the value", got.RItemList)
		}
	})
}

// TestItemWithoutItemName_ReachesTheBackend: §3.1.4 (p.30) calls ItemName a
// "Required attribute", the schema beside it has it optional. An item without
// one is not refused with a fault, as p.21 would have it for a missing required
// attribute: by a decision of this library's owner the backend gets an empty
// name, and the ItemPath as given, and says what that is.
func TestItemWithoutItemName_ReachesTheBackend(t *testing.T) {
	const item = `<Items ItemPath="P" ClientItemHandle="h"/>`
	for name, body := range map[string]string{
		"Read":      opElement("Read", "", `<ItemList>`+item+`</ItemList>`),
		"Write":     opElement("Write", "", `<ItemList><Items ItemPath="P" ClientItemHandle="h">`+intValue+`</Items></ItemList>`),
		"Subscribe": opElement("Subscribe", "", `<ItemList>`+item+`</ItemList>`),
	} {
		t.Run(name, func(t *testing.T) {
			var mu sync.Mutex
			var asked []backend.ItemRef
			note := func(ref backend.ItemRef) {
				mu.Lock()
				defer mu.Unlock()
				asked = append(asked, ref)
			}
			be := backend.Backend{
				Status: newTestStatus(),
				Reader: funcReader(func(_ context.Context, items []backend.ReadRequestItem) (readResults, error) {
					out := make(readResults, len(items))
					for i, it := range items {
						note(it.Ref)
						out[i].Value = goodSample(xmlda.NewInt32(1))
					}
					return out, nil
				}),
				Writer: funcWriter(func(_ context.Context, items []backend.WriteRequestItem) (writeResults, error) {
					for _, it := range items {
						note(it.Ref)
					}
					return make(writeResults, len(items)), nil
				}),
			}
			h := newTestHandler(t, be, Config{ReapInterval: time.Hour}, nil)
			defer h.BeginShutdown()
			resp := readBody(t, postSOAP(t, h, body))
			mu.Lock()
			defer mu.Unlock()
			if want := (backend.ItemRef{ItemPath: "P"}); !slices.Contains(asked, want) {
				t.Errorf("the backend was asked for %+v, want %+v\n%s", asked, want, resp)
			}
		})
	}
}
