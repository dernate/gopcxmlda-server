package subscription

import (
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/telemetry"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// The order of the values of an item: "values for any specific item must be
// ordered by time for that item" (§2.5.4, p.18). A polled item gets its
// values from reads made one after the other, and the last one is the latest.
// Pushed events can come in any order, so the server puts them in that of
// their timestamps. Three times per item say how:
//
//   - itemState.newest is the latest timestamp of a value known from
//     Subscribe's read, a read or an event. A failure does not move it: an E_
//     entry has no timestamp on the wire.
//   - itemState.floor is the latest one handed out to the client, or that of
//     Subscribe's read. Nothing older can be delivered any more.
//   - itemState.late is that of the last event that came with one before
//     newest, until an event in order or a read that counts follows.
//
// The pending changes are in the order of their update.at.

// timeOf returns when sample was taken, or unknown if it does not say: a
// Timestamp of the year 1 or earlier is not sent (package server). The result
// has no monotonic reading, so that it orders as the client sees it.
func timeOf(sample backend.ItemSample, unknown time.Time) time.Time {
	if ts := sample.Timestamp; ts.UTC().Year() > 1 {
		return ts.Round(0)
	}
	return unknown
}

// current returns the item's present state as an entry. it.mu must be held.
func (it *itemState) current() update {
	u := update{resultID: it.lastResultID, diagnosticInfo: it.lastDiagnosticInfo, at: it.newest}
	if !isFailure(it.lastResultID) {
		u.haveSample, u.sample = true, it.cached
	}
	return u
}

// recorded returns the last change recorded, which is what the client has if
// nothing is pending. it.mu must be held.
func (it *itemState) recorded() update {
	return update{resultID: it.lastResultID, haveSample: it.haveLast && !isFailure(it.lastResultID),
		sample: it.last, at: it.newest}
}

// isChange reports whether next is a change after prev, by the rules of apply.
func (c comparisons) isChange(prev, next update, band float64) bool {
	switch {
	case next.resultID != prev.resultID:
		return true
	case isFailure(next.resultID):
		return false
	}
	return !prev.haveSample || c.sampleChanged(prev.sample, next.sample, band)
}

// readStart is what was known of an item when a read of it began.
type readStart struct {
	events, lates uint64
	late          time.Time
}

// arrival is what became of a pushed event.
type arrival struct {
	changed bool // there is something new for the client
	// late says that the event is older than a value known of the item, so
	// that the item is to be read again; dropped, that it is older than floor,
	// which the client does not get to hear of.
	late, dropped bool
	floor         time.Time
}

// arrive records a pushed event: a sample or, if resultID is a failure, a
// condition.
//
// An event that is not older than any value known is recorded like the outcome
// of a read, and so is one without a timestamp, which takes its place after
// everything known. A later one is put in its place in time, if nothing newer
// than it has been handed out. A sample or condition that it brings is history
// then, except for this: a sample that arrives while the item has an E_
// condition says that the condition is over, however old it is.
func (it *itemState) arrive(sample backend.ItemSample, resultID xmlda.ErrorCode, diagnosticInfo string, maxBuffer int, budget *sampleBudget, metrics telemetry.Metrics, cmp comparisons) (a arrival) {
	it.mu.Lock()
	defer it.mu.Unlock()
	if it.released {
		return a
	}
	fails := isFailure(resultID)
	at := timeOf(sample, it.newest)
	if !at.Before(it.newest) {
		if !fails {
			it.newest = at
		}
		it.late = time.Time{}
		it.events++
		a.changed = it.apply(sample, resultID, diagnosticInfo, maxBuffer, budget, metrics, cmp)
		return a
	}

	it.lates++
	a.late, it.late = true, at // the last late event, not the latest one
	// present is the item's state once the event has been taken into account.
	recovers := !fails && isFailure(it.lastResultID)
	present := it.current()
	if recovers {
		present = update{sample: it.cached, haveSample: true, resultID: resultID, diagnosticInfo: diagnosticInfo, at: it.newest}
	}
	inserted := false
	if at.Before(it.floor) {
		a.dropped, a.floor = true, it.floor
	} else {
		u := update{resultID: resultID, diagnosticInfo: diagnosticInfo, at: at}
		if !fails {
			u.sample, u.haveSample = sample, true
		}
		inserted = it.insert(u, present, maxBuffer, budget, metrics, cmp)
	}
	a.changed = inserted
	if recovers && !inserted {
		a.changed = it.apply(it.cached, resultID, diagnosticInfo, maxBuffer, budget, metrics, cmp)
	}
	return a
}

// insert puts u, a late event that is not older than the floor, in its place
// in time among the pending changes, behind those of the same time. The
// changes after it that are none compared with it go, and present, the item's
// present state, follows if it is a change after what is then the last one.
//
// u is left out if it is no change after the one before it, and, of an item
// without EnableBuffering, if a newer change is pending. insert reports
// whether it has put it in. it.mu must be held.
func (it *itemState) insert(u, present update, maxBuffer int, budget *sampleBudget, metrics telemetry.Metrics, cmp comparisons) bool {
	i := len(it.buffer)
	for i > 0 && it.buffer[i-1].at.After(u.at) {
		i--
	}
	if !it.enableBuffering && i < len(it.buffer) {
		return false
	}
	var before update // the state before u
	switch {
	case i > 0:
		before = it.buffer[i-1]
	case len(it.buffer) > 0:
		before = it.base
	default:
		before = it.recorded()
	}
	if !cmp.isChange(before, u, it.band) {
		return false
	}

	next := append(it.buffer[:i:i], u)
	rest := it.buffer[i:]
	for len(rest) > 0 && !cmp.isChange(u, rest[0], it.band) {
		rest = rest[1:]
	}
	next = append(next, rest...)
	if cmp.isChange(next[len(next)-1], present, it.band) {
		next = append(next, present)
	}
	it.lastResultID, it.lastDiagnosticInfo = present.resultID, present.diagnosticInfo

	if it.enableBuffering {
		if len(it.buffer) == 0 {
			it.base = before
		}
		it.store(next, maxBuffer, budget, metrics)
	} else {
		it.buffer = []update{next[len(next)-1]}
	}
	if last := it.buffer[len(it.buffer)-1]; last.haveSample {
		it.last, it.haveLast = last.sample, true
	}
	return true
}

// reread records the outcome of reading a watched item once more. changed says
// that there is something new for the client.
//
// A read that is older than a value known of the item says nothing new, unless
// an event had come late when it began: then the clock of the events, or one of
// them, may be what is wrong. So it counts if, at its beginning (it.began), the
// item had had a late event since its last event in order, and the read is not
// older than that one. The item's times then go back to that of the read, so
// that it does not stay silent until its clock has caught up; setBack is the
// time they went back from. Events that come late while the read is under way
// do not count against it: an item that changes faster than a read answers
// would never be read, else. They are left for the next read to follow up.
//
// An event in order since the read began says more than the read.
//
// Critical conditions are left out, and so are items that have one: reporting
// them is the watch's business, and nothing would take back one it does not
// know about.
func (it *itemState) reread(res backend.Result[backend.ItemSample], maxBuffer int, budget *sampleBudget, metrics telemetry.Metrics, cmp comparisons) (changed bool, setBack time.Time) {
	it.mu.Lock()
	defer it.mu.Unlock()
	if it.released || it.events != it.began.events || isFailure(it.lastResultID) || isFailure(res.ResultID) {
		return false, setBack
	}
	if at := timeOf(res.Value, it.newest); at.Before(it.newest) {
		if it.began.late.IsZero() || at.Before(it.began.late) {
			return false, setBack // it.late stays: a later read may count
		}
		setBack = it.newest
		it.setBack(at)
	}
	if it.lates == it.began.lates {
		it.late = time.Time{}
	}
	return it.apply(res.Value, res.ResultID, res.DiagnosticInfo, maxBuffer, budget, metrics, cmp), setBack
}

// setBack makes at, which is before newest, the item's newest time and floor,
// and moves the pending changes that are ordered by a later time to it. They
// keep their timestamps. it.mu must be held.
func (it *itemState) setBack(at time.Time) {
	it.newest, it.floor = at, at
	it.base.notAfter(at)
	for i := range it.buffer {
		it.buffer[i].notAfter(at)
	}
}

// notAfter orders u no later than t.
func (u *update) notAfter(t time.Time) {
	if u.at.After(t) {
		u.at = t
	}
}

// unverified reports whether the item has had a late event that no read and no
// event has followed up yet, so that the client may not have its present value.
func (it *itemState) unverified() bool {
	it.mu.Lock()
	defer it.mu.Unlock()
	return !it.released && !it.late.IsZero() && !isFailure(it.lastResultID)
}
