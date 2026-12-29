package plantbackend

import (
	"context"
	"errors"
	"testing"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestBrowse_FiltersAreNotSupported: this backend has neither of the two
// filters, and a filter it cannot use is E_INVALIDFILTER
// (backend.BrowseRequest), not one that is left out.
func TestBrowse_FiltersAreNotSupported(t *testing.T) {
	b := New()
	defer b.Close()
	for name, req := range map[string]backend.BrowseRequest{
		"ElementNameFilter": {ElementNameFilter: "a*"},
		"VendorFilter":      {VendorFilter: "x"},
	} {
		_, err := b.Browse(context.Background(), req)
		var be *backend.Error
		if !errors.As(err, &be) || be.Code != xmlda.ErrInvalidFilter {
			t.Errorf("Browse with %s: %v, want E_INVALIDFILTER", name, err)
		}
	}
}
