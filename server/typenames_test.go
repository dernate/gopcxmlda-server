package server

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// TestSubscribe_LongTypeNamespace: without MaxIdentifierLength, a request can
// name one long namespace for each of its items. Going through it once for each
// of 20,000 took 14 seconds. What it takes here is compared with a request that
// declares the namespace and does not use it.
func TestSubscribe_LongTypeNamespace(t *testing.T) {
	const items = 4000
	h := newTestHandler(t, amplifyingBackend(), Config{MaxIdentifierLength: -1, MaxItemsPerRequest: -1, MaxItemsPerSubscription: -1, MaxTotalSubscribedItems: -1}, nil)
	took := func(onList, onItem string) time.Duration {
		var b strings.Builder
		fmt.Fprintf(&b, `<ItemList xmlns:v="urn:%s"%s>`, strings.Repeat("x", 3<<20), onList)
		for i := range items {
			fmt.Fprintf(&b, `<Items ItemName="i%d"%s/>`, i, onItem)
		}
		b.WriteString(`</ItemList>`)
		body := opElement("Subscribe", `ReturnValuesOnReply="false"`, b.String())
		best := time.Hour
		for range 3 {
			start := time.Now()
			resp := postSOAP(t, h, body)
			best = min(best, time.Since(start))
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status %d", resp.StatusCode)
			}
		}
		return best
	}
	none, once, each := took("", ""), took(` ReqType="v:T"`, ""), took("", ` ReqType="v:T"`)
	t.Logf("no type: %v, given once: %v, with each item: %v", none, once, each)
	if most := 3*none + 200*time.Millisecond; once > most || each > most {
		t.Errorf("a type for %d items took %v, or %v if given with each, without it %v", items, once, each, none)
	}
}
