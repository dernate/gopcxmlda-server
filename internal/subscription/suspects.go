package subscription

import (
	"math"
	"slices"
	"time"
)

// Items whose read hung.
//
// A read that runs into its timeout says that at least one of its items is
// on a device that does not answer, but not which. All its items become
// suspects: they report the failure and are left out of the normal polls,
// so that the other items keep their sampling rates. They are then read one
// by one. An item that answers is healthy and goes back to normal sampling;
// one that hangs by itself is dead, and is retried from time to time.
//
// If the backend ignores its context, every test that hangs leaves one more
// call behind that may never return, and their number is limited. That is
// why items are tested singly: a test that is answered costs nothing but
// itself, so d dead items among any number cost d calls, while every test
// of several items at once costs an extra call for each dead item in it.
//
// There is one exception, for an outage that is over. When an item answers
// after two hung reads in a row, everything that is left is read at once.
// If that hangs too, the search goes on singly.
//
// And if no call is stuck, the backend honours its context, and a test that
// hangs costs nothing but its time. Several items are then read at once as
// soon as reading them singly has taken longer than that. A size that was
// too much is not tried again, unless a dead item turns out to be why, or
// smaller groups are answered so quickly that the size cannot be.
//
// What holds, with T the call timeout and "stuck" for a call that was given
// up and has not returned:
//
//	(a) An item that has answered is no longer a suspect. It becomes one
//	    again only if a read that contains it hangs, never because of other
//	    items or because calls have run out.
//	(b) Only calls that are stuck count against the limit.
//	(c) Up to 11 dead items are told apart from all others, however many
//	    these are, before the limit is reached. With d > 11 dead ones among
//	    n, the healthy ones left when it is are those that had no turn yet:
//	    on average at most (n-d) * (1 - 11/(d+1)).
//	(d) When a hung read returns after all, its items are tested without
//	    waiting, and from calls reserved for that.
//	(e) A dead item whose calls return is retried at its sampling rate, for
//	    ever. If they stay stuck, it is retried after T, 2T, 4T and so on:
//	    it is good again after at most T plus the length of the outage so
//	    far, while there are retries left. They are not without limit,
//	    because each may stay stuck. If one item is dead or all are, they
//	    last for at least 32000 T (11 days at 30 s), and up to four times
//	    that in a small subscription; with 10 dead items among healthy ones
//	    for 140 T, and with more for no longer than the search. After that,
//	    only the return of a call helps.
//	(f) At most maxCallsPerSubscription calls are inside the backend.
//
// What this does not give, with times as measured. For every backend:
//
//  1. When a read hangs, ALL its items report E_TIMEDOUT until each has been
//     read again: about 8 T, plus one T for each dead item, plus the number
//     of items times the duration of a one-item read. If the backend honours
//     its context, items are read in groups: 1000 then take about 25 T if a
//     read takes up to 0.1 T, and 35 T at 0.4 T. If something else holds up
//     the read of a group, that makes do with smaller ones for a while and
//     takes a few T more. If more subscriptions than MaxConcurrentPolls are
//     affected at once, they take turns.
//  2. An item that comes and goes does that to its neighbours every time.
//     Unreliable devices belong into subscriptions of their own.
//  3. When n subscriptions die at once, others may report E_TIMEDOUT for
//     about n/(2*MaxConcurrentPolls) T, measured up to 1.5 times that, and
//     longer if sampling rates are longer than 3 T: who gets no turn waits
//     for the next sample.
//  4. If only some of the dead devices come back, their items are found one
//     by one among those still dead: about one T for each dead item of the
//     same subscription, and one round of all subscriptions with dead items
//     takes their number divided by MaxConcurrentPolls/2. 50 subscriptions
//     with 20 dead items each, half of them back, take 50 T.
//  5. MaxConcurrentPolls is about polls only: up to three times as many
//     while something hangs, and at least 1. If the backend ignores its
//     context, the calls that were given up at their timeout and have not
//     returned come on top of these, up to the limits of 7 and 11.
//     server.Config.MaxConcurrentBackendCalls bounds all calls to a device.
//  6. A read of healthy items that takes longer than T can alternate between
//     good and E_TIMEDOUT.
//
// Only for calls that ignore their context and never return:
//
//  7. A subscription can bear a limited number of them in its LIFE, not per
//     outage: it makes no more tests once 18 calls are stuck, and no more
//     normal polls at 24 (maxCallsPerSubscription). An item that hangs now
//     and then uses up the 18 in about six times. After that, items that
//     hang, and all read together with them, stay E_TIMEDOUT until a call
//     returns or the client subscribes again, even if every device is well.
//     Each such poll is one more call; 19 in all have been observed.
//  8. Many dead items in one subscription: up to 14 of 1000 were told apart
//     (in 85 T). With 16, 26 healthy ones stayed E_TIMEDOUT, with 50 about
//     660 to 690. (c) assumes that no call has been used up before.
//  9. Recovery takes up to as long as the outage has lasted, and with 10 or
//     more dead items in the subscription there is none after 200 T.
//  10. All subscriptions share the calls for retries: half of
//     Manager.pollGate, which is 2048 or 64*MaxConcurrentPolls if that is
//     more. 200 to 300 subscriptions with ONE dead item each use them up
//     within 400 to 1000 T. From then on dead items are retried one at a
//     time or not at all, in every subscription, also after the device is
//     back. Healthy items are not affected, and a new Subscribe helps.
//  11. At twice that many nothing is polled any more, and every item of every
//     polled subscription reports E_TIMEDOUT, until calls return or the
//     process is restarted. What counts is calls: two or three for each
//     subscription in which something dies for the first time, and up to 24
//     over its life, tests and normal polls together. So with a limit of
//     4096 it takes some 2000 subscriptions at once, or about 230 that have
//     used up the 18 after which there are no more tests (tried with 230).
//     The least possible is 171 with 24 each (calculated). This is logged
//     (callGate).
//
// And for Subscribe:
//
//  12. 1024 stuck reads block every Subscribe, also of healthy items. One
//     client can cause that with a dead item and a backend that ignores its
//     context.
//  13. Two other limits cost less. With 1024 stuck calls for sampling rates
//     and watches, new subscriptions keep the rates they asked for and are
//     polled; with 128 stuck questions for the engineering unit range, their
//     deadbands are ignored. The limits are separate, so at the worst
//     max(4096, 128*MaxConcurrentPolls) + 1024 + 1024 + 128 calls for
//     subscriptions are inside the backend: 6272, unless MaxConcurrentPolls
//     is above 32.
//
// And for a reply that has a limit to its size, whatever the backend does:
//
//  14. A value that is too large for a reply of its own is never delivered. The
//     client is told so for the item, once (RefreshResult.Reduce).
const (
	// searchCalls is how many calls may be stuck before the first test of an
	// item has to wait as well. The rest up to callGate.repeatLimit is then
	// spread over time. So are tests that hang three times in a row: most
	// likely nothing answers, and calls are better kept for finding out when
	// that is over.
	searchCalls = maxCallsPerSubscription / 2
	// returnedCalls is the limit for testing items whose hung read has
	// returned. Above callGate.repeatLimit, so that dead items cannot keep
	// them from being cleared, and below maxCallsPerSubscription, so that
	// healthy items can still be read.
	returnedCalls = maxCallsPerSubscription - 3
)

