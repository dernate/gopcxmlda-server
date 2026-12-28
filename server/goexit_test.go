package server

import (
	"context"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

type exitingStatus struct{}

func (exitingStatus) GetStatus(context.Context) (backend.ServerStatus, error) {
	runtime.Goexit()
	return backend.ServerStatus{}, nil
}

type exitingBrowser struct{}

func (exitingBrowser) Browse(context.Context, backend.BrowseRequest) (backend.BrowseResult, error) {
	runtime.Goexit()
	return backend.BrowseResult{}, nil
}

type exitingProperties struct{}

func (exitingProperties) GetProperties(context.Context, []backend.PropertyRequest) ([]backend.Result[[]backend.Property], error) {
	runtime.Goexit()
	return nil, nil
}

// TestBackendGoexit: a backend that ends its goroutine, as testing.T.Fatal does
// in one written for a test, has not answered. A Browse must not look as if there
// were nothing to browse, nor GetStatus as if the server were running.
func TestBackendGoexit(t *testing.T) {
	for _, timeout := range []time.Duration{0, -1} {
		for _, status := range []string{"cached", "live"} {
			ttl := time.Hour
			if status == "live" {
				ttl = -1
			}
			healthy, _, _ := newRWBackend(t)
			healthy.Browser, healthy.Properties = exitingBrowser{}, exitingProperties{}
			healthy.Reader = funcReader(func(context.Context, []backend.ReadRequestItem) (readResults, error) {
				runtime.Goexit()
				return nil, nil
			})
			healthy.Writer = funcWriter(func(context.Context, []backend.WriteRequestItem) (writeResults, error) {
				runtime.Goexit()
				return nil, nil
			})
			noStatus := healthy
			noStatus.Status = exitingStatus{}
			items := `<ItemList><Items ItemName="A"/></ItemList>`
			for op, tc := range map[string]struct {
				be   backend.Backend
				body string
				text string
			}{
				"GetStatus":     {be: noStatus, body: getStatusRequestBody("c")},
				"state":         {be: noStatus, body: opElement("SubscriptionCancel", `ServerSubHandle="x"`, "")},
				"Browse":        {be: healthy, body: opElement("Browse", "", "")},
				"GetProperties": {be: healthy, body: opElement("GetProperties", "", `<ItemIDs ItemName="A"/>`)},
				"Read":          {be: healthy, body: opElement("Read", "", items)},
				"Subscribe":     {be: healthy, body: opElement("Subscribe", "", items)},
				"Write":         {be: healthy, body: writeBody("false", "", writeItem("A", intValue)), text: writeOutcomeUnknown},
			} {
				h := newTestHandler(t, tc.be, Config{BackendTimeout: timeout, StatusCacheTTL: ttl}, clock.Real{})
				log := &recordingLogger{}
				h.log = log
				f := decodeFault(t, postSOAP(t, h, tc.body))
				if f == nil || f.Code.Local != xmlda.ErrFail.Local || !strings.Contains(f.Text, tc.text) {
					t.Errorf("%s, timeout %v, %s status: fault %+v, want E_FAIL", op, timeout, status, f)
				}
				if !strings.Contains(strings.Join(log.Lines(), "\n"), "Goexit") {
					t.Errorf("%s, timeout %v, %s status: the log does not say why: %q", op, timeout, status, log.Lines())
				}
			}
		}
	}
}
