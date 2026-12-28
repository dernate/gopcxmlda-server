package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"unicode/utf8"
	"unique"

	"github.com/dernate/gopcxmlda-server/internal/soap"
	"github.com/dernate/gopcxmlda-server/internal/valuecheck"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// clientString is one string a client put into its request and that the
// server keeps, forwards or repeats, together with the fault to answer
// with when it is longer than Config.MaxIdentifierLength.
type clientString struct {
	// field names the attribute or element, for the fault text.
	field string
	value string
	// code is the whole-operation fault code; the zero code means
	// E_OUTOFMEMORY, which — unlike the item-related codes — is in the
	// "Faults" table of every operation (limitExceededFault).
	code xmlda.ErrorCode
}

// rejectOverlong answers the request with a fault, and reports true, if
// one of the given request-level strings exceeds
// Config.MaxIdentifierLength.
//
// It is for strings that belong to the request as a whole. That includes
// an ItemPath given on <ItemList> or on the operation element: it is
// inherited by every item (§3.1.1), so there is no single item whose
// ResultID could describe it, and repeating it per item is precisely what
// turned a 121 KB Read into a 500 MB response. §2.6 has an operation that
// fails entirely answered with a SOAP fault. A string that belongs to one
// item is that item's own condition instead — see itemIdentifierError.
func (h *Handler) rejectOverlong(w http.ResponseWriter, doc *wire.Document, opName string, fields ...clientString) bool {
	for _, f := range fields {
		if h.identifierFits(f.value) {
			continue
		}
		code := f.code
		if code.IsZero() {
			code = xmlda.ErrOutOfMemory
		}
		h.refuseOverlong(w, soapVersion(doc), opName, f.field, code)
		return true
	}
	return false
}

// refuseOverlong answers a request with a fault because field is longer
// than Config.MaxIdentifierLength. Every such answer to a whole request is
// given here, so that the client, the log and the metric are told the same
// no matter where the string was found.
func (h *Handler) refuseOverlong(w http.ResponseWriter, version soap.Version, opName, field string, code xmlda.ErrorCode) {
	h.metrics.IncRequestError(opName, "identifier_too_long")
	h.log.Warn("request refused by a configured limit", "operation", opName,
		"limit", "Config.MaxIdentifierLength", "value", h.cfg.MaxIdentifierLength, "field", field)
	writeFault(w, version, sendersFault(fault(code, h.overlongText(field))))
}

// refuseTooLarge answers a request larger than Config.MaxRequestBodyBytes,
// whether as it was sent or once decoded to UTF-8.
//
// It is a SOAP fault rather than a bare 413, because that is what a SOAP
// client can hand on to its application: SOAP 1.1 §6.2 has it look for a
// fault in a 500, while a 413 is a failure of the transport, like a wrong
// address. The code is that of the server's other limits (§3.1.9,
// "Ran out of memory"), and not Client: the request is well-formed, and
// another server might serve it.
func (h *Handler) refuseTooLarge(w http.ResponseWriter, version soap.Version) {
	h.metrics.IncRequestError("unknown", "request_too_large")
	h.log.Warn("request refused by a configured limit", "operation", "unknown",
		"limit", "Config.MaxRequestBodyBytes", "value", h.cfg.MaxRequestBodyBytes)
	writeFault(w, version, sendersFault(limitExceededFault(fmt.Sprintf(
		"the request is larger than the %d bytes this server is configured to accept", h.cfg.MaxRequestBodyBytes))))
}

// rejectOverlongOptions is rejectOverlong for the operations that carry a
// RequestOptions element: its two strings plus any others given.
func (h *Handler) rejectOverlongOptions(w http.ResponseWriter, doc *wire.Document, opName string, opts wire.RequestOptions, more ...clientString) bool {
	return h.rejectOverlong(w, doc, opName, append(more,
		clientString{field: "ClientRequestHandle", value: opts.ClientRequestHandle},
		clientString{field: "LocaleID", value: opts.LocaleID})...)
}

// itemIdentifierError reports, as the item's own condition, that one of
// the strings identifying a single request item exceeds
// Config.MaxIdentifierLength; nil if none does.
//
// itemPath is the ItemPath given on the item itself, not the effective
// one: an inherited path is the request's (see rejectOverlong). An
// over-long name or path does not conform to this server's syntax, which
// is what E_INVALIDITEMNAME and E_INVALIDITEMPATH mean (§3.1.9), and both
// are listed as item-level results of every operation using this. There
// is no such code for a ClientItemHandle; §2.6 names E_OUTOFMEMORY as its
// example of an item-level error, and it is what this library reports for
// every other limit.
// An over-long ReqType names no type this server can convert to, which is
// E_BADTYPE like any other such name (§3.1.3).
func (h *Handler) itemIdentifierError(itemName string, itemPath *string, clientItemHandle string, reqType *xmlda.QName) error {
	switch {
	case !h.identifierFits(itemName):
		return h.overlongItemField("ItemName", xmlda.ErrInvalidItemName)
	case !h.identifierFits(deref(itemPath)):
		return h.overlongItemField("ItemPath", xmlda.ErrInvalidItemPath)
	case !h.identifierFits(clientItemHandle):
		return h.overlongItemField("ClientItemHandle", xmlda.ErrOutOfMemory)
	case reqType != nil && !h.identifierFits(reqType.Local):
		return h.overlongItemField("ReqType", xmlda.ErrBadType)
	}
	return nil
}

