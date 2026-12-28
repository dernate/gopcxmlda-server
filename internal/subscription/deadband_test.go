package subscription

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// propertyFunc is a PropertyReader made of a function.
type propertyFunc func(context.Context, []backend.PropertyRequest) ([]backend.Result[[]backend.Property], error)

func (f propertyFunc) GetProperties(ctx context.Context, reqs []backend.PropertyRequest) ([]backend.Result[[]backend.Property], error) {
	return f(ctx, reqs)
}

// propertiesOf answers for one item.
func propertiesOf(props ...backend.Property) propertyFunc {
	return func(_ context.Context, reqs []backend.PropertyRequest) ([]backend.Result[[]backend.Property], error) {
		return []backend.Result[[]backend.Property]{{Value: props}}, nil
	}
}

func euLimits(low, high float64) propertyFunc {
	return propertiesOf(backend.Property{ID: xmlda.PropHighEU, Value: xmlda.NewFloat64(high)}, backend.Property{ID: xmlda.PropLowEU, Value: xmlda.NewFloat64(low)})
}

// TestDeadband_IsMeasuredAgainstTheRange: "DeadBand specifies the percentage of
// full engineering unit range of an item's value that must change prior to the
// value being of interest to the client" (§2.5.3, p.17). It used to be a
// percentage of the value the client had, so that at 300 K a change by 2 K was
// kept from a client who asked for 1 % of a range of 100 K, while the slightest
// one from 0 was not.
func TestDeadband_IsMeasuredAgainstTheRange(t *testing.T) {
	f64, array := xmlda.NewFloat64, func(v ...float64) xmlda.Value { return xmlda.NewArrayValue(xmlda.NewFloat64Array(v)) }
	standard := func(id xmlda.PropertyID, v xmlda.Value) backend.Property { return backend.Property{ID: id, Value: v} }
	for name, tc := range map[string]struct {
		properties backend.PropertyReader
		deadband   float64
		from, to   xmlda.Value
		want       bool
	}{
		"2 % of the range":          {euLimits(250, 350), 1, f64(300), f64(302), true},
		"exactly the deadband":      {euLimits(250, 350), 1, f64(300), f64(301), true},
		"half of it":                {euLimits(250, 350), 1, f64(300), f64(300.5), false},
		"downwards":                 {euLimits(250, 350), 1, f64(300), f64(298), true},
		"away from 0":               {euLimits(-50, 50), 1, f64(0), f64(0.5), false},
		"through 0":                 {euLimits(-50, 50), 10, f64(-6), f64(5), true},
		"integer":                   {euLimits(0, 1000), 5, xmlda.NewInt32(10), xmlda.NewInt32(59), false},
		"array, one element":        {euLimits(0, 100), 5, array(1, 2, 3), array(1, 2, 8), true},
		"array, none":               {euLimits(0, 100), 5, array(1, 2, 3), array(5, 6, 7), false},
		"no deadband":               {euLimits(0, 100), 0, f64(50), f64(50.001), true},
		"not a number":              {euLimits(0, 100), 100, xmlda.NewString("a"), xmlda.NewString("b"), true},
		"range by qualified name":   {propertiesOf(backend.Property{Namespace: xmlda.Namespace, Name: "highEU", Value: f64(100)}, backend.Property{Namespace: xmlda.Namespace, Name: "lowEU", Value: f64(0)}), 5, f64(50), f64(51), false},
		"no properties":             {nil, 50, f64(50), f64(50.001), true},
		"no range":                  {propertiesOf(), 50, f64(50), f64(50.001), true},
		"half a range":              {propertiesOf(standard(xmlda.PropHighEU, f64(100))), 50, f64(50), f64(50.001), true},
		"a vendor's highEU":         {propertiesOf(backend.Property{Namespace: "urn:v", Name: "highEU", Value: f64(100)}, standard(xmlda.PropLowEU, f64(0))), 50, f64(50), f64(50.001), true},
		"swapped limits":            {euLimits(100, 0), 50, f64(50), f64(50.001), true},
		"infinite range":            {euLimits(math.Inf(-1), 0), 50, f64(50), f64(50.001), true},
		"unknown range":             {euLimits(math.NaN(), 100), 50, f64(50), f64(50.001), true},
		"a limit that is no number": {propertiesOf(standard(xmlda.PropHighEU, xmlda.NewString("100")), standard(xmlda.PropLowEU, f64(0))), 50, f64(50), f64(50.001), true},
		"a limit without value":     {propertiesOf(backend.Property{ID: xmlda.PropHighEU}, standard(xmlda.PropLowEU, f64(0))), 50, f64(50), f64(50.001), true},
		"a limit that failed":       {propertiesOf(backend.Property{ID: xmlda.PropHighEU, Value: f64(100), ResultID: xmlda.ErrFail}, standard(xmlda.PropLowEU, f64(0))), 50, f64(50), f64(50.001), true},
		"properties fail": {propertyFunc(func(context.Context, []backend.PropertyRequest) ([]backend.Result[[]backend.Property], error) {
			return nil, errors.New("no")
		}), 50, f64(50), f64(50.001), true},
		"properties of too few items": {propertyFunc(func(context.Context, []backend.PropertyRequest) ([]backend.Result[[]backend.Property], error) {
			return nil, nil
		}), 50, f64(50), f64(50.001), true},
		"properties do not answer": {propertyFunc(func(ctx context.Context, _ []backend.PropertyRequest) ([]backend.Result[[]backend.Property], error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}), 50, f64(50), f64(50.001), true},
	} {
		t.Run(name, func(t *testing.T) {
			r, fake, ref := newFakeReader(), clocktest.New(testEpoch), backend.ItemRef{ItemName: "it"}
			r.Set(ref, tc.from)
			m := NewManager(backend.Backend{Reader: r, Properties: tc.properties}, fake, nil, nil, Config{ReapInterval: time.Hour, BackendTimeout: 50 * time.Millisecond})
			defer shutdownManager(t, m)
			h := subscribe(t, m, CreateItemRequest{Ref: ref, RequestedSamplingRate: time.Second, Deadband: tc.deadband})
			r.Set(ref, tc.to)
			fake.Advance(time.Second)
			res, err := m.PolledRefresh(context.Background(), RefreshRequest{Handles: []Handle{h}})
			if err != nil {
				t.Fatal(err)
			}
			if got := len(res.Subscriptions) == 1; got != tc.want {
				t.Errorf("the change is reported: %v, want %v", got, tc.want)
			}
		})
	}
}

