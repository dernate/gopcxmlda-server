// Package repeated keeps a condition that many items share, or that comes
// back with every request, from flooding the log, without hiding from the
// operator that there is another one.
package repeated

import (
	"hash/maphash"
	"strconv"
	"strings"
	"sync"
	"time"
)

// LogInterval is how long after an entry about something the next one about it
// is written, if it still occurs.
const LogInterval = time.Hour

// MaxSubjects is how many subjects of one kind have entries of their own at a
// time. Those of all others are about them together.
const MaxSubjects = 10

// maxSubjectLength bounds what is kept of a subject, which can come from a
// client or a backend.
const maxSubjectLength = 200

// LogFunc is a method of telemetry.Logger.
type LogFunc = func(msg string, args ...any)

// Events logs events that would otherwise flood the log. The zero value is
// ready to use.
type Events struct {
	mu    sync.Mutex
	kinds map[string]*kind
	// due is when the first of the events that were only counted is to be
	// logged, and zero if there are none.
	due time.Time
}

type kind struct {
	subjects map[string]*event
	others   event // about the subjects that are not in the map
}

type event struct {
	log     LogFunc
	msg     string
	subject string // as in the log
	logged  time.Time
	count   int // since then
}

type entry struct {
	log  LogFunc
	msg  string
	args []any
}

// Log calls log for the first event of a kind that is about subject, and
// counts those that follow. At most one entry per LogInterval says how many
// there were.
//
// The kinds must come from a fixed set, as they are never forgotten, and an
// event's log and msg must depend on the kind only. subject may be anything:
// each kind keeps MaxSubjects of them, until nothing has been heard of one for
// a LogInterval. The first event of all other subjects together is logged as
// well.
func (r *Events) Log(now time.Time, log LogFunc, kindName, subject, msg string, args ...any) {
	key := subject
	if len(key) > maxSubjectLength {
		// Not a substring, which would keep all of subject in memory.
		key = strings.Clone(subject[:maxSubjectLength]) + "..." + strconv.FormatUint(maphash.String(seed, subject), 36)
	}
	r.mu.Lock()
	out := r.collect(now, false)
	k := r.kinds[kindName]
	if k == nil {
		if r.kinds == nil {
			r.kinds = map[string]*kind{}
		}
		k = &kind{subjects: map[string]*event{}}
		r.kinds[kindName] = k
	}
	e := k.subjects[key]
	if e == nil && k.hasRoom(now) {
		e = &event{subject: strconv.QuoteToASCII(key)}
		k.subjects[key] = e
	}
	note := "; further ones about it are only counted"
	if e == nil {
		e = &k.others
		e.subject = "others"
		note = "; so many have this problem that further ones are only counted together"
	}
	e.log, e.msg = log, msg
	if e.logged.IsZero() || now.Sub(e.logged) >= LogInterval {
		e.logged = now
		out = append(out, entry{log, msg + note, args})
	} else {
		e.count++
		if due := e.logged.Add(LogInterval); r.due.IsZero() || due.Before(r.due) {
			r.due = due
		}
	}
	r.mu.Unlock()
	write(out)
}

var seed = maphash.MakeSeed()

// hasRoom reports whether k can take another subject, if need be instead of
// one of which nothing has been heard for a LogInterval.
func (k *kind) hasRoom(now time.Time) bool {
	if len(k.subjects) < MaxSubjects {
		return true
	}
	for key, e := range k.subjects {
		if e.count == 0 && now.Sub(e.logged) >= LogInterval {
			delete(k.subjects, key)
			return true
		}
	}
	return false
}

// Flush logs how many events have only been counted. The next call of Log does
// that by itself for those that are due.
func (r *Events) Flush(now time.Time) {
	r.mu.Lock()
	out := r.collect(now, true)
	r.mu.Unlock()
	write(out)
}

// collect returns entries for the counted events that are due, or for all.
// r.mu must be held.
func (r *Events) collect(now time.Time, all bool) (out []entry) {
	if r.due.IsZero() || !all && now.Before(r.due) {
		return nil
	}
	r.due = time.Time{}
	add := func(kindName string, e *event) {
		if e.count == 0 {
			return
		}
		due := e.logged.Add(LogInterval)
		if !all && now.Before(due) {
			if r.due.IsZero() || due.Before(r.due) {
				r.due = due
			}
			return
		}
		out = append(out, entry{e.log, e.msg + "; this is about events that were only counted",
			[]any{"kind", kindName, "subject", e.subject, "count", e.count, "since", e.logged}})
		e.logged, e.count = now, 0
	}
	for name, k := range r.kinds {
		for _, e := range k.subjects {
			add(name, e)
		}
		add(name, &k.others)
	}
	return out
}

func write(entries []entry) {
	for _, e := range entries {
		e.log(e.msg, e.args...)
	}
}
