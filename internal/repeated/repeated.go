// Package repeated keeps a condition that many items share, or that comes
// back with every request, from flooding the log.
package repeated

import (
	"sync"
	"time"
)

// LogInterval is how long after an entry about one kind of event the next
// one about it is written, if it still occurs.
const LogInterval = time.Hour

// Events counts events that would otherwise flood the log, by kind.
// The kinds must come from a fixed set, as they are never forgotten.
type Events struct {
	mu    sync.Mutex
	kinds map[string]*event
}

type event struct {
	logged time.Time
	count  int // since then
}

// Add counts one event of kind. due reports whether to log it, that is,
// whether it is the first, or at least LogInterval after the last one that
// was. since is then the number of events after that one, this one included.
func (r *Events) Add(kind string, now time.Time) (since int, due bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	e, known := r.kinds[kind]
	if !known {
		if r.kinds == nil {
			r.kinds = map[string]*event{}
		}
		e = &event{}
		r.kinds[kind] = e
	}
	e.count++
	if known && now.Sub(e.logged) < LogInterval {
		return 0, false
	}
	since = e.count
	e.logged, e.count = now, 0
	return since, true
}
