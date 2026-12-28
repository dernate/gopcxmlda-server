package subscription

import (
	"math"
	"testing"
	"time"
)

// TestSuspects_StallOfASmallGroup: something that has nothing to do with the
// items holds up the read of a small group, after the dead item has been found.
// That must not have the rest of 1000 items read one by one.
func TestSuspects_StallOfASmallGroup(t *testing.T) {
	for _, size := range []int{2, 4, 16} {
		x := newSearch(t, 1000, []int{619}) // the second to be tested
		x.honours, x.work = true, 100*time.Millisecond
		x.poll(x.items...)
		stalled := false
		for x.left() > 0 {
			items, _ := x.s.nextTest(x.now)
			if len(items) == size && !stalled {
				if x.s.suspects.queue[len(x.s.suspects.queue)-1] != x.items[619] {
					t.Fatal("the dead item has not been found yet; this test proves nothing")
				}
				stalled = true
				x.dead[items[0]] = true
				x.step()
				delete(x.dead, items[0])
				continue
			}
			x.step()
		}
		t.Logf("a stall at %d: %d tests, %d timeouts", size, x.tests, x.timeouts())
		if !stalled || x.timeouts() > 30 {
			t.Errorf("a stall at a group of %d (%v): %d timeouts, want at most 30", size, stalled, x.timeouts())
		}
	}
}

// TestSuspects_SizeThatNeverWorks: a device can refuse to answer for more than so
// many items however quick it is with fewer. Each try costs a timeout, so there
// must be fewer and fewer.
func TestSuspects_SizeThatNeverWorks(t *testing.T) {
	const largest = 3
	x := newSearch(t, 1000, []int{619})
	x.honours, x.work = true, 200*time.Millisecond
	x.poll(x.items...)
	hung := 0
	for x.left() > 0 {
		items, _ := x.s.nextTest(x.now)
		if n := len(items); n > largest && n < len(x.s.suspects.queue)-1 {
			hung++
			x.dead[items[0]] = true
			x.step()
			delete(x.dead, items[0])
			continue
		}
		x.step()
	}
	t.Logf("%d tests, %d timeouts, %d hung", x.tests, x.timeouts(), hung)
	if hung > 8 {
		t.Errorf("%d reads of more than %d items in %d timeouts, want at most 8", hung, largest, x.timeouts())
	}
}

// TestSuspects_BackOffOfASizeThatHangs: what has to go into answered tests before
// a group size that hung is tried again doubles, up to a limit, and never becomes
// less, whatever the timeout. It did from the 30th group on with the default one.
func TestSuspects_BackOffOfASizeThatHangs(t *testing.T) {
	for _, timeout := range []time.Duration{time.Second, Config{}.withDefaults().PollTimeout, math.MaxInt64 / 1000, math.MaxInt64 / 2, math.MaxInt64} {
		for _, groups := range []int{1, 2, 5, 11, 12, 29, 30, 31, 60, 100, 1000} {
			want := timeout
			for range min(groups-1, 10) {
				if want > math.MaxInt64/2 {
					want = math.MaxInt64
					break
				}
				want *= 2
			}
			x := newSearch(t, 10, nil)
			x.s.mgr.cfg.PollTimeout = timeout
			for _, it := range x.items {
				it.suspect = true
			}
			q := &x.s.suspects
			q.queue = append(q.queue, x.items...)
			q.tooLarge, q.hungGroups, q.size, q.spent = 8, groups, 4, want-2
			x.s.testAnswered(x.items[:1], 1)
			if q.tooLarge == 0 {
				t.Errorf("timeout %v, %d groups hung: the size is tried again before %v", timeout, groups, want)
				continue
			}
			x.s.testAnswered(x.items[1:2], 1)
			if q.tooLarge != 0 {
				t.Errorf("timeout %v, %d groups hung: the size is not tried again after %v", timeout, groups, want)
			}
		}
	}
}
