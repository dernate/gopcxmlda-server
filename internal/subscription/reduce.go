package subscription

import (
	"cmp"
	"container/heap"
	"slices"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// Reduce makes r smaller for a reply that has no room for all of it: the
// entries it keeps take at most room, as measured by size. It reports false if
// it has changed nothing. It is for use by the function passed to
// PolledRefreshFunc only.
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
// An item of which not even the most recent change fits next to those of the
// others waits: all it has to report is kept for the next refresh. So do items
// whose value the client was not given when it subscribed, and has not got
// since. That is not lost, and is no overflow.
//
// What waits goes first: one entry, the oldest, of each such item, those that
// have waited longest before the others. Only then come the changes of the rest,
// and an item that gets no room for any then waits as well, instead of keeping
// others waiting. So one of n items gets an entry in one of the next n replies
// that are delivered, whatever the others do: every reply has at least the
// first in line, who goes to the end, and nobody gets in ahead.
//
// An entry that takes more than all of the room, and more than Alone, can never
// be delivered:
//
//   - If its item has a newer one, it is left out for good, like any other that
//     there are no resources for, which the next entry of the item says.
//   - If not, the client gets E_OUTOFMEMORY for the item instead of the value
//     ("an operation as a whole succeeds", §2.6 p. 21). It has been told then, and
//     the value does not wait. The item goes on with its next change.
//
// A ReturnAllItems refresh has to have all items, so that none can wait. One
// whose value has no room says E_OUTOFMEMORY as well, and unless the value can
// never be delivered, it is reported again by the next refresh, like after a
// Postpone. Those that have waited longest get their values first.
//
// Room 0 is for a caller whose estimate was wrong: nothing is known about the
// size of an entry then. What is kept is the first in line, or the most recent
// change of each item if none waits, or for ReturnAllItems all items without values.
// With less than 0 it is a single entry, except for ReturnAllItems.
//
// The caller can still have too much only if not even an entry without a value
// fits, or for ReturnAllItems not all of them.
func (r *RefreshResult) Reduce(room int64, size func(RefreshItemResult) int64) bool {
	items := make([][]*portion, len(r.Subscriptions)) // in their order
	var waiting, others []*portion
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
			} else {
				others = append(others, it)
			}
			first = end
		}
	}
	slices.SortStableFunc(waiting, func(a, b *portion) int {
		return cmp.Compare(a.entries[0].waitsSince, b.entries[0].waitsSince)
	})
	f := fitting{size: size, whole: r.Whole(room), left: room, textRoom: r.TextRoom}
	served := false
	inLine := waiting // not all of them had their turn
	for ; len(inLine) > 0; inLine = inLine[1:] {
		it := inLine[0]
		n := f.oldest(it)
		if n > f.whole {
			continue // not even without its value
		}
		if n > f.left && !served {
			n = f.left // it fits if it is the only one
		} else if n > f.left {
			break
		}
		f.left -= n
		it.kept = 1
		served = true
	}

	if r.all {
		f.allItems(others)
		served = true
	} else {
		latest := room == 0 && len(waiting) == 0
		for _, it := range others {
			if n := f.newest(it); n <= f.left || latest {
				f.left -= n
				it.kept, it.total = 1, n
				served = true
			}
		}
	}
	for i := 0; i < len(others) && !served && f.whole > 0; i++ {
		if it := others[i]; f.oldest(it) <= f.whole { // as if it had waited already
			it.kept, it.first, served = 1, true, true
		}
	}
	if !served { // nothing fits, and the caller will see that
		if line := append(waiting[:len(waiting):len(waiting)], others...); len(line) > 0 {
			line[0].kept = 1
		}
	}

	var subs portions
	for i := range items {
		sub := &portion{}
		for _, it := range items[i] {
			if it.waits() || it.kept == 0 {
				continue
			}
			sub.total += it.total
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
		at := len(it.entries) - 1 - it.kept
		n := size(it.entries[at])
		if f.never(n) {
			// Those before it may still fit.
			n = -size(it.entries[at+1])
			it.entries = slices.Delete(slices.Clone(it.entries), at, at+1)
			it.purged++
			markLoss(it.entries[at:])
			f.left -= max(n+size(it.entries[at]), 0)
			continue
		}
		if at > 0 { // it may be the one that gets the mark
			n = f.markable(it, it.entries[at], n)
		}
		if n > f.left {
			heap.Pop(&sub.parts)
			continue
		}
		f.left -= n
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
				if n > f.left {
					break
				}
				f.left -= n
			}
		}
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
				markLoss(sent)
				o.purged += left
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
	if r.all {
		r.Postpone(nil)
	}
	return purged > 0 || later || f.changed
}

// Whole returns the most that an entry can take in a reply that has room for all
// the items together, and 0 if room is, for which that is not known.
func (r *RefreshResult) Whole(room int64) int64 {
	if room <= 0 {
		return 0
	}
	return max(room, r.Alone)
}

// fitting finds out for Reduce what of an item can be in a reply.
type fitting struct {
	size func(RefreshItemResult) int64
	// whole is the most that an entry can take, and 0 if that is not known.
	whole int64
	left  int64 // of the room
	// textRoom is what the first entry without a value takes in addition.
	textRoom int64
	changed  bool // an entry has been changed
}

func (f *fitting) reserveText() {
	f.left -= f.textRoom
	f.textRoom = 0
}

// never reports whether an entry that takes n does not fit into any reply.
func (f *fitting) never(n int64) bool { return n > f.whole && f.whole > 0 }