// suspects are the items of one subscription that are not known to answer.
// Guarded by the subState's mu.
type suspects struct {
	// queue is in the order of testing; what hangs goes to its end.
	queue []*itemState
	// hungInRow counts hung reads since the last one that was answered.
	hungInRow int
	// all says that the next test is to be one of all suspects at once.
	all bool
	// size is how many items not tested yet are read at once while no call
	// is stuck, spent the time that answered tests have taken since it
	// changed (testAnswered).
	size  int
	spent time.Duration
	// tooLarge, if not 0, is the size of a group whose read hung and that
	// contained no dead item as far as is known. No other is made that large
	// until an item is found dead, the queue is empty, or it looks as if it had
	// been a stall that had nothing to do with the size (testAnswered). hungGroups
	// is how many such groups there have been.
	tooLarge   int
	hungGroups int
	// wait is the pause after the latest hung test. searchAt is when items
	// that have not been tested yet may be, retryAt when dead ones may.
	wait              time.Duration
	searchAt, retryAt time.Time
	// notBefore is set when a test was refused by the limit for all
	// subscriptions.
	notBefore time.Time
}

// nextTest returns the items to be read by the next test and when it is
// due, not before now; no items if there is nothing to test, or no call
// left for it. s.mu must be held.
func (s *subState) nextTest(now time.Time) (items []*itemState, due time.Time) {
	q := &s.suspects
	running, stuck := s.callGate.counts()
	repeatPossible := s.callGate.repeatPossible()
	if q.all && running < searchCalls {
		// Dead items would only make it hang. They have their turn when no
		// others are left.
		for _, it := range q.queue {
			if !it.dead && s.tested(it) {
				items = append(items, it)
			}
		}
		if len(items) == 0 {
			items = slices.DeleteFunc(slices.Clone(q.queue), func(it *itemState) bool { return !s.tested(it) })
		}
		if len(items) > 0 {
			return items, latest(now, q.notBefore)
		}
	}
	var next *itemState
	for _, it := range q.queue {
		if possible := repeatPossible || it.returned && running < returnedCalls; !possible || !s.tested(it) {
			continue
		}
		at := latest(now, q.notBefore)
		switch {
		case it.dead && it.returned:
			at = latest(at, it.dueAt())
		case it.dead:
			at = latest(at, it.dueAt(), q.retryAt)
		case !it.returned:
			at = latest(at, q.searchAt)
		}
		if !it.dead && at.Equal(now) { // nothing comes before that
			items = append(items, it)
			if stuck > 0 || len(items) >= q.size {
				return items, at
			}
			continue
		}
		if next == nil || at.Before(due) {
			next, due = it, at
		}
	}
	if len(items) > 0 {
		return items, now
	}
	if next == nil {
		return nil, due
	}
	return []*itemState{next}, due
}

