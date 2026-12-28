package backendtest

import (
	"context"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// qualified is a dev whose item "w" takes a quality and a timestamp. It is a
// correct backend if how is "".
type qualified struct {
	*dev
	how string
}

func (q qualified) Write(ctx context.Context, items []backend.WriteRequestItem) ([]backend.Result[backend.WriteOutcome], error) {
	out := make([]backend.Result[backend.WriteOutcome], len(items))
	for i, it := range items {
		if it.Ref.ItemName != "w" || it.Quality == nil && it.Timestamp == nil {
			one, err := q.dev.Write(ctx, items[i:i+1])
			if err != nil {
				return nil, err
			}
			out[i] = one[0]
			continue
		}
		if q.how == "refuses a timestamp alone" && it.Quality == nil ||
			q.how == "refuses a quality alone" && it.Timestamp == nil ||
			q.how == "refuses the two together" && it.Quality != nil && it.Timestamp != nil {
			out[i].ResultID = xmlda.ErrNotSupported
			continue
		}
		v, err := it.Value.ConvertTo(xmlda.TypeDouble)
		if err != nil {
			out[i].ResultID = xmlda.ErrBadType
			continue
		}
		quality, ts := xmlda.NewGoodQuality(), time.Now()
		if it.Quality != nil {
			quality = *it.Quality
		}
		if it.Timestamp != nil {
			ts = *it.Timestamp
		}
		keep := !quality.IsGood()
		switch {
		case !keep:
		case q.how == "stores the placeholder":
			keep = false
		case q.how == "clamps the placeholder and stores it":
			v, keep, out[i].Value.Clamped = xmlda.NewFloat64(7), false, true
		case q.how == "drops a quality that is not good":
			quality = xmlda.NewGoodQuality()
		}
		apply := func() {
			q.mu.Lock()
			defer q.mu.Unlock()
			if !keep {
				q.v = v
			}
			q.q, q.ts = quality, ts
		}
		if q.apply > 0 {
			time.AfterFunc(q.apply, apply)
		} else {
			apply()
		}
	}
	return out, nil
}

func qualifiedFixture(how string, change func(*dev)) Fixture {
	d := newDev()
	if change != nil {
		change(d)
	}
	f := d.fix(xmlda.NewFloat64(2.5), false)
	f.Backend.Writer = qualified{d, how}
	return f
}

// TestSuite_QualifiersOfAWrite: §3.4.1, p.52.
func TestSuite_QualifiersOfAWrite(t *testing.T) {
	shortWaits(t)
	for name, change := range map[string]func(*dev){
		"at once": nil,
		// The value is the one to be written already, so the placeholder has
		// to be another one.
		"the item has the value to be written": func(d *dev) { d.v = xmlda.NewFloat64(2.5) },
		"applies writes late":                  func(d *dev) { d.apply = 60 * time.Millisecond },
	} {
		accepts(t, name, func() Fixture { return qualifiedFixture("", change) })
		if !runSuite(t, func() Fixture { return qualifiedFixture("stores the placeholder", change) }) {
			t.Errorf("%s: the suite accepted a backend that stores the value of a write whose quality is not good", name)
		}
	}
	for _, how := range []string{
		"clamps the placeholder and stores it",
		"drops a quality that is not good",
		"refuses a timestamp alone",
		"refuses a quality alone",
		"refuses the two together",
	} {
		if !runSuite(t, func() Fixture { return qualifiedFixture(how, nil) }) {
			t.Errorf("the suite accepted a backend that %s", how)
		}
	}
}