// valueIdentifierError checks the names a <Value> to be written refers
// to: its xsi:type, those of nested elements, an xsd:QName it consists of,
// and the prefixes its content uses. They are identifiers rather than
// content. The content itself is not limited here; MaxRequestBodyBytes
// covers it.
func (h *Handler) valueIdentifierError(v *xmlda.Value) error {
	if v == nil || h.valueNamesFit(*v) {
		return nil
	}
	return h.overlongItemField("Value type", xmlda.ErrBadType)
}

func (h *Handler) valueNamesFit(v xmlda.Value) bool {
	if !h.identifierFits(v.TypeName().Local) {
		return false
	}
	// Not the accessors, whose copies would double what a written array takes.
	switch content := valuecheck.SharedContent(&v).(type) {
	case xmlda.RawValue:
		for prefix := range content.Namespaces {
			if !h.identifierFits(prefix) {
				return false
			}
		}
	case []xmlda.Value:
		for _, el := range content {
			if !h.valueNamesFit(el) {
				return false
			}
		}
	}
	if q, err := v.QNameValue(); err == nil && !h.identifierFits(q.Local) {
		return false
	}
	return true
}

// ownedQName returns a copy of q for a subscription to keep. A decoded
// name is a slice of the attribute value it was read from, and so would
// keep that alive: a megabyte of prefix or white space for a type name of
// three letters. Equal names share one copy, or each item of a request
// would have its own of a namespace that the request contains once.
//
// It goes through the whole name. typeNames avoids that for the next items.
func ownedQName(q *xmlda.QName) *xmlda.QName {
	if q == nil {
		return nil
	}
	return &xmlda.QName{Space: unique.Make(q.Space).Value(), Local: unique.Make(q.Local).Value()}
}

// typeNames gives the items of one request their ownedQName. Items usually
// all have the same type or none, and the decoder has a namespace in memory
// once, so telling that a name is the previous one again takes no time however
// long it is.
type typeNames struct{ last, owned *xmlda.QName }

func (n *typeNames) keep(q *xmlda.QName) *xmlda.QName {
	if q == nil {
		return nil
	}
	if n.last == nil || *q != *n.last {
		n.last, n.owned = q, ownedQName(q)
	}
	return n.owned
}

func (h *Handler) overlongItemField(field string, code xmlda.ErrorCode) error {
	return &wire.ItemDecodeError{Field: field, Code: code, Err: errors.New(h.overlongText(field))}
}

// logRefusedItems reports, in one line per request, how many of its items
// itemIdentifierError or valueIdentifierError refused. The request itself
// is served, so it does not count as a request error.
func (h *Handler) logRefusedItems(opName string, n int) {
	if n > 0 {
		h.log.Warn("items refused by a configured limit", "operation", opName,
			"limit", "Config.MaxIdentifierLength", "value", h.cfg.MaxIdentifierLength, "items", n)
	}
}

func (h *Handler) overlongText(field string) string {
	return fmt.Sprintf("%s is longer than the %d bytes this server is configured to accept", field, h.cfg.MaxIdentifierLength)
}

// identifierFits checks s against Config.MaxIdentifierLength. For a
// qualified name that is its local name: the limit on namespace names is
// enforced where the document is read (wire.DocumentLimits), for all of
// them. Negative
// means unlimited (see checkItemCount on why zero does not reach here).
func (h *Handler) identifierFits(s string) bool {
	return h.cfg.MaxIdentifierLength <= 0 || len(s) <= h.cfg.MaxIdentifierLength
}

// itemParamStrings lists the strings among the hierarchical parameters
// (§3.1.1) of a request or item list, for rejectOverlong.
func itemParamStrings(levels ...wire.ItemParams) []clientString {
	var out []clientString
	for _, p := range levels {
		out = append(out, clientString{field: "ItemPath", value: deref(p.ItemPath)})
		if p.ReqType != nil {
			out = append(out, clientString{field: "ReqType", value: p.ReqType.Local})
		}
	}
	return out
}

// propertyNameStrings lists the requested property names for
// rejectOverlong. An unknown name is repeated for every item or element
// of the reply, so it is a request-level string, not one item's.
func propertyNameStrings(names []xmlda.QName) []clientString {
	out := make([]clientString, 0, len(names))
	for _, n := range names {
		out = append(out, clientString{field: "PropertyNames", value: n.Local})
	}
	return out
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// errResponseTooLarge is what a limitedBuffer fails with once full.
var errResponseTooLarge = errors.New("server: response exceeds Config.MaxResponseBytes")

// limitedBuffer collects an encoded response and refuses to grow past
// limit bytes (<= 0: no limit), which stops the encoder at that point
// rather than after the whole document has been built.
type limitedBuffer struct {
	buf      responseBuffer
	limit    int64
	exceeded bool
	// by, if set, ends the encoding when its deadline passes.
	by context.Context
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.by != nil && timedOut(b.by) {
		return 0, errReplyTimedOut
	}
	if b.limit > 0 && int64(b.buf.Len())+int64(len(p)) > b.limit {
		b.exceeded = true
		return 0, errResponseTooLarge
	}
	return b.buf.Write(p)
}

// maxFaultTextLen bounds a fault's text. Some fault texts quote the
// client's own malformed input, which can be as large as the request body.
const maxFaultTextLen = 2048

// truncateText cuts s to at most limit bytes without splitting a rune.
func truncateText(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	const ellipsis = "..."
	cut := limit - len(ellipsis)
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + ellipsis
}
