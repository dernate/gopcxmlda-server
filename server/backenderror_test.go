package server

import (
	"context"
	"io"
	"testing"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// faultingBackend returns err from the calls that are named.
type faultingBackend struct {
	*testStatus
	*testReader
	err                               error
	status, read, write, browse, prop bool
}

func (b faultingBackend) GetStatus(ctx context.Context) (backend.ServerStatus, error) {
	if b.status {
		return backend.ServerStatus{}, b.err
	}
	return b.testStatus.GetStatus(ctx)
}

func (b faultingBackend) Read(ctx context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	if b.read {
		return nil, b.err
	}
	return b.testReader.Read(ctx, items)
}

func (b faultingBackend) Write(context.Context, []backend.WriteRequestItem) ([]backend.Result[backend.WriteOutcome], error) {
	return nil, b.err
}

func (b faultingBackend) Browse(context.Context, backend.BrowseRequest) (backend.BrowseResult, error) {
	return backend.BrowseResult{}, b.err
}

func (b faultingBackend) GetProperties(context.Context, []backend.PropertyRequest) ([]backend.Result[[]backend.Property], error) {
	return nil, b.err
}

// TestBackendError_EveryCall: the code of a backend.Error is what the client
// gets, from whichever call, also where the specification's table of the
// operation does not name it (GetStatus: E_FAIL and E_OUTOFMEMORY only). The
// documentation of backend.Error says which codes fit. A failure of GetStatus
// answers any operation, as the server asks for the state first.
func TestBackendError_EveryCall(t *testing.T) {
	for _, code := range []xmlda.ErrorCode{xmlda.ErrServerState, xmlda.ErrTimedOut} {
		for _, tc := range []struct {
			name, request string
			fails         func(*faultingBackend)
		}{
			{"GetStatus", getStatusRequestBody("h"), func(b *faultingBackend) { b.status = true }},
			{"Read, failing GetStatus", readRequestBody([]string{"a"}), func(b *faultingBackend) { b.status = true }},
			{"Read", readRequestBody([]string{"a"}), func(b *faultingBackend) { b.read = true }},
			{"Write", writeRequestBody("a", "int", "1", false), func(*faultingBackend) {}},
			{"Subscribe", subscribeRequestBody("a", "c", true), func(b *faultingBackend) { b.read = true }},
			{"Browse", browseRequestBody(), func(*faultingBackend) {}},
			{"GetProperties", getPropertiesRequestBody("a"), func(*faultingBackend) {}},
		} {
			t.Run(code.Local+"/"+tc.name, func(t *testing.T) {
				b := faultingBackend{testStatus: newTestStatus(), testReader: newTestReader(), err: &backend.Error{Code: code}}
				tc.fails(&b)
				h := newTestHandler(t, backend.Backend{Status: b, Reader: b, Writer: b, Browser: b, Properties: b}, Config{}, clock.Real{})
				resp := postSOAP(t, h, tc.request)
				f := decodeFault(t, resp)
				if f == nil {
					body, _ := io.ReadAll(resp.Body)
					t.Fatalf("no fault: %s", body)
				}
				if f.Code.Local != code.Local || f.Code.Space != code.Space {
					t.Errorf("got %+v, want %v", f.Code, code)
				}
			})
		}
	}
}
