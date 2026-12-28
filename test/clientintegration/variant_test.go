package clientintegration

import (
	"context"
	"sync"
	"testing"
	"time"

	gopcxmlda "github.com/dernate/gopcxmlda"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/examples/basic-server/memorybackend"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// variantBackend is a memorybackend.Backend whose Demo/Message takes a value of
// any type, for the tests that write one of each and read it back. The example
// itself keeps every item's type.
type variantBackend struct {
	*memorybackend.Backend

	mu      sync.Mutex
	written *backend.ItemSample
}

var variant = backend.ItemRef{ItemName: "Demo/Message"}

func (b *variantBackend) Read(ctx context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	out, err := b.Backend.Read(ctx, items)
	b.mu.Lock()
	defer b.mu.Unlock()
	for i, it := range items {
		if it.Ref == variant && b.written != nil && err == nil {
			out[i] = backend.Result[backend.ItemSample]{Value: *b.written}
		}
	}
	return out, err
}

func (b *variantBackend) Write(ctx context.Context, items []backend.WriteRequestItem) ([]backend.Result[backend.WriteOutcome], error) {
	out := make([]backend.Result[backend.WriteOutcome], len(items))
	for i, it := range items {
		if it.Ref != variant {
			one, err := b.Backend.Write(ctx, items[i:i+1])
			if err != nil {
				return nil, err
			}
			out[i] = one[0]
			continue
		}
		b.mu.Lock()
		b.written = &backend.ItemSample{Value: it.Value, Quality: xmlda.NewGoodQuality(), Timestamp: time.Now()}
		b.mu.Unlock()
	}
	return out, nil
}

// newVariantServer is newTestServer with a variantBackend.
func newVariantServer(t *testing.T) (*gopcxmlda.Server, *variantBackend) {
	t.Helper()
	mem := memorybackend.New()
	be := &variantBackend{Backend: mem}
	return serve(t, backend.Backend{Status: be, Reader: be, Writer: be, Browser: be, Properties: be}, mem.Close), be
}
