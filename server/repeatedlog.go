package server

import (
	"strconv"
	"sync"
	"time"

	"github.com/dernate/gopcxmlda-server/xmlda"
)

// repeatedLogInterval is how long after an entry about one kind of event the
// next one about it is written, if it still occurs.
const repeatedLogInterval = time.Hour

// logAlteredText tells the operator that a text from the backend or the
// application does not reach clients as it is, because XML cannot contain it:
// the encoder replaces what is not possible by U+FFFD. Unlike a value, such a
// text has no result code of its own to report that with. A name altered this
// way cannot be used to address the item.
//
// field is the kind of text, one of a fixed set, and subject the name of what
// it belongs to. The text itself is not logged, only its length: it can
// contain process data. As one backend tends to do this for all of its names
// and in every reply, there is one entry for the first text of a kind and
// then at most one per repeatedLogInterval, with the number since.
func (h *Handler) logAlteredText(field, subject, text string) {
	if xmlda.ValidText(text) {
		return
	}
	since, due := h.alteredTexts.add(field, h.clk.Now(), repeatedLogInterval)
	if !due {
		return
	}
	h.log.Error("a text from the backend is not valid in XML; clients get it with U+FFFD in place of some characters "+
		"(further ones are only counted; see xmlda.ValidText)",
		"field", field, "of", quotedName(subject), "bytes", len(text), "textsSinceLastEntry", since)
}

// logAlteredCode is logAlteredText for a result code, which is a qualified
// name.
func (h *Handler) logAlteredCode(field, subject string, code xmlda.ErrorCode) {
	h.logAlteredText(field, subject, code.Local)
	h.logAlteredText(field, subject, code.Space)
}

// logDoubtfulCharset tells the operator about a client whose Content-Type
// header names another encoding than it uses. The header decides, so the
// request is served, but names with other characters than ASCII do not mean
// what the client wanted, and all it sees is that there is no such item.
func (h *Handler) logDoubtfulCharset(doc *xmlda.Document) {
	charset := doc.DoubtfulCharset()
	if charset == "" {
		return
	}
	if since, due := h.doubtfulCharsets.add(charset, h.clk.Now(), repeatedLogInterval); due {
		h.log.Warn("a request was read in the encoding its Content-Type header names, but seems to be in another one; "+
			"names in it will not match (further ones are only counted)",
			"charset", charset, "requestsSinceLastEntry", since)
	}
}

// quotedName returns a name for the log, without what a log cannot show.
func quotedName(name string) string {
	const limit = 200
	if len(name) > limit {
		return strconv.QuoteToASCII(name[:limit]) + "..."
	}
	return strconv.QuoteToASCII(name)
}

// repeatedEvents counts events that would otherwise flood the log, by kind.
// The kinds must come from a fixed set, as they are never forgotten.
type repeatedEvents struct {
	mu    sync.Mutex
	kinds map[string]*repeatedEvent
}

type repeatedEvent struct {
	logged time.Time
	count  int // since then
}

// add counts one event of kind. due reports whether to log it: whether it is
// the first, or at least interval after the last one that was. since is then
// the number of events after that one, this one included.
func (r *repeatedEvents) add(kind string, now time.Time, interval time.Duration) (since int, due bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	e, known := r.kinds[kind]
	if !known {
		if r.kinds == nil {
			r.kinds = map[string]*repeatedEvent{}
		}
		e = &repeatedEvent{}
		r.kinds[kind] = e
	}
	e.count++
	if known && now.Sub(e.logged) < interval {
		return 0, false
	}
	since = e.count
	e.logged, e.count = now, 0
	return since, true
}
