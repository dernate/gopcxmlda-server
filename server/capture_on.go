//go:build gopcxmlda_capture

package server

import (
	"net/http"

	"github.com/dernate/gopcxmlda-server/internal/capture"
)

// responseCapture records every response of a Handler for the validation
// against the specification's schema; see internal/schemacheck, which runs
// the tests with this build tag. It holds the test that made the Handler.
type responseCapture struct{ madeBy string }

func newResponseCapture() responseCapture { return responseCapture{madeBy: capture.Origin()} }

func (c responseCapture) of(w http.ResponseWriter, r *http.Request) (http.ResponseWriter, func()) {
	return capture.Response(c.madeBy, w, r)
}
