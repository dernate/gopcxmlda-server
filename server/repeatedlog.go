package server

import (
	"strconv"

	"github.com/dernate/gopcxmlda-server/xmlda"
)

// logItemProblem logs what the backend did wrong for one of many items or
// properties, or a client for one of many connections. That tends to happen
// for all of them and again and again, so there is one entry for the first of
// a kind, which comes from a fixed set, and then at most one per
// repeated.LogInterval, with the number since.
func (h *Handler) logItemProblem(log func(msg string, args ...any), kind, msg string, args ...any) {
	if since, due := h.itemProblems.Add(kind, h.clk.Now()); due {
		log(msg+" (further ones are only counted)", append(args, "sinceLastEntry", since)...)
	}
}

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
// then at most one per repeated.LogInterval, with the number since.
func (h *Handler) logAlteredText(field, subject, text string) {
	if xmlda.ValidText(text) {
		return
	}
	since, due := h.alteredTexts.Add(field, h.clk.Now())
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
	if since, due := h.doubtfulCharsets.Add(charset, h.clk.Now()); due {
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
