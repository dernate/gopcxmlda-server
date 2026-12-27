package subscription

import (
	"container/heap"
	"slices"

	"github.com/dernate/gopcxmlda-server/xmlda"
)

// Reduce makes r smaller for a reply that has no room for all of it: the
// entries it keeps take at most room, as measured by size, or are the last
// one of each item, which is never left out. It reports false, leaving r as
// it is, if there is nothing to leave out, or if nothing would be left. It is
// for use by the function passed to PolledRefreshFunc only.
//
// This is what the specification provides for changes that cannot all be
// kept "due to resource limitations" (§3.6.2 p. 65): the most recent change
// of each item is delivered, DataBufferOverflow is set, and the items that
// lost others say so (xmlda.SuccessDataQueueOverflow). As in a full buffer,
// the oldest go first (§3.1.9 p. 37).
//
// The room is shared out in equal parts, first among the subscriptions and
// then among the items of each. What one does not need is left to the
// others, so whatever fits into its part loses nothing, however large the
// rest is.
//
// Items whose value the client was not given when it subscribed, and has not
// got since, are different. All of them have something to report at once, and
// no client asked for that much in one reply. They get what room the others
// leave, and what does not fit waits for the next refresh. It is not lost, and
// is no overflow.
func (r *RefreshResult) Reduce(room int64, size func(RefreshItemResult) int64) bool {
	items := make([][]*portion, len(r.Subscriptions)) // in their order
	var subs portions
	var owed []*portion
	others := false // there is something besides them
	for i, s := range r.Subscriptions {
		sub := &portion{}
		for first := 0; first < len(s.Items); {
			end := first + 1
			for end < len(s.Items) && s.Items[end].item == s.Items[first].item {
				end++
			}
			it := &portion{entries: s.Items[first:end], kept: 1}
			if s.Items[first].owed {
				it.kept = 0
				owed = append(owed, it)
				items[i] = append(items[i], it)
				first = end
				continue
			}
			others = true
			newest := []RefreshItemResult{s.Items[end-1]}
			if end-first > 1 {
				markOverflow(newest) // for the room that the mark takes
				sub.parts = append(sub.parts, it)
			}
			it.total = size(newest[0])
			sub.total += it.total
			items[i] = append(items[i], it)
			first = end
		}
		room -= sub.total
		heap.Init(&sub.parts)
		subs = append(subs, sub)
	}

	// Whoever has the least so far gets the next entry. An item that cannot
	// have it is done, because it must not skip any.
	heap.Init(&subs)
	for len(subs) > 0 {
		sub := subs[0]
		if len(sub.parts) == 0 {
			heap.Pop(&subs)
			continue
		}
		it := sub.parts[0]
		if it.kept == len(it.entries) {
			heap.Pop(&sub.parts)
			continue
		}
		n := size(it.entries[len(it.entries)-1-it.kept])
		if n > room {
			heap.Pop(&sub.parts)
			continue
		}
		room -= n
		it.kept++
		it.total += n
		heap.Fix(&sub.parts, 0)
		sub.total += n
		heap.Fix(&subs, 0)
	}

	left := map[*itemState]int{}
	for _, it := range owed {
		for it.kept < len(it.entries) {
			n := size(it.entries[it.kept])
			if n > room {
				left[it.entries[0].item] = len(it.entries) - it.kept
				break
			}
			room -= n
			it.kept++
			others = true
		}
	}
	if !others {
		return false
	}

	purged := 0
	for i := range items {
		var kept []RefreshItemResult
		for _, it := range items[i] {
			if it.entries[0].owed {
				kept = append(kept, it.entries[:it.kept]...)
				continue
			}
			from := len(kept)
			kept = append(kept, it.entries[len(it.entries)-it.kept:]...)
			if it.kept < len(it.entries) {
				purged += len(it.entries) - it.kept
				markOverflow(kept[from:])
			}
		}
		r.Subscriptions[i].Items = kept
	}
	if len(left) > 0 {
		r.DataBufferOverflow = r.purged > 0
		for i := range r.sending {
			si := &r.sending[i]
			si.later += left[si.it]
			if si.later == 0 || si.later < len(si.updates) {
				r.DataBufferOverflow = r.DataBufferOverflow || si.overflowed
			}
		}
		r.Subscriptions = slices.DeleteFunc(r.Subscriptions, func(s RefreshSubscriptionResult) bool { return len(s.Items) == 0 })
	}
	if purged > 0 {
		r.purged += purged
		r.DataBufferOverflow = true
	}
	return purged > 0 || len(left) > 0
}

// markOverflow marks one of an item's entries with S_DATAQUEUEOVERFLOW: the
// oldest, because that is where the purged ones are missing, or the first
// after it that does not already carry a condition.
func markOverflow(entries []RefreshItemResult) {
	marked := func(e RefreshItemResult) bool { return e.ResultID == xmlda.SuccessDataQueueOverflow }
	if slices.ContainsFunc(entries, marked) {
		return
	}
	for i := range entries {
		if entries[i].ResultID.IsZero() {
			entries[i].ResultID = xmlda.SuccessDataQueueOverflow
			return
		}
	}
}

// portion is what Reduce has given to an item (entries, kept) or to a
// subscription (parts, its items that may get more), total by size.
type portion struct {
	total   int64
	entries []RefreshItemResult
	kept    int
	parts   portions
}

// portions is a heap.Interface with the smallest portion on top.
type portions []*portion

func (p portions) Len() int           { return len(p) }
func (p portions) Less(i, j int) bool { return p[i].total < p[j].total }
func (p portions) Swap(i, j int)      { p[i], p[j] = p[j], p[i] }
func (p *portions) Push(x any)        { *p = append(*p, x.(*portion)) }
func (p *portions) Pop() any {
	last := (*p)[len(*p)-1]
	*p = (*p)[:len(*p)-1]
	return last
}
