package server

import (
	"strconv"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/internal/repeated"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// logItemProblem logs what the backend did wrong for one of many items or
// properties, or a client for one of many connections. That tends to happen
// for all of them and again and again, so entries are limited for each kind,
// which comes from a fixed set, and each subject; see repeated.Events.
func (h *Handler) logItemProblem(log repeated.LogFunc, kind, subject, msg string, args ...any) {
	h.problems.Log(h.clk.Now(), log, kind, subject, msg, args...)
}

// subjectOf returns what tells ref from other items in repeated.Events.
func subjectOf(ref backend.ItemRef) string {
	if ref.ItemPath == "" {
		return ref.ItemName
	}
	return ref.ItemPath + " " + ref.ItemName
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
// and in every reply, entries are limited as for logItemProblem.
func (h *Handler) logAlteredText(field, subject, text string) {
	if xmlda.ValidText(text) {
		return
	}
	h.logItemProblem(h.log.Error, "text: "+field, subject, "a text from the backend is not valid in XML; clients get it with U+FFFD in place of some characters "+
		"(see xmlda.ValidText)", "field", field, "of", quotedName(subject), "bytes", len(text))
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
func (h *Handler) logDoubtfulCharset(doc *wire.Document) {
	if charset := doc.DoubtfulCharset(); charset != "" {
		h.logItemProblem(h.log.Warn, "charset", charset, "a request was read in the encoding its Content-Type header names, "+
			"but seems to be in another one; names in it will not match", "charset", charset)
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
