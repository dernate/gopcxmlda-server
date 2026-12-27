package subscription

import (
	"cmp"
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
// no client asked for that much in one reply. What does not fit waits for the
// next refresh. It is not lost, and is no overflow, but for one case below.
//
// What waits goes first: one entry, the oldest, of each such item, those that
// have waited longest before the others. Only then come the changes of the rest,
// and an item that gets no room for any then waits as well, instead of keeping
// others waiting. So one of n items gets an entry in one of the next n replies
// that are delivered, whatever the others do: every reply has at least the
// first in line that can be delivered, who goes to the end, and nobody gets in
// ahead.
//
// An entry that takes more than all of the room cannot be delivered. Once its
// item has a newer one, it is left out for good like any other that there are no
// resources for, which the next entry of the item that is sent says. As long as
// it is the item's only one, the others go ahead of it. If there is nothing else
// that fits, it is what is left in r, and the caller must answer with a fault.
//
// That is for items that wait. Where none does, the last entry of each is never
// left out, and one that takes more than all of the room keeps those of the
// others from the client until the item has another.
func (r *RefreshResult) Reduce(room int64, size func(RefreshItemResult) int64) bool {
	items := make([][]*portion, len(r.Subscriptions)) // in their order
	var waiting []*portion
	for i, s := range r.Subscriptions {
		for first := 0; first < len(s.Items); {
			end := first + 1
			for end < len(s.Items) && s.Items[end].item == s.Items[first].item {
				end++
			}
			it := &portion{entries: s.Items[first:end]}
			items[i] = append(items[i], it)
			if it.waits() {
				waiting = append(waiting, it)
			}
			first = end
		}
	}
	slices.SortStableFunc(waiting, func(a, b *portion) int {
		return cmp.Compare(a.entries[0].waitsSince, b.entries[0].waitsSince)
	})
	served := false
	inLine := waiting // not all of them had their turn
	for whole := room; len(inLine) > 0; inLine = inLine[1:] {
		it := inLine[0]
		n := size(it.entries[0])
		// Without any room at all, nothing is known about this entry.
		for n > whole && whole > 0 && len(it.entries) > 1 {
			it.entries = it.entries[1:]
			it.purged++
			markOverflow(it.entries)
			n = size(it.entries[0])
		}
		if n > whole {
			continue
		}
		if n > room {
			break
		}
		room -= n
		it.kept = 1
		served = true
	}

	var subs portions
	for i := range items {
		sub := &portion{}
		for _, it := range items[i] {
			if it.waits() {
				continue
			}
			newest := []RefreshItemResult{it.entries[len(it.entries)-1]}
			if len(it.entries) > 1 {
				markOverflow(newest) // for the room that the mark takes
			}
			n := size(newest[0])
			if n > room && len(waiting) > 0 {
				continue
			}
			room -= n
			served = true
			it.kept, it.total = 1, n
			sub.total += n
			if len(it.entries) > 1 {
				sub.parts = append(sub.parts, it)
			}
		}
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

	if len(inLine) == 0 {
		for _, it := range waiting {
			for ; it.kept < len(it.entries); it.kept++ {
				n := size(it.entries[it.kept])
				if n > room {
					break
				}
				room -= n
			}
		}
	}

	if !served && len(waiting) > 0 {
		waiting[0].kept = 1
	}

	type outcome struct {
		later, purged int
		marked        bool
	}
	outcomes := map[*itemState]outcome{}
	purged, later := 0, false
	for i := range items {
		var kept []RefreshItemResult
		for _, it := range items[i] {
			left, sent := len(it.entries)-it.kept, it.entries[:it.kept]
			o := outcome{purged: it.purged}
			switch {
			case left == 0:
			case it.waits() || it.kept == 0:
				o.later = left
				later = true
			default:
				sent = it.entries[left:]
				markOverflow(sent)
				o.purged = left
			}
			o.marked = slices.ContainsFunc(sent, isMarked)
			kept = append(kept, sent...)
			purged += o.purged
			outcomes[it.entries[0].item] = o
		}
		r.Subscriptions[i].Items = kept
	}
	for i := range r.sending {
		si := &r.sending[i]
		o := outcomes[si.it]
		si.later += o.later
		si.purged += o.purged
		si.marked = o.marked
	}
	r.purged += purged
	if purged > 0 {
		r.DataBufferOverflow = true
	}
	if later {
		// An item that says so only with a later entry does it in the reply
		// that has that entry, and so does DataBufferOverflow.
		r.DataBufferOverflow = slices.ContainsFunc(r.sending, func(si sendingItem) bool { return si.lost() && !si.lostLater() })
		r.Subscriptions = slices.DeleteFunc(r.Subscriptions, func(s RefreshSubscriptionResult) bool { return len(s.Items) == 0 })
	}
	return purged > 0 || later
}

// markOverflow marks one of an item's entries with S_DATAQUEUEOVERFLOW: the
// oldest, because that is where the purged ones are missing, or the first
// after it that does not already carry a condition.
func markOverflow(entries []RefreshItemResult) {
	if slices.ContainsFunc(entries, isMarked) {
		return
	}
	for i := range entries {
		if entries[i].ResultID.IsZero() {
			entries[i].ResultID = xmlda.SuccessDataQueueOverflow
			return
		}
	}
}

func isMarked(e RefreshItemResult) bool { return e.ResultID == xmlda.SuccessDataQueueOverflow }

// portion is what Reduce has given to an item (entries, kept) or to a
// subscription (parts, its items that may get more), total by size. Of an item
// that waits, purged entries before those are left out for good.
type portion struct {
	total   int64
	entries []RefreshItemResult
	kept    int
	purged  int
	parts   portions
}

// waits reports whether p is an item with entries that go first.
func (p *portion) waits() bool { return p.entries[0].waitsSince != 0 }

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