// TestDeadband_AsksForRangesOnlyWhereNeeded: the extra call is for the items
// with a deadband that are going to be subscribed.
func TestDeadband_AsksForRangesOnlyWhereNeeded(t *testing.T) {
	r, fake := newFakeReader(), clocktest.New(testEpoch)
	var asked []string
	m := NewManager(backend.Backend{Reader: r, Properties: propertyFunc(func(ctx context.Context, reqs []backend.PropertyRequest) ([]backend.Result[[]backend.Property], error) {
		for _, req := range reqs {
			asked = append(asked, req.Ref.ItemName)
		}
		return euRange(100).GetProperties(ctx, reqs)
	})}, fake, nil, nil, Config{ReapInterval: time.Hour})
	defer shutdownManager(t, m)
	item := func(name string, deadband float64) CreateItemRequest {
		if name != "unknown" {
			r.Set(backend.ItemRef{ItemName: name}, xmlda.NewInt32(50))
		}
		return CreateItemRequest{Ref: backend.ItemRef{ItemName: name}, RequestedSamplingRate: time.Second, Deadband: deadband}
	}
	subscribe(t, m, item("a", 0), item("b", 0))
	if asked != nil {
		t.Errorf("asked for %v although there is no deadband", asked)
	}
	h := subscribe(t, m, item("a", 0), item("unknown", 5), item("b", 5), item("c", 20))
	if !slices.Equal(asked, []string{"b", "c"}) {
		t.Errorf("asked for %v, want b and c", asked)
	}
	// And each gets its own.
	for _, name := range []string{"a", "b", "c"} {
		r.Set(backend.ItemRef{ItemName: name}, xmlda.NewInt32(60))
	}
	fake.Advance(time.Second)
	res, err := m.PolledRefresh(context.Background(), RefreshRequest{Handles: []Handle{h}})
	if err != nil || len(res.Subscriptions) != 1 {
		t.Fatalf("%+v, %v", res, err)
	}
	var changed []string
	for _, it := range res.Subscriptions[0].Items {
		changed = append(changed, it.Ref.ItemName)
	}
	if !slices.Equal(changed, []string{"a", "b"}) {
		t.Errorf("changes of %v, want a and b", changed)
	}
}

// stuckRanges pushes, but never answers a question for a range.
type stuckRanges struct {
	*fakeReader
	asked   atomic.Int64
	release chan struct{}
}

func (r *stuckRanges) GetProperties(context.Context, []backend.PropertyRequest) ([]backend.Result[[]backend.Property], error) {
	r.asked.Add(1)
	<-r.release
	return nil, nil
}

