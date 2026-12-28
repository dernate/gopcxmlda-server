package subscription

import (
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
