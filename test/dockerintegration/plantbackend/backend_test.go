package plantbackend

import (
	"testing"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/backend/backendtest"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestBackend_Conformance: what the foreign clients are tested against keeps
// the contract itself.
func TestBackend_Conformance(t *testing.T) {
	backendtest.Run(t, func(t *testing.T) backendtest.Fixture {
		be := New()
		return backendtest.Fixture{
			Backend:      backend.Backend{Status: be, Reader: be, Writer: be, Browser: be, Properties: be},
			ReadableItem: backend.ItemRef{ItemName: "Plant/BuildingA/Line1/Motor1/Speed"},
			UnknownItem:  backend.ItemRef{ItemName: "Plant/NoSuchItem"},
			WritableItem: backend.ItemRef{ItemName: "Plant/BuildingB/Tank1/Valve"},
			WriteValue:   xmlda.NewBool(true),
			Cleanup:      be.Close,
		}
	})
}