// tested reports whether the suspect it is to be tested: of a watched item,
// only while there is something to read it for. s.mu must be held.
func (s *subState) tested(it *itemState) bool { return !s.pushed || it.wanted }

func latest(t time.Time, others ...time.Time) time.Time {
	for _, o := range others {
		if o.After(t) {
			t = o
		}
	}
	return t
}

// suspect records that a normal poll of items hung. c is its call. s.mu
// must be held.
func (s *subState) suspect(items []*itemState, c *pendingCall, now time.Time) {
	q := &s.suspects
	returned := c.hasReturned()
	for _, it := range spread(items) {
		it.suspect, it.dead, it.returned = true, false, returned
		q.queue = append(q.queue, it)
	}
	q.searchAt = time.Time{}
	if len(items) == 1 {
		s.foundDead(items[0], returned, now)
		return
	}
	q.hungInRow = 2 // enough for a brief outage to be over with two reads
}

// testHung records that a test of items hung. c is its call. s.mu must be
// held.
func (s *subState) testHung(items []*itemState, c *pendingCall, now time.Time) {
	q := &s.suspects
	returned := c.hasReturned()
	if len(items) == 1 {
		s.foundDead(items[0], returned, now)
		return
	}
	q.all, q.hungInRow, q.size, q.spent, q.tooLarge = false, 0, 0, 0, len(items)
	q.hungGroups++
	if returned {
		for _, it := range items {
			it.returned = true
		}
	}
	// Otherwise nothing changes for any of them: which one the call is stuck
	// for is not known, and it need not be one whose own call has returned.
}

