package server

import (
	"net/http"
	"strings"

	"github.com/dernate/gopcxmlda-server/soap"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// errorText resolves the text for a result code, in the response's Errors
// list as well as in a fault: from Config.ErrorText if the application
// supplied one, else the built-in English one. It is never blank, because
// "for each OPCError there will be a Text element" (§3.1.9, p.37).
func (h *Handler) errorText(code xmlda.ErrorCode, locale string) string {
	if h.cfg.ErrorText != nil {
		if text := h.cfg.ErrorText(code, locale); text != "" {
			return text
		}
	}
	return builtInText(code)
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

// maxLoggedCodes bounds what noteCode remembers and logs.
const maxLoggedCodes = 32

// noteCode logs, once for each code, a result code of the backend that has
// no namespace. Vendor codes "must be qualified with a vendor-specific
// namespace" (§3.1.9, p.38); a client takes one that is not for one of the
// OPC Foundation's. It is passed on as it is, since nobody but the backend
// knows what it was meant to be.
func (h *Handler) noteCode(code xmlda.ErrorCode) {
	if code.Space != "" || code.IsZero() {
		return
	}
	h.loggedCodesMu.Lock()
	defer h.loggedCodesMu.Unlock()
	if h.loggedCodes[code.Local] || len(h.loggedCodes) >= maxLoggedCodes {
		return
	}
	if h.loggedCodes == nil {
		h.loggedCodes = map[string]bool{}
	}
	h.loggedCodes[code.Local] = true
	h.log.Warn("the backend returned a result code without a namespace; clients will take it for one of OPC XML-DA's own",
		"code", code.Local)
}

// localeUsed returns the RevisedLocaleID for a response with these Errors:
// revised, the locale chosen for the request, unless their texts are not in
// it. RevisedLocaleID is there "to indicate what locale was actually used if
// it differs from the requested locale" (§2.4, p.11), and the built-in texts
// are English, whatever locales the backend says it supports.
//
// A request that names no locale is told the default one, which p.11
// requires without exception. One text in the revised locale is enough to
// call that the one used; the hook documents the built-in text as what to
// return for codes it does not cover.
func (h *Handler) localeUsed(oc opContext, requested, revised string, errs xmlda.Errors) string {
	if requested == "" || revised == "" || len(errs) == 0 || isEnglish(revised) {
		return revised
	}
	for _, e := range errs {
		if e.Text != builtInText(e.ID) {
			return revised
		}
	}
	for _, s := range oc.status.SupportedLocaleIDs {
		if isEnglish(s) {
			return s
		}
	}
	return "en"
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
	doc *xmlda.Document
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (w *faultWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// localize returns f with the text for its code. A text of its own that f
// has, naming the limit or the attribute it is about, is technical and in
// English; it is kept, behind the text from Config.ErrorText if there is one.
//
// It does not panic if Config.ErrorText does: the fault ServeHTTP answers a
// panic with comes through here too.
func (w *faultWriter) localize(f *soap.Fault) (localized *soap.Fault) {
	if f == nil || f.Code.Space == soap.NS11 || f.Code.Space == soap.NS12 {
		return f
	}
	defer func() {
		if rec := recover(); rec != nil {
			w.h.logPanic("Config.ErrorText", rec)
			localized = f
		}
	}()
	code := xmlda.ErrorCode{QName: xmlda.QName{Space: f.Code.Space, Local: f.Code.Local}}
	out := *f
	detail := f.Text
	if detail == xmlda.StandardErrorText(code) {
		detail = ""
	}
	switch text := w.h.errorText(code, w.locale()); {
	case detail == "":
		out.Text = text
	case text != builtInText(code):
		out.Text = text + " " + detail
	}
	return &out
}

// locale is the one to answer the request in, the server's default if the
// request names none or cannot be read, and "" if the server's locales are
// not known yet.
func (w *faultWriter) locale() string {
	var supported []string
	if known := w.h.locales.Load(); known != nil {
		supported = *known
	}
	if w.h.cfg.ErrorText == nil || w.doc == nil {
		return reviseLocale("", supported)
	}
	// LocaleID is an attribute of <Options> or, for the operations without
	// one, of the operation itself. What is wrong with the rest of the
	// request does not matter here, so neither does the error.
	var env struct {
		Body struct {
			Operation struct {
				LocaleID string `xml:"LocaleID,attr"`
				Options  struct {
					LocaleID string `xml:"LocaleID,attr"`
				}
			} `xml:",any"`
		}
	}
	_ = w.doc.Decode(&env)
	op := env.Body.Operation
	return reviseLocale(op.LocaleID+op.Options.LocaleID, supported)
}
