package repeated

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"
)

type recorder struct{ lines []string }

func (r *recorder) log(msg string, args ...any) {
	r.lines = append(r.lines, msg+" "+fmt.Sprint(args...))
}

// take returns the lines since the last call.
func (r *recorder) take() []string {
	lines := r.lines
	r.lines = nil
	return lines
}

var start = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// TestEvents_OneSubjectDoesNotHideAnother: a flood about A must not keep B,
// which is another problem, out of the log.
func TestEvents_OneSubjectDoesNotHideAnother(t *testing.T) {
	var r Events
	var rec recorder
	for range 1000 {
		r.Log(start, rec.log, "value", "A", "bad", "item", "A")
	}
	r.Log(start, rec.log, "value", "B", "bad", "item", "B")
	r.Log(start, rec.log, "quality", "A", "worse", "item", "A")
	if got := rec.take(); len(got) != 3 || !strings.Contains(got[1], "itemB") || !strings.Contains(got[2], "worse") {
		t.Errorf("got %q, want one entry each for A, for B and for A's other problem", got)
	}
}

// TestEvents_CountsAreReported: also if the events have stopped, and the next
// one is about something else or never comes.
func TestEvents_CountsAreReported(t *testing.T) {
	var r Events
	var rec recorder
	event := func(at time.Duration, subject string) { r.Log(start.Add(at), rec.log, "value", subject, "bad") }
	for range 5 {
		event(0, "A")
	}
	event(time.Minute, "B")
	event(time.Minute, "B")
	rec.take()

	event(LogInterval-1, "C")
	if got := rec.take(); len(got) != 1 {
		t.Errorf("before the interval has passed: %q, want only the entry for C", got)
	}
	event(LogInterval, "C")
	if got := rec.take(); len(got) != 1 || !strings.Contains(got[0], `subject"A"count4`) {
		t.Errorf("after the interval: %q, want the number for A", got)
	}
	r.Flush(start.Add(LogInterval))
	got := strings.Join(rec.take(), "\n")
	if strings.Count(got, "\n") != 1 || !strings.Contains(got, `"B"count1`) || !strings.Contains(got, `"C"count1`) {
		t.Errorf("flushed: %q, want the numbers for B and C", got)
	}
	r.Flush(start.Add(LogInterval))
	event(3*LogInterval, "A")
	if got := rec.take(); len(got) != 1 || strings.Contains(got[0], "subject") {
		t.Errorf("nothing is left to be counted, but got %q", got)
	}
}

// TestEvents_SubjectsAreBounded: names come from clients and backends.
func TestEvents_SubjectsAreBounded(t *testing.T) {
	const n = 100_000
	var r Events
	var rec recorder
	long := strings.Repeat("x", 10_000)
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	for i := range n {
		r.Log(start, rec.log, "value", fmt.Sprint(long, i), "bad")
	}
	runtime.GC()
	runtime.ReadMemStats(&after)
	if grown := int64(after.HeapAlloc) - int64(before.HeapAlloc); grown > 100_000 {
		t.Errorf("%d bytes are kept", grown)
	}
	if got := rec.take(); len(got) != MaxSubjects+1 || !strings.Contains(got[MaxSubjects], "together") {
		t.Errorf("%d entries, want %d and one for all the others", len(got), MaxSubjects)
	}
	r.Flush(start)
	if got := rec.take(); len(got) != 1 || !strings.Contains(got[0], fmt.Sprint("count", n-MaxSubjects-1)) {
		t.Errorf("flushed: %q", got)
	}
	// The places are for those that have the problem now.
	later := start.Add(LogInterval)
	r.Log(later, rec.log, "value", "new", "bad", "item", "new")
	r.Log(later, rec.log, "value", "new", "bad", "item", "new")
	r.Log(later, rec.log, "value", "newer", "bad", "item", "newer")
	if got := rec.take(); len(got) != 2 || strings.Contains(strings.Join(got, ""), "together") {
		t.Errorf("later: %q, want an entry each for the new subjects", got)
	}
}
