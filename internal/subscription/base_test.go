package subscription

import (
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestItem_BaseAndKeys: itemState.base is what precedes the pending changes, by
// which a late event that comes before the first of them is judged, also where
// the changes before it have gone for a limit, a failed delivery or a part of a
// reply; and no key is later than the floor's successors allow.
func TestItem_BaseAndKeys(t *testing.T) {
	entry := func(v, sec int) update {
		s := at(float64(v), sec)
		return update{sample: s, haveSample: true, at: s.Timestamp}
	}
	value := func(u update) float64 {
		v, _ := u.sample.Value.Float64()
		return v
	}
	item := func(pending ...update) *itemState {
		return &itemState{enableBuffering: true, haveLast: true, last: at(9, 9), cached: at(9, 9),
			lastResultID: xmlda.ErrorCode{}, buffer: pending, base: entry(0, 0)}
	}
	m := newTestManager(newFakeReader(), clocktest.New(testEpoch), Config{ReapInterval: time.Hour, MaxBufferedSamplesPerItem: 2})
	defer shutdownManager(t, m)

	t.Run("the first value, owed, does not fit", func(t *testing.T) {
		it := item(entry(2, 5))
		it.floor = testEpoch.Add(10 * time.Second)
		it.oweFirst(entry(1, 1), 1, 1, m.budget, m.metrics)
		if got := value(it.base); got != 1 || !it.overflowed {
			t.Errorf("base %v, overflow %v; want the value that has gone, 1", got, it.overflowed)
		}
	})
	t.Run("the first value, owed after the time has been set back", func(t *testing.T) {
		it := item()
		it.floor = testEpoch.Add(3 * time.Second)
		it.oweFirst(entry(1, 100), 1, 2, m.budget, m.metrics)
		if want := it.floor; len(it.buffer) != 1 || !it.buffer[0].at.Equal(want) {
			t.Errorf("got %+v, want one entry ordered at %v", it.buffer, want)
		}
	})
	t.Run("a lost reply and more changes than fit", func(t *testing.T) {
		it := item(entry(4, 4), entry(5, 5))
		it.floor = testEpoch.Add(2 * time.Second)
		m.budget.add(2)
		m.settle(sendingItem{it: it, updates: []update{entry(1, 1), entry(2, 2)}, base: entry(0, 0)}, false)
		if got := value(it.base); got != 2 || len(it.buffer) != 2 || value(it.buffer[0]) != 4 {
			t.Errorf("base %v before %d entries, want 2, the last that has gone", got, len(it.buffer))
		}
	})
	t.Run("a part is left for the next reply", func(t *testing.T) {
		it := item()
		it.floor = testEpoch.Add(3 * time.Second)
		m.budget.add(3)
		m.settle(sendingItem{it: it, updates: []update{entry(1, 1), entry(2, 2), entry(3, 3)}, later: 1, base: entry(0, 0)}, true)
		if got := value(it.base); got != 2 || len(it.buffer) != 1 || value(it.buffer[0]) != 3 {
			t.Errorf("base %v before %d entries, want 2, the last that has been sent", got, len(it.buffer))
		}
	})
}
