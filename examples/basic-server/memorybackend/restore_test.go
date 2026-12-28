package memorybackend

import (
	"context"
	"testing"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/backend/backendtest"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestConformance_LeavesTheItemAsItWas: the suite writes to the item of
// Fixture.WritableItem, and puts back its value, its quality and its time.
func TestConformance_LeavesTheItemAsItWas(t *testing.T) {
	be := New()
	t.Cleanup(be.Close)
	item := backend.ItemRef{ItemName: "Demo/Switch"}
	read := func() backend.ItemSample {
		got, err := be.Read(context.Background(), []backend.ReadRequestItem{{Ref: item}})
		if err != nil {
			t.Fatal(err)
		}
		return got[0].Value
	}
	before := read()
	t.Run("suite", func(t *testing.T) {
		backendtest.Run(t, func(*testing.T) backendtest.Fixture {
			return backendtest.Fixture{
				Backend:      backend.Backend{Status: be, Reader: be, Writer: be, Browser: be, Properties: be},
				ReadableItem: backend.ItemRef{ItemName: "Demo/Temperature"},
				UnknownItem:  backend.ItemRef{ItemName: "Demo/NoSuchItem"},
				WritableItem: item,
				WriteValue:   xmlda.NewBool(true),
			}
		})
	})
	now := read()
	if !now.Value.Equal(before.Value) || now.Quality.QualityField() != before.Quality.QualityField() || !now.Timestamp.Equal(before.Timestamp) {
		t.Errorf("after the suite the item is %v, %q of %v; it was %v, %q of %v", now.Value, now.Quality.QualityField(),
			now.Timestamp, before.Value, before.Quality.QualityField(), before.Timestamp)
	}
}