// foundDead records that a read of nothing but it hung.
func (s *subState) foundDead(it *itemState, returned bool, now time.Time) {
	q := &s.suspects
	// Tests of an item whose call has returned do not wait for retryAt, and
	// say nothing about when others should be retried.
	again, waited := it.dead, !it.returned
	it.dead, it.returned = true, returned
	q.tooLarge = 0
	i := slices.Index(q.queue, it)
	q.queue = append(slices.Delete(q.queue, i, i+1), it)
	q.hungInRow++
	if returned {
		return // no call is stuck, nothing has to be saved
	}
	if !waited && !q.retryAt.IsZero() {
		return
	}
	// Going on at once is worth it as long as healthy items are found.
	pause := q.hungInRow > 2 || s.callGate.stuckCalls() >= searchCalls
	if again || pause {
		q.wait *= 2
	}
	q.wait = max(q.wait, s.mgr.cfg.callTimeout())
	q.retryAt = now.Add(q.wait)
	if pause {
		q.searchAt = q.retryAt
	}
}

// testAnswered records that a test of items was answered. If it was a retry,
// retryAt has passed, and the next dead item is retried at once. s.mu must
// be held.
//
// took is how long the test took. Once a whole timeout has gone into
// answered ones, one that hangs is no longer the larger risk, and the next
// are of twice as many items, unless that has been too much already.
//
// If it has, but by the time that this one took it should not have been, not
// even by far, something else may have been the reason, and it is tried once
// more. As a device may have reasons that do not show in the time, that is after
// one timeout in answered tests, then two, then four and so on, up to 1024 (8.5
// hours with the default timeout).
func (s *subState) testAnswered(items []*itemState, took time.Duration) {
	q := &s.suspects
	timeout := s.mgr.cfg.callTimeout()
	size := 2 * max(1, q.size)
	q.spent += took
	if q.tooLarge != 0 && size >= q.tooLarge && q.spent >= retrySizeAfter(timeout, q.hungGroups) &&
		took*time.Duration(q.tooLarge)/time.Duration(len(items)) <= timeout/2 {
		q.tooLarge = 0
	}
	if q.spent >= timeout && (q.tooLarge == 0 || size < q.tooLarge) {
		q.size, q.spent = size, 0
	}
	for _, it := range items {
		it.suspect, it.dead, it.returned = false, false, false
	}
	q.queue = slices.DeleteFunc(q.queue, func(it *itemState) bool { return !it.suspect })
	if len(q.queue) == 0 {
		*q = suspects{}
		return
	}
	q.all = q.hungInRow >= 2
	q.hungInRow = 0
	q.searchAt = time.Time{}
}

// retrySizeAfter returns how much time has to go into answered tests before a
// group size is tried again, after hungGroups of them have hung.
func retrySizeAfter(timeout time.Duration, hungGroups int) time.Duration {
	for range min(hungGroups-1, 10) {
		if timeout > math.MaxInt64/2 {
			return math.MaxInt64
		}
		timeout *= 2
	}
	return timeout
}

// stuckCallReturned makes the suspects among items due for a test: a read of
// them that was given up has returned. It says nothing about other dead
// items, whose waits must not be cut short by it.
func (s *subState) stuckCallReturned(items []*itemState) {
	s.mu.Lock()
	for _, it := range items {
		it.returned = it.suspect
	}
	// The call it leaves free may be used by an item not tested yet, whose
	// wait may even be due to this one.
	s.suspects.searchAt = time.Time{}
	s.mu.Unlock()
	s.mgr.schedulePoll(s)
}

// spread returns items in an order in which neighbours are far apart, in
// steps of about the golden section. Dead items often are neighbours, on
// the same device, or at regular distances. Either way they then come
// evenly among the others, and do not use up the calls before any healthy
// item has had its turn.
func spread(items []*itemState) []*itemState {
	n := len(items)
	step := max(1, n*618/1000)
	for gcd(step, n) > 1 {
		step++
	}
	out := make([]*itemState, n)
	for i := range out {
		out[i] = items[i*step%n]
	}
	return out
}

func gcd(a, b int) int {
	for b != 0 {
		a, b = b, a%b
	}
	return a
}
