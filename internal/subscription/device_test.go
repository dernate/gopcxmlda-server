package subscription

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// countingDevice is a device whose items count their changes, with one clock for
// its Read and its events, watched. It is for tests in a synctest bubble.
type countingDevice struct {
	mu  sync.Mutex
	ch  chan backend.ChangeEvent
	val map[string]float64
	// offset is that of the device's clock, latency the time a Read takes; its
	// values are those at its beginning.
	offset, latency time.Duration
	// failRead is the number of the Read that fails.
	reads, failRead int
	// readAt is when each item was asked for.
	readAt map[string][]time.Time
}

func newCountingDevice() *countingDevice {
	return &countingDevice{ch: make(chan backend.ChangeEvent), val: map[string]float64{},
		readAt: map[string][]time.Time{}}
}

func (d *countingDevice) sample(v float64, at time.Time) backend.ItemSample {
	return backend.ItemSample{Value: xmlda.NewFloat64(v), Quality: xmlda.NewGoodQuality(), Timestamp: at}
}

func (d *countingDevice) now() time.Time {
	d.mu.Lock()
	defer d.mu.Unlock()
	return time.Now().Add(d.offset)
}

func (d *countingDevice) Read(_ context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	d.mu.Lock()
	d.reads++
	latency, fail := d.latency, d.reads == d.failRead
	out := make([]backend.Result[backend.ItemSample], len(items))
	for i, it := range items {
		out[i].Value = d.sample(d.val[it.Ref.ItemName], time.Now().Add(d.offset))
		d.readAt[it.Ref.ItemName] = append(d.readAt[it.Ref.ItemName], time.Now())
	}
	d.mu.Unlock()
	time.Sleep(latency)
	if fail {
		return nil, errors.New("one failure")
	}
	return out, nil
}

func (d *countingDevice) WatchItems(context.Context, []backend.WatchRequest) (<-chan backend.ChangeEvent, error) {
	return d.ch, nil
}

func (d *countingDevice) readCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.reads
}

// readsOf returns when an item has been asked for.
func (d *countingDevice) readsOf(name string) []time.Time {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.readAt[name])
}

// set gives an item a new value and returns it as the event says it.
func (d *countingDevice) set(name string, v float64) backend.ItemSample {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.val[name] = v
	return d.sample(v, time.Now().Add(d.offset))
}

func (d *countingDevice) send(name string, sample backend.ItemSample) {
	d.ch <- backend.ChangeEvent{Ref: backend.ItemRef{ItemName: name}, Sample: sample}
}

// watchingClient is a subscription to items of a device, with buffering and a sampling
// rate of 1 s, and what its refreshes have brought.
type watchingClient struct {
	t *testing.T
	m *Manager
	h Handle
	// got are the values of each item, in the order of delivery.
	got map[string][]float64
}

func newWatchingClient(t *testing.T, d *countingDevice, items ...string) *watchingClient {
	t.Helper()
	m := NewManager(backend.Backend{Reader: d}, bubbleClock{}, nil, nil, Config{ReapInterval: 100 * time.Hour})
	var reqs []CreateItemRequest
	for _, name := range items {
		reqs = append(reqs, CreateItemRequest{Ref: backend.ItemRef{ItemName: name}, ClientItemHandle: name,
			RequestedSamplingRate: time.Second, EnableBuffering: true})
	}
	res, err := m.Create(context.Background(), CreateRequest{Items: reqs, ReturnValuesOnReply: true})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	return &watchingClient{t: t, m: m, h: res.Handle, got: map[string][]float64{}}
}

func (c *watchingClient) refresh() {
	c.t.Helper()
	res, err := c.m.PolledRefresh(context.Background(), RefreshRequest{Handles: []Handle{c.h}})
	if err != nil {
		c.t.Fatalf("PolledRefresh: %v", err)
	}
	for _, sub := range res.Subscriptions {
		for _, it := range sub.Items {
			if !it.HaveSample {
				continue
			}
			v, err := it.Sample.Value.Float64()
			if err != nil {
				c.t.Fatal(err)
			}
			c.got[it.Ref.ItemName] = append(c.got[it.Ref.ItemName], v)
		}
	}
}

// last returns the latest value of an item that has come, or -1.
func (c *watchingClient) last(name string) float64 {
	if v := c.got[name]; len(v) > 0 {
		return v[len(v)-1]
	}
	return -1
}

// delivered returns how many different values above 0 of an item have come.
func (c *watchingClient) delivered(name string) int {
	v := slices.DeleteFunc(slices.Clone(c.got[name]), func(v float64) bool { return v <= 0 })
	slices.Sort(v)
	return len(slices.Compact(v))
}

// action is something that happens at a time after the run's beginning.
type action struct {
	at time.Duration
	do func()
}

// run does the actions in the order of their times, those of one time in the
// given order. It is for use in a synctest bubble, whose clock it moves.
func run(actions []action) {
	slices.SortStableFunc(actions, func(a, b action) int { return int(a.at - b.at) })
	start := time.Now()
	for _, a := range actions {
		time.Sleep(time.Until(start.Add(a.at)))
		a.do()
	}
}
