package server

import (
	"net/http"
	"strings"
	"sync"

	"github.com/dernate/gopcxmlda-server/internal/soap"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// errorText resolves the text for a result code, in the response's Errors
// list as well as in a fault: from Config.ErrorText if the application
// supplied one, else the built-in English one. It is never blank, because
// "for each OPCError there will be a Text element" (§3.1.9, p.37).
func (h *Handler) errorText(code xmlda.ErrorCode, locale string) string {
	text, _ := h.textAndLanguage(code, locale)
	return text
}

// textAndLanguage is errorText with the language the text is in: locale if it
// comes from Config.ErrorText, which was asked for that one, and else "en".
func (h *Handler) textAndLanguage(code xmlda.ErrorCode, locale string) (text, lang string) {
	builtIn := builtInText(code)
	if text := h.hookText(code, locale); text != "" && text != builtIn {
		return text, locale
	}
	h.noteUntranslated(locale)
	return builtIn, "en"
}

// hookText returns what Config.ErrorText answers, and "" if there is none or
// it panics: a missing text must not change what a response reports, least of
// all that of a Write, which has taken effect by then.
func (h *Handler) hookText(code xmlda.ErrorCode, locale string) (text string) {
	if h.cfg.ErrorText == nil {
		return ""
	}
	defer func() {
		if rec := recover(); rec != nil {
			h.logPanic("Config.ErrorText", rec)
			text = ""
		}
	}()
	text = h.cfg.ErrorText(code, locale)
	h.logAlteredText("error text", code.Local, text)
	return text
}

// builtInText is the English text for code, whatever code it is.
func builtInText(code xmlda.ErrorCode) string {
	if text := xmlda.StandardErrorText(code); text != "" {
		return text
	}
	if code.IsSuccess() {
		return "The operation succeeded with a vendor-specific condition: " + code.Local + "."
	}
	return "A vendor-specific error occurred: " + code.Local + "."
}

// onceEach remembers for what something has been logged.
type onceEach struct {
	mu   sync.Mutex
	seen map[string]bool
}

// maxLogged bounds what an onceEach remembers and lets through; the keys come
// from the backend.
const maxLogged = 32

// first reports whether it is called with key for the first time.
func (o *onceEach) first(key string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.seen[key] || len(o.seen) >= maxLogged {
		return false
	}
	if o.seen == nil {
		o.seen = map[string]bool{}
	}
	o.seen[key] = true
	return true
}

// noteCode logs, once for each code, a result code of the backend that has
// no namespace. Vendor codes "must be qualified with a vendor-specific
// namespace" (§3.1.9, p.38); a client takes one that is not for one of the
// OPC Foundation's. It is passed on as it is, since nobody but the backend
// knows what it was meant to be.
func (h *Handler) noteCode(code xmlda.ErrorCode) {
	if code.Space == "" && !code.IsZero() && h.loggedCodes.first(code.Local) {
		h.log.Warn("the backend returned a result code without a namespace; clients will take it for one of OPC XML-DA's own",
			"code", code.Local)
	}
}

// noteUntranslated logs, once for each locale, that a built-in text goes out
// under a locale that is not English. RevisedLocaleID still names the locale,
// since that is the one negotiated for the request (§2.4, p.11), whose
// values the backend may well have localized.
func (h *Handler) noteUntranslated(locale string) {
	if locale != "" && locale != undetermined && !isEnglish(locale) && h.loggedLocales.first(locale) {
		h.log.Warn("the backend supports a locale that Config.ErrorText supplies no text for; error texts are sent in English",
			"locale", locale)
	}
}

// undetermined is the language tag for a language that is not known (BCP 47,
// RFC 5646 §4.1). Config.ErrorText gets it if the server's locales are not
// known, since "" is the ID of the invariant one.
const undetermined = "und"

// textLocale is localeFor for the texts of the answer to req.
func textLocale(req localized, supported []string) string {
	if len(supported) == 0 {
		return undetermined
	}
	return localeFor(req, supported)
}

func isEnglish(locale string) bool {
	lang, _, _ := strings.Cut(locale, "-")
	return strings.EqualFold(lang, "en")
}

// faultWriter gives every fault with an OPC XML-DA code its text, whoever
// writes it: "The XML-DA server should also return the error text for the
// LocaleID specified in the request" (§2.6, p.21). writeFault asks it.
//
// Being in one place, that also covers the faults raised before an operation
// has decoded its request, such as E_SERVERSTATE. The requested locale is
// looked up only when there is a fault to write.
type faultWriter struct {
	http.ResponseWriter
	h *Handler
	// doc is the request, nil until it has been read.
	doc *wire.Document
	// refused is what is known of a request that is no Document.
	refused *wire.DocumentError
	// unprocessed is the SOAP version of every fault while the request's
	// Envelope is not processed (faultVersion), and nil once it is.
	unprocessed *soap.Version
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (w *faultWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// localize returns f with the text for its code. A text of its own that f
// has, naming the limit or the attribute it is about, is technical and in
// English; it is kept, behind the text from Config.ErrorText if there is one.
func (w *faultWriter) localize(f *soap.Fault) *soap.Fault {
	if f == nil || f.Code.Space == soap.NS11 || f.Code.Space == soap.NS12 {
		return f
	}
	code := xmlda.ErrorCode{QName: xmlda.QName{Space: f.Code.Space, Local: f.Code.Local}}
	out := *f
	detail := f.Text
	if detail == xmlda.StandardErrorText(code) {
		detail = ""
	}
	switch text, lang := w.h.textAndLanguage(code, w.locale()); {
	case detail == "":
		out.Text, out.Lang = text, lang
	case text != builtInText(code):
		out.Text, out.Lang = text+" "+detail, lang
	}
	return &out
}

// localeID is a LocaleID that is there, if only blank.
type localeID string

func (id localeID) RequestedLocaleID() (string, bool) { return string(id), true }

// noLocaleID is a request without a LocaleID.
type noLocaleID struct{}

func (noLocaleID) RequestedLocaleID() (string, bool) { return "", false }

// locale is the one to answer the request in, the server's default if the
// request names none or cannot be read, and undetermined if the server's
// locales are not known yet.
func (w *faultWriter) locale() string {
	var supported []string
	if known := w.h.lastStatus.Load(); known != nil {
		supported = known.SupportedLocaleIDs
	}
	if w.refused != nil {
		return textLocale(w.refused, supported)
	}
	if w.h.cfg.ErrorText == nil || w.doc == nil {
		return textLocale(noLocaleID{}, supported)
	}
	// LocaleID is an attribute of <Options> or, for the operations without
	// one, of the operation itself. What is wrong with the rest of the
	// request does not matter here, so neither does the error.
	var env struct {
		Body struct {
			Operation struct {
				LocaleID *string `xml:"LocaleID,attr"`
				Options  struct {
					LocaleID *string `xml:"LocaleID,attr"`
				}
			} `xml:",any"`
		}
	}
	_ = w.doc.Decode(&env)
	op := env.Body.Operation
	for _, id := range []*string{op.LocaleID, op.Options.LocaleID} {
		if id != nil {
			return textLocale(localeID(*id), supported)
		}
	}
	return textLocale(noLocaleID{}, supported)
}