func (r *stuckRanges) WatchItems(ctx context.Context, _ []backend.WatchRequest) (<-chan backend.ChangeEvent, error) {
	ch := make(chan backend.ChangeEvent)
	go func() { <-ctx.Done(); close(ch) }()
	return ch, nil
}

// TestDeadband_StuckRangeQueryCostsOnlyTheDeadband: a subscription can do
// without a range, but not without WatchItems, or it is polled for all its
// life. The question for the range used to take the whole time of the request,
// so that none was left for WatchItems, and to use up the limit on calls that
// the WatchItems of every other client shared with it.
func TestDeadband_StuckRangeQueryCostsOnlyTheDeadband(t *testing.T) {
	synctest.Test(t, testStuckRangeQuery)
}

func testStuckRangeQuery(t *testing.T) {
	r := &stuckRanges{fakeReader: newFakeReader(), release: make(chan struct{})}
	log := newLogCounter()
	m := NewManager(backend.Backend{Reader: r, Properties: r}, clocktest.New(testEpoch), log, nil, Config{ReapInterval: time.Hour, BackendTimeout: time.Hour})
	defer shutdownManager(t, m)
	defer close(r.release)

	// In two halves, because a limit of its own holds for the reads that are
	// running, which these are not to reach. The queries stay from one to the other.
	const clients = maxCreateCalls + 100
	create := func(ctx context.Context, name string, deadband float64) {
		ref := backend.ItemRef{ItemName: name}
		r.Set(ref, xmlda.NewInt32(1))
		res, err := m.Create(ctx, CreateRequest{Items: []CreateItemRequest{{Ref: ref, RequestedSamplingRate: time.Second, Deadband: deadband}}})
		if err != nil || res.Handle == "" {
			t.Errorf("%s: %+v, %v", name, res, err)
		}
	}
	var wg sync.WaitGroup
	for i := range clients {
		if i == clients/2 {
			wg.Wait()
		}
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
			defer cancel()
			create(ctx, fmt.Sprint("item", i), 1)
			if ctx.Err() != nil {
				t.Error("the query took all of the request's time")
			}
		})
	}
	wg.Wait()
	if n := log.count("ranges in time"); n != 1 {
		t.Errorf("%d log entries for %d queries without an answer, want 1", n, clients)
	}
	if running, _ := m.rangeGate.counts(); running != maxRangeCalls || r.asked.Load() != maxRangeCalls {
		t.Errorf("%d queries are stuck and %d were made, want %d", running, r.asked.Load(), maxRangeCalls)
	}

	start := time.Now()
	create(context.Background(), "no time limit", 1)
	if d := time.Since(start); d != 0 {
		t.Errorf("a Subscribe that cannot ask for the range any more took %v", d)
	}
	create(context.Background(), "healthy", 0)

	m.mu.RLock()
	defer m.mu.RUnlock()
	polled := 0
	for _, s := range m.subs {
		s.mu.Lock()
		if !s.pushed {
			polled++
		}
		s.mu.Unlock()
	}
	if polled != 0 || len(m.subs) != clients+2 {
		t.Errorf("%d of %d subscriptions are polled although the backend pushes", polled, len(m.subs))
	}
}

// TestDeadband_RangeQueryIsShort: what a Subscribe spends on a range that does
// not come is a quarter of what is left of its request's time, and 2 s at most.
func TestDeadband_RangeQueryIsShort(t *testing.T) {
	for _, tc := range []struct{ request, want time.Duration }{
		{4 * time.Second, time.Second},
		{time.Minute, 2 * time.Second},
		{0, 2 * time.Second}, // no limit
	} {
		synctest.Test(t, func(t *testing.T) {
			r := &stuckRanges{fakeReader: newFakeReader(), release: make(chan struct{})}
			m := NewManager(backend.Backend{Reader: r, Properties: r}, clocktest.New(testEpoch), nil, nil,
				Config{ReapInterval: time.Hour, BackendTimeout: time.Hour})
			defer shutdownManager(t, m)
			defer close(r.release)
			ref := backend.ItemRef{ItemName: "item"}
			r.Set(ref, xmlda.NewInt32(1))
			ctx := t.Context()
			if tc.request > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, tc.request)
				defer cancel()
			}
			start := time.Now()
			_, err := m.Create(ctx, CreateRequest{Items: []CreateItemRequest{{Ref: ref, RequestedSamplingRate: time.Second, Deadband: 1}}})
			if d := time.Since(start); err != nil || d != tc.want {
				t.Errorf("a request of %v took %v, want %v (%v)", tc.request, d, tc.want, err)
			}
		})
	}
}