// oldest returns the size of the oldest entry of it that a reply can have.
func (f *fitting) oldest(it *portion) int64 {
	n := f.size(it.entries[0])
	for f.never(n) && len(it.entries) > 1 {
		it.entries = it.entries[1:]
		it.purged++
		markLoss(it.entries)
		n = f.size(it.entries[0])
	}
	if f.never(n) {
		return f.shorten(&it.entries[0], n)
	}
	return n
}

// newest returns the size of the newest entry of it, with the mark that it needs
// if the others are left out.
func (f *fitting) newest(it *portion) int64 {
	last := &it.entries[len(it.entries)-1]
	marked := func() int64 {
		e := []RefreshItemResult{*last}
		if len(it.entries) > 1 {
			markOverflow(e)
		}
		return f.size(e[0])
	}
	n := marked()
	if f.never(n) {
		if n = f.shorten(last, n); last.HaveSample {
			n = marked()
		}
	}
	if len(it.entries) > 1 {
		if hasOwnCode(*last) {
			return max(n, f.size(*last)) // older entries may get the mark instead
		}
		it.markCounted = last.ResultID.IsZero()
	}
	return n
}

// markable returns what e, an entry of it that takes n, takes at most if it may
// get the mark. Which one does is known only at the end: the oldest that is kept.
// The mark takes room of its own once, and otherwise that of the code it replaces.
func (f *fitting) markable(it *portion, e RefreshItemResult, n int64) int64 {
	own := hasOwnCode(e)
	if !own && (it.markCounted || !e.ResultID.IsZero()) {
		return n
	}
	it.markCounted = it.markCounted || !own
	e.ResultID = xmlda.SuccessDataQueueOverflow
	return max(n, f.size(e))
}

// hasOwnCode reports whether e has a success code that the mark would replace.
func hasOwnCode(e RefreshItemResult) bool {
	return !e.ResultID.IsZero() && !isFailure(e.ResultID) && !isMarked(e)
}

// shorten takes from e, which takes n, what makes it too large for any reply: the
// text, or else the value. It returns the size of what is left.
func (f *fitting) shorten(e *RefreshItemResult, n int64) int64 {
	short := *e
	short.DiagnosticInfo = ""
	tries := []RefreshItemResult{short}
	if e.HaveSample {
		tries = append(tries, withoutValue(*e, valueTooLarge), withoutValue(*e, ""))
	}
	for _, t := range tries {
		if m := f.size(t); m <= f.whole {
			if t.TooLarge = e.HaveSample && !t.HaveSample; t.TooLarge {
				f.reserveText()
			}
			*e, f.changed = t, true
			return m
		}
	}
	return n
}

// allItems gives each of items its newest entry, as every reply to a
// ReturnAllItems refresh has them, if need be without the value. If there is no
// room for that either, the caller finds out.
func (f *fitting) allItems(items []*portion) {
	order := slices.SortedStableFunc(slices.Values(items), func(a, b *portion) int {
		return compareInLine(&a.entries[len(a.entries)-1], &b.entries[len(b.entries)-1])
	})
	total := int64(0)
	for _, it := range items {
		it.kept = 1
	}
	for _, it := range order {
		if f.whole > 0 {
			it.total = f.newest(it)
			total += it.total
		}
	}
	if total <= f.left && f.whole > 0 {
		f.left -= total
		return
	}
	// Not all values fit next to each other.
	f.reserveText()
	least := make([]RefreshItemResult, len(order))
	for i, it := range order {
		last := it.entries[len(it.entries)-1]
		least[i] = last
		if least[i].DiagnosticInfo = ""; last.HaveSample {
			least[i] = withoutValue(last, "")
			least[i].owed = true
		}
		if f.whole > 0 {
			f.left -= f.size(least[i])
		}
	}
	for i, it := range order {
		if f.whole > 0 {
			n := f.size(least[i])
			if more := it.total - n; more <= f.left {
				f.left -= more
				continue
			}
			it.total = n
		}
		it.entries[len(it.entries)-1], f.changed = least[i], true
		it.markCounted = false // what had room for it is gone
	}
}

// valueTooLarge is the DiagnosticInfo of an item whose value no reply can have.
const valueTooLarge = "the value is too large for a reply of this server and is not sent; the next change of the item is reported as usual"

// withoutValue returns e as the entry of an item of which the client does not get
// the value.
func withoutValue(e RefreshItemResult, text string) RefreshItemResult {
	e.Sample, e.HaveSample = backend.ItemSample{}, false
	e.ResultID, e.DiagnosticInfo = xmlda.ErrOutOfMemory, text
	return e
}

// markLoss marks entries, which follow one that is left out for good. If a later
// one is marked already, that is for another loss.
func markLoss(entries []RefreshItemResult) {
	if !isFailure(entries[0].ResultID) {
		entries[0].ResultID = xmlda.SuccessDataQueueOverflow
		return
	}
	markOverflow(entries)
}

// markOverflow marks one of an item's entries with S_DATAQUEUEOVERFLOW: the
// oldest, because that is where the purged ones are missing, or the first
// after it that has a value. A success code of the backend's is replaced: that
// changes are lost matters more to the client. An error stays. If there is
// nothing but errors, only DataBufferOverflow says it.
func markOverflow(entries []RefreshItemResult) {
	if slices.ContainsFunc(entries, isMarked) {
		return
	}
	for i := range entries {
		if !isFailure(entries[i].ResultID) {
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
	first   bool // it goes first although it did not wait before
	// markCounted says that total has room for a mark that replaces no code.
	markCounted bool
	parts       portions
}

// waits reports whether p is an item with entries that go first.
func (p *portion) waits() bool { return p.first || p.entries[0].waitsSince != 0 }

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
