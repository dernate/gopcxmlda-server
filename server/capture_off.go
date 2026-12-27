//go:build !gopcxmlda_capture

package server

import "net/http"

// responseCapture does nothing in an ordinary build; see capture_on.go.
type responseCapture struct{}

func newResponseCapture() responseCapture { return responseCapture{} }

func (responseCapture) of(w http.ResponseWriter, _ *http.Request) (http.ResponseWriter, func()) {
	return w, func() {}
}
