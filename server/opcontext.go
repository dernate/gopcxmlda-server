package server

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/internal/wire"
)

// opContext carries the per-request facts every operation handler needs
// but cannot derive for itself: when the request was received, and the
// server status ServeHTTP already fetched to evaluate
// Config.RequiresFault.
//
// It exists so RcvTime, ReplyTime, RevisedLocaleID and ServerState are
// assembled in exactly one place (replyBase) for all eight operations,
// rather than being re-derived — and previously derived inconsistently —
// in each handler.
type opContext struct {
	// rcvTime is when the request was received, captured before any
	// backend call. REQ-TIME: ReplyBase.RcvTime means the receipt time,
	// not "some time during processing".
	rcvTime time.Time
	// status is the server status as of this request.
	status backend.ServerStatus
}

// replyBase builds the operation's "…Result" element. ReplyTime is taken
// at call time — immediately before the response is encoded — so it
// genuinely differs from rcvTime by the request's processing duration,
// which is the only reason the specification carries both.
func (h *Handler) replyBase(oc opContext, clientRequestHandle string, req localized) wire.ReplyBase {
	revised := localeFor(req, oc.status.SupportedLocaleIDs)
	return wire.ReplyBase{
		RcvTime:             oc.rcvTime,
		ReplyTime:           h.clk.Now(),
		ClientRequestHandle: clientRequestHandle,
		RevisedLocaleID:     revised,
		RevisedToInvariant:  revisedToInvariant(req, revised, oc.status.SupportedLocaleIDs),
		ServerState:         oc.status.State,
	}
}

// localized is a request that can name a locale. ok tells LocaleID="" from no
// LocaleID.
type localized interface {
	RequestedLocaleID() (id string, ok bool)
}

// withLocale returns ctx for the backend calls made to answer req.
func (oc opContext) withLocale(ctx context.Context, req localized) context.Context {
	if id, ok := req.RequestedLocaleID(); ok {
		ctx = backend.ContextWithRequestedLocale(ctx, id)
	}
	supported := oc.status.SupportedLocaleIDs
	if len(supported) == 0 {
		return ctx
	}
	return backend.ContextWithLocale(ctx, localeFor(req, supported))
}

// localeFor is reviseLocale for a request that may ask for the invariant
// locale, whose ID is the empty string (§2.4, p.11): "Clients that specify the
// invariant locale (i.e. an empty string) are requesting a culture insensitive
// format". A server that does not list it answers in its default locale, as
// for every other one it does not support.
func localeFor(req localized, supported []string) string {
	id, ok := req.RequestedLocaleID()
	if ok && id == "" && slices.Contains(supported, "") {
		return ""
	}
	return reviseLocale(id, supported)
}

// revisedToInvariant reports whether a client that requested another locale
// gets the invariant one: "In all cases the server should set the
// RevisedLocaleID … to indicate what locale was actually used if it differs
// from the requested locale" (§2.4, p.11). revised is also empty if the
// backend declares no locales at all; then there is nothing to say.
func revisedToInvariant(req localized, revised string, supported []string) bool {
	id, _ := req.RequestedLocaleID()
	return id != "" && revised == "" && len(supported) > 0
}

// reviseLocale resolves the locale the server will actually report having
// used. RevisedLocaleID is specified as exactly that — the locale used,
// not an echo of the request — so a requested locale the backend does not
// support must not be reflected back as though it had been honored.
//
// Matching is case-insensitive because locale IDs are conventionally
// written with an uppercase region subtag ("de-DE") but are not
// case-sensitive identifiers; the server's own spelling from
// SupportedLocaleIDs is what gets reported, so the client sees the
// canonical form. An unsupported (or empty) request falls back to the
// backend's first supported locale — its default — or to "" if the
// backend declared none, in which case ReplyBase omits the attribute
// entirely rather than asserting a locale that does not exist.
func reviseLocale(requested string, supported []string) string {
	if len(supported) == 0 {
		return ""
	}
	// Without a LocaleID the server "must return its default locale" (§2.4,
	// p.11), also if it supports the invariant locale "", see localeFor.
	if requested == "" {
		return supported[0]
	}
	for _, s := range supported {
		if strings.EqualFold(requested, s) {
			return s
		}
	}
	// §2.4's intermediate step, which jumping straight to the default
	// skipped: drop the country subtag and try the language alone. A
	// client asking for de-AT against a server offering ["en-US", "de"]
	// was answered in English, although the server speaks its language —
	// and RevisedLocaleID then reported en-US, so the client could not
	// even tell it had been misunderstood. Both a bare language match
	// ("de") and another region of the same language ("de-DE") are far
	// closer to what was asked for than the default is.
	// The language subtag, whether or not a country followed it: a client
	// may equally ask for "de-AT" or plain "de", and both should reach a
	// server offering "de-DE".
	if lang, _, _ := strings.Cut(requested, "-"); lang != "" {
		for _, s := range supported {
			if strings.EqualFold(lang, s) {
				return s
			}
		}
		for _, s := range supported {
			if sLang, _, _ := strings.Cut(s, "-"); strings.EqualFold(lang, sLang) {
				return s
			}
		}
	}
	return supported[0]
}
