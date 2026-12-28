package server

import (
	"strconv"
	"strings"
	"unicode/utf8"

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

// impossibleCode is for the DiagnosticInfo of an item whose code was replaced
// by sendableCode.
const impossibleCode = "the server's result code for the item cannot be represented"

// sendableCode returns the result code to send for code, which comes from the
// backend or the application: code itself, unless it cannot be a qualified name
// in a reply. Then it is E_FAIL, or none if code is one of success, because the
// value next to that is of use, and the item is written or subscribed: a client
// told otherwise would write it again, or not cancel the subscription. That is
// logged, and replaced says so.
//
// A strict parser does not accept a namespace that is no URI, and a name with a
// blank is no xs:QName, and either costs all the other items their reply too.
// That is so for a namespace with U+FFFD or a } as well. In the name U+FFFD is possible, so there it is as in logAlteredText.
//
// field and subject are those of logAlteredText.
func (h *Handler) sendableCode(field, subject string, code xmlda.ErrorCode) (sendable xmlda.ErrorCode, replaced bool) {
	if code.IsZero() {
		return code, false
	}
	if isPossibleCode(code) {
		h.logAlteredText(field, subject, code.Local)
		return code, false
	}
	problem := "a result code of the backend has a name that is not possible in XML, or a namespace that is not a URI; reporting E_FAIL instead"
	sendable = xmlda.ErrFail
	if code.IsSuccess() {
		problem = "a result code of the backend has a name that is not possible in XML, or a namespace that is not a URI; reporting success without a code"
		sendable = xmlda.ErrorCode{}
	}
	h.logItemProblem(h.log.Error, "code: "+field, subject, problem, "field", field, "of", quotedName(subject),
		"namespace", quotedName(code.Space), "name", quotedName(code.Local))
	return sendable, true
}

// sendableFaultCode is sendableCode for the code of a fault, which needs one.
func (h *Handler) sendableFaultCode(opName string, code xmlda.ErrorCode) xmlda.ErrorCode {
	code, replaced := h.sendableCode("fault code", opName, code)
	if replaced {
		return xmlda.ErrFail
	}
	return code
}

func isPossibleCode(code xmlda.ErrorCode) bool {
	sent := strings.Map(func(r rune) rune {
		if r == utf8.RuneError || !xmlda.ValidText(string(r)) {
			return '_' // for U+FFFD, which CheckEncodable does not take for part of a name
		}
		return r
	}, code.Local)
	// The namespace of xml: is one that no other prefix may be bound to, as a
	// fault does (Namespaces in XML 1.0 §3), and it defines no code.
	return code.Space != "http://www.w3.org/XML/1998/namespace" &&
		xmlda.NewQNameValue(xmlda.QName{Space: code.Space, Local: sent}).CheckEncodable() == nil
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
