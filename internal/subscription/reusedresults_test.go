package subscription

import (
	"context"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// reusingReader has one list of results, and writes into it again as soon as
// the server makes another call.
type reusingReader struct {
	*fakeReader
	results []backend.Result[backend.ItemSample]
}

func (r *reusingReader) Read(ctx context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	var err error
	r.results, err = r.fakeReader.Read(ctx, items)
	return r.results, err
}

func (r *reusingReader) ReviseSamplingRates(_ context.Context, reqs []backend.RateRequest) ([]time.Duration, error) {
	for i := range r.results {
		r.results[i] = backend.Result[backend.ItemSample]{ResultID: xmlda.ErrFail}
	}
	return make([]time.Duration, len(reqs)), nil
}

// TestCreate_KeepsNoResultsOfTheBackend: between the read of a Subscribe and the
// use of what it returned, the backend is asked for sampling rates and ranges,
// which can take long. A backend must not change what it has returned, but if it
// does so in a later call, no value of another moment may become an item's first.
func TestCreate_KeepsNoResultsOfTheBackend(t *testing.T) {
	r := &reusingReader{fakeReader: newFakeReader()}
	ref := backend.ItemRef{ItemName: "a"}
	r.Set(ref, xmlda.NewInt32(1))
	m := newTestManager(r, clocktest.New(testEpoch), Config{ReapInterval: time.Hour})
	defer shutdownManager(t, m)
	res, err := m.Create(context.Background(), CreateRequest{Items: []CreateItemRequest{{Ref: ref}}, ReturnValuesOnReply: true})
	if err != nil {
		t.Fatal(err)
	}
	if got := res.Items[0]; !got.ResultID.IsZero() || !got.Sample.Value.Equal(xmlda.NewInt32(1)) {
		t.Errorf("got %+v, want the value that was read", got)
	}
}
