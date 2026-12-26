package subscription

import (
	"slices"
	"time"
)

// Items whose read hung.
//
// A read that runs into its timeout says that at least one of its items is
// on a device that does not answer, but not which. Its items become
// suspects: they report the failure and are no longer read together with
// the others, which keep their sampling rates. Instead, one read at a time
// tests a group of suspects, halving the group whenever that read hangs
// too, until the items that do answer have been told apart and are back
// among the healthy ones.
//
// Every test may cost another call that never returns, so they become
// rarer: each one that hangs doubles the wait before the next. The wait is
// deliberately not capped. With calls that never return the number of
// tests is limited (maxCallsPerSubscription), and doubling is what spreads
// them over an outage of any length, at a delay after its end of at most
// about the outage's own duration. When a stuck call does return, that is
// news about its items, and their tests start over at once.

// incident is what is left of one hung read.
type incident struct {
	groups []*suspectGroup
	// wait is the pause after the latest hung test, notBefore its end.
	wait      time.Duration
	notBefore time.Time
}

// suspectGroup is a set of items that is tested with one read.
type suspectGroup struct {
	items []*itemState
	// wait and notBefore are incident's, for a group of a single item: it
	// cannot be narrowed down further, so testing it again so soon as the
	// rest of the incident would be wasted.
	wait      time.Duration
	notBefore time.Time
	// sibling is the other half of the group this one was split from. If
	// one half answers, the cause is in the other.
	sibling *suspectGroup
}

func (g *suspectGroup) split() []*suspectGroup {
	if len(g.items) < 2 {
		return []*suspectGroup{g}
	}
	half := len(g.items) / 2
	a, b := &suspectGroup{items: g.items[:half:half]}, &suspectGroup{items: g.items[half:]}
	a.sibling, b.sibling = b, a
	return []*suspectGroup{a, b}
}

// replace removes g and queues by in its place. At the end, so that the
// other half of what g was split from is tested before g's own halves: if
// it answers, one hung test was enough for this step of the search.
func (inc *incident) replace(g *suspectGroup, by ...*suspectGroup) {
	groups := make([]*suspectGroup, 0, len(inc.groups)+len(by))
	for _, other := range inc.groups {
		if other != g {
			groups = append(groups, other)
		}
	}
	inc.groups = append(groups, by...)
}

// due is when g may be tested: not before its waits are over, and never
// more often than the sampling rate of its items asks for.
func (inc *incident) due(g *suspectGroup) time.Time {
	var due time.Time
	for i, it := range g.items {
		it.mu.Lock()
		if i == 0 || it.nextDue.Before(due) {
			due = it.nextDue
		}
		it.mu.Unlock()
	}
	for _, t := range []time.Time{inc.notBefore, g.notBefore} {
		if t.After(due) {
			due = t
		}
	}
	return due
}

// nextTest returns the group to be tested next and when. s.mu must be held.
func (s *subState) nextTest() (inc *incident, g *suspectGroup, due time.Time) {
	for _, i := range s.incidents {
		for _, candidate := range i.groups {
			if d := i.due(candidate); g == nil || d.Before(due) {
				inc, g, due = i, candidate, d
			}
		}
	}
	return inc, g, due
}

// suspect records that a read of items hung. s.mu must be held.
func (s *subState) suspect(items []*itemState, now time.Time) {
	for _, it := range items {
		it.suspect = true
	}
	inc := &incident{groups: (&suspectGroup{items: items}).split()}
	if len(items) == 1 && s.callGate.stuckCalls() > 0 {
		inc.groups[0].postpone(now, s.mgr.cfg.callTimeout())
	}
	s.incidents = append(s.incidents, inc)
}

func (g *suspectGroup) postpone(now time.Time, base time.Duration) {
	g.wait = max(base, 2*g.wait)
	g.notBefore = now.Add(g.wait)
}

// testHung records that the test of g hung. s.mu must be held.
func (s *subState) testHung(inc *incident, g *suspectGroup, now time.Time) {
	inc.replace(g, g.split()...)
	if s.callGate.stuckCalls() == 0 {
		return // the backend merely took the whole timeout to give up
	}
	base := s.mgr.cfg.callTimeout()
	inc.wait = max(base, 2*inc.wait)
	inc.notBefore = now.Add(inc.wait)
	if len(g.items) == 1 {
		g.postpone(now, base)
	}
}

// testAnswered records that the test of g was answered. s.mu must be held.
func (s *subState) testAnswered(inc *incident, g *suspectGroup) {
	for _, it := range g.items {
		it.suspect = false
	}
	inc.replace(g)
	if g.sibling != nil {
		for _, other := range inc.groups {
			if other == g.sibling {
				inc.replace(other, other.split()...)
				break
			}
		}
	}
	inc.wait, inc.notBefore = 0, time.Time{}
	if len(inc.groups) > 0 {
		return
	}
	for i, other := range s.incidents {
		if other == inc {
			s.incidents = append(s.incidents[:i:i], s.incidents[i+1:]...)
			return
		}
	}
}

// stuckCallReturned makes the suspects among items due for a test: a read of
// them that was given up has returned. It says nothing about the others,
// whose waits must not be cut short by it.
func (s *subState) stuckCallReturned(items []*itemState) {
	returned := make(map[*itemState]bool, len(items))
	for _, it := range items {
		returned[it] = true
	}
	s.mu.Lock()
	for _, inc := range s.incidents {
		for _, g := range inc.groups {
			if slices.ContainsFunc(g.items, func(it *itemState) bool { return returned[it] }) {
				g.wait, g.notBefore = 0, time.Time{}
				inc.wait, inc.notBefore = 0, time.Time{}
			}
		}
	}
	s.mu.Unlock()
	s.mgr.schedulePoll(s)
}
