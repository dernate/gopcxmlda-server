package backendtest

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// anyItem is one item that takes a value of any type, in a backend that
// cannot say so: it has no PropertyReader.
type anyItem struct {
	mu    sync.Mutex
	value xmlda.Value
}

func (a *anyItem) GetStatus(context.Context) (backend.ServerStatus, error) {
	return backend.ServerStatus{State: xmlda.ServerStateRunning, StartTime: time.Unix(5, 0), SupportedLocaleIDs: []string{"en"}}, nil
}

func (a *anyItem) Read(_ context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]backend.Result[backend.ItemSample], len(items))
	for i := range items {
		out[i].Value = backend.ItemSample{Value: a.value, Quality: xmlda.NewGoodQuality(), Timestamp: time.Now()}
	}
	return out, nil
}

func (a *anyItem) Write(_ context.Context, items []backend.WriteRequestItem) ([]backend.Result[backend.WriteOutcome], error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]backend.Result[backend.WriteOutcome], len(items))
	for i, it := range items {
		if it.Quality != nil || it.Timestamp != nil {
			out[i].ResultID = xmlda.ErrNotSupported
			continue
		}
		a.value = it.Value
	}
	return out, nil
}

// TestSuite_AcceptsAnItemOfAnyTypeWithoutProperties: that it takes any type
// cannot be told from the outside then.
func TestSuite_AcceptsAnItemOfAnyTypeWithoutProperties(t *testing.T) {
	shortWaits(t)
	if runSuite(t, func() Fixture {
		a := &anyItem{value: xmlda.NewString("a")}
		ref := backend.ItemRef{ItemName: "it"}
		return Fixture{Backend: backend.Backend{Status: a, Reader: a, Writer: a},
			ReadableItem: ref, WritableItem: ref, WriteValue: xmlda.NewString("b")}
	}) {
		t.Error("the suite failed for a conforming backend")
	}
}
