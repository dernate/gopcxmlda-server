package main

import (
	"context"
	"sync"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// boiler is a backend with items that a client can write.
type boiler struct {
	start time.Time
	mu    sync.Mutex
	items map[string]backend.ItemSample
}

func newBoiler() (*boiler, error) {
	interval, err := xmlda.NewDuration("PT8H")
	if err != nil {
		return nil, err
	}
	now := time.Now()
	return &boiler{start: now, items: map[string]backend.ItemSample{
		"Setpoint": {Value: xmlda.NewFloat64(60), Quality: xmlda.NewGoodQuality(), Timestamp: now},
		"Interval": {Value: interval, Quality: xmlda.NewGoodQuality(), Timestamp: now},
		"Curve": {Value: xmlda.NewArrayValue(xmlda.NewFloat64Array([]float64{20, 45, 70})),
			Quality: xmlda.NewQuality(xmlda.QualityUncertain, xmlda.LimitNone, 0), Timestamp: now},
	}}, nil
}

func (b *boiler) GetStatus(context.Context) (backend.ServerStatus, error) {
	return backend.ServerStatus{State: xmlda.ServerStateRunning, StartTime: b.start, SupportedLocaleIDs: []string{"en"}}, nil
}

func (b *boiler) Read(_ context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]backend.Result[backend.ItemSample], len(items))
	for i, it := range items {
		sample, ok := b.items[it.Ref.ItemName]
		if !ok {
			out[i].ResultID = xmlda.ErrUnknownItemName
			continue
		}
		out[i].Value = sample
	}
	return out, nil
}

// Write takes values of the type that the item has, or that can be converted to
// it. A Setpoint is at most 90.
func (b *boiler) Write(_ context.Context, items []backend.WriteRequestItem) ([]backend.Result[backend.WriteOutcome], error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]backend.Result[backend.WriteOutcome], len(items))
	for i, it := range items {
		sample, ok := b.items[it.Ref.ItemName]
		if !ok {
			out[i].ResultID = xmlda.ErrUnknownItemName
			continue
		}
		if it.Quality != nil || it.Timestamp != nil {
			out[i].ResultID = xmlda.ErrNotSupported
			continue
		}
		v := it.Value
		if v.TypeName() != sample.Value.TypeName() {
			var err error
			if v, err = v.ConvertTo(sample.Value.Type()); err != nil {
				out[i].ResultID = xmlda.ErrBadType
				continue
			}
		}
		if f, err := v.Float64(); err == nil && f > 90 {
			v = xmlda.NewFloat64(90)
			out[i].Value = backend.WriteOutcome{Clamped: true, Value: &v}
		}
		b.items[it.Ref.ItemName] = backend.ItemSample{Value: v, Quality: xmlda.NewGoodQuality(), Timestamp: time.Now()}
	}
	return out, nil
}
