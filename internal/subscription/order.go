package subscription

import (
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
)

// The order of the values of an item: "values for any specific item must be
// ordered by time for that item" (§2.5.4, p.18).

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
