package server

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"unicode/utf8"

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
func (h *Handler) rejectOverlong(w http.ResponseWriter, doc *xmlda.Document, opName string, fields ...clientString) bool {
	for _, f := range fields {
		if h.identifierFits(f.value) {
			continue
		}
		code := f.code
		if code.IsZero() {
			code = xmlda.ErrOutOfMemory
		}
		h.metrics.IncRequestError(opName, "limit_exceeded")
		writeFault(w, soapVersion(doc), fault(code, h.overlongText(f.field)))
		return true
	}
	return false
}

// rejectOverlongOptions is rejectOverlong for the operations that carry a
// RequestOptions element: its two strings plus any others given.
func (h *Handler) rejectOverlongOptions(w http.ResponseWriter, doc *xmlda.Document, opName string, opts xmlda.RequestOptions, more ...clientString) bool {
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
func (h *Handler) itemIdentifierError(itemName string, itemPath *string, clientItemHandle string) error {
	switch {
	case !h.identifierFits(itemName):
		return h.overlongItemField("ItemName", xmlda.ErrInvalidItemName)
	case !h.identifierFits(deref(itemPath)):
		return h.overlongItemField("ItemPath", xmlda.ErrInvalidItemPath)
	case !h.identifierFits(clientItemHandle):
		return h.overlongItemField("ClientItemHandle", xmlda.ErrOutOfMemory)
	}
	return nil
}

func (h *Handler) overlongItemField(field string, code xmlda.ErrorCode) error {
	return &xmlda.ItemDecodeError{Field: field, Code: code, Err: errors.New(h.overlongText(field))}
}

func (h *Handler) overlongText(field string) string {
	return fmt.Sprintf("%s is longer than the %d bytes this server accepts", field, h.cfg.MaxIdentifierLength)
}

// identifierFits checks s against Config.MaxIdentifierLength; negative
// means unlimited (see checkItemCount on why zero does not reach here).
func (h *Handler) identifierFits(s string) bool {
	return h.cfg.MaxIdentifierLength <= 0 || len(s) <= h.cfg.MaxIdentifierLength
}

// propertyNameStrings lists the requested property names for
// rejectOverlong. An unknown name is repeated for every item or element
// of the reply, so it is a request-level string, not one item's.
func propertyNameStrings(names []xmlda.QName) []clientString {
	out := make([]clientString, 0, 2*len(names))
	for _, n := range names {
		out = append(out,
			clientString{field: "PropertyNames", value: n.Local},
			clientString{field: "PropertyNames namespace", value: n.Space})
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
	buf      bytes.Buffer
	limit    int64
	exceeded bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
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
