package server

import (
	"context"
	"errors"
	"net/http"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/internal/soap"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// toSoapQName converts an xmlda.ErrorCode to the package-local soap.QName
// soap.Fault needs — see docs/architecture/package-structure.md for why
// soap cannot import xmlda directly.
func toSoapQName(c xmlda.ErrorCode) soap.QName {
	return soap.QName{Space: c.Space, Local: c.Local}
}

// fault builds a soap.Fault from an xmlda.ErrorCode and text. The text may be
// the standard one of the code, for which writeFault puts the localized one,
// or say what exactly is wrong; see faultWriter.localize.
func fault(code xmlda.ErrorCode, text string) *soap.Fault {
	return &soap.Fault{Code: toSoapQName(code), Text: text}
}

// sendersFault marks f as the fault of the message, which is "not to be resent
// without change" (SOAP 1.2 Part 1, §5.4.6). It is for faults whose cause says
// so although the code does not; see isSenderFault. SOAP 1.1 has no place for
// it beside an OPC code.
func sendersFault(f *soap.Fault) *soap.Fault {
	f.Sender = true
	return f
}

// backendErrorFault maps a whole-operation error from a backend call (or
// from subscription.Manager, which surfaces the same kind of plain Go
// errors for whole-operation failures) to a soap.Fault, per ADR-005.
//
// The error-to-code mapping itself lives in backend.ErrorCodeFor, because
// the subscription engine needs the identical mapping for the per-item
// ResultID of an asynchronously-failing subscribed item; keeping one copy
// is what stops the two from drifting. Internal error text is never
// included verbatim — only the description matching the resolved code
// (faultWriter) — so backend implementation details never reach a client
// (docs/specification/error-mapping.md).
func (h *Handler) backendErrorFault(opName string, err error) *soap.Fault {
	code := h.sendableFaultCode(opName, backend.ErrorCodeFor(err))
	return fault(code, xmlda.StandardErrorText(code))
}

// backendFailed answers a request whose backend call failed as a whole.
// The client gets the generic text of the mapped code (backendErrorFault),
// so the log is where the cause can be found, and the only place.
func (h *Handler) backendFailed(w http.ResponseWriter, version soap.Version, opName string, err error) {
	h.noteBackendFailure(opName, err)
	h.noteCode(backend.ErrorCodeFor(err))
	writeFault(w, version, h.backendErrorFault(opName, err))
}

// browseRefusals are the codes a backend answers a Browse with that names
// something it does not have or cannot use (§3.8.2, p.74), with the reason
// that telemetry.Metrics gets.
var browseRefusals = map[xmlda.ErrorCode]string{
	xmlda.ErrInvalidContinuationPoint: "invalid_continuation_point",
	xmlda.ErrInvalidFilter:            "invalid_filter",
	xmlda.ErrInvalidItemName:          "invalid_item",
	xmlda.ErrInvalidItemPath:          "invalid_item",
	xmlda.ErrUnknownItemName:          "unknown_item",
	xmlda.ErrUnknownItemPath:          "unknown_item",
}

// browseFailed is backendFailed for Browse, whose errors include those of the
// client. They are no problem of this server, and a client can cause any
// number of them.
func (h *Handler) browseFailed(w http.ResponseWriter, version soap.Version, err error) {
	reason, ok := browseRefusals[backend.ErrorCodeFor(err)]
	if !ok {
		h.backendFailed(w, version, "Browse", err)
		return
	}
	h.log.Debug("the backend refused a Browse", "reason", reason, "error", err.Error())
	h.metrics.IncRequestError("Browse", reason)
	writeFault(w, version, h.backendErrorFault("Browse", err))
}

// noteBackendFailure logs and counts the failure of a backend call.
func (h *Handler) noteBackendFailure(opName string, err error) {
	reason := "backend_error"
	switch {
	case errors.Is(err, errBackendPanicked):
		reason = "panic" // already logged, with its stack
	case errors.Is(err, context.Canceled):
		// The client hung up; the backend merely noticed.
		h.log.Debug("backend call abandoned", "operation", opName, "error", err.Error())
	default:
		h.log.Error("backend call failed", "operation", opName, "error", err.Error())
	}
	h.metrics.IncRequestError(opName, reason)
}

// checkedResults returns the backend's results for want items, or, if
// their number is wrong, E_FAIL for every one of them.
//
// Read, Write and GetProperties match results to items by position alone
// (backend.Result). With one missing or one too many, it is unknowable
// from which position on they are shifted, and using those that are there
// can deliver one item's value, of good quality, as another's. For a
// Write the server cannot tell what was carried out, which is what E_FAIL
// ("Unspecified error", §3.1.9) leaves open.
func checkedResults[T any](h *Handler, opName string, results []backend.Result[T], want int) []backend.Result[T] {
	if len(results) == want {
		return results
	}
	h.log.Error("backend returned the wrong number of results; failing every item of the call",
		"operation", opName, "requested", want, "returned", len(results))
	failed := make([]backend.Result[T], want)
	for i := range failed {
		failed[i].ResultID = xmlda.ErrFail
	}
	return failed
}

// soapClientFault is a plain SOAP-standard fault (in the terms of SOAP 1.1;
// package soap writes it as env:Sender in SOAP 1.2), used for
// transport/decode-level failures that are the client's own malformed
// input rather than an OPC XML-DA condition: matches the real-world
// fault_soap11_xml_syntax_error.response.xml (SOAP-ENV:Client) and
// fault_soap12_invalid_datetime.response.xml (soap:Sender, SOAP 1.2's
// equivalent) shapes — see docs/specification/error-mapping.md's note
// that transport-level failures use a zero-XML-DA-namespace code, not an
// xmlda.ErrorCode. A Fault with a zero Code marshals to an empty,
// non-conformant <faultcode> element, so one must always be set.
func soapClientFault(text string) *soap.Fault {
	return &soap.Fault{Code: soap.QName{Space: soap.NS11, Local: "Client"}, Text: text}
}

// versionMismatchFault answers an Envelope whose namespace is that of no
// version of SOAP this server speaks (SOAP 1.1 §4.4; SOAP 1.2 Part 1, §5.4.7).
// It is written in the version that the Content-Type suggests, since the
// envelope does not say.
func versionMismatchFault() *soap.Fault {
	return &soap.Fault{Code: soap.QName{Space: soap.NS11, Local: "VersionMismatch"},
		Text: "the namespace of the Envelope is neither that of SOAP 1.1 nor that of SOAP 1.2"}
}

// mustUnderstandFault is SOAP 1.1 §4.4's own fault code for a header
// block the recipient was told it had to understand and does not. It is
// not an OPC XML-DA condition — nothing about the operation failed — so
// it carries the SOAP namespace, like soapClientFault.
func mustUnderstandFault(err *soap.MustUnderstandError) *soap.Fault {
	return &soap.Fault{
		Code:          soap.QName{Space: soap.NS11, Local: "MustUnderstand"},
		Text:          wire.ClientErrorText(err),
		NotUnderstood: err,
	}
}

// requestDecodeFault builds the fault for bucket 3 of
// wire.IdentifyOperation's documented failure model: the operation was
// recognized, but decoding its typed request body failed (e.g. an
// invalid dateTime). This text is about the client's own malformed
// input, not a server secret, so telling it what is wrong there is
// appropriate (mirrors the real-world fault text observed in
// testdata/faults/fault_soap12_invalid_datetime.response.xml).
func (h *Handler) requestDecodeFault(opName string, err error) *soap.Fault {
	// A mustUnderstand header block is not a malformed request — the
	// document is fine, the server just cannot honor what it promises —
	// and SOAP gives it its own fault code (§4.2.3, §4.4).
	var mu *soap.MustUnderstandError
	if errors.As(err, &mu) {
		h.logUnreadable(opName, err)
		return mustUnderstandFault(mu)
	}
	return h.unreadableFault(opName, "invalid "+opName+" request: ", err)
}

// unreadableFault answers a request that could not be read. The client is
// told in its own terms (wire.ClientErrorText); the error as it is goes to
// the log.
func (h *Handler) unreadableFault(opName, intro string, err error) *soap.Fault {
	h.logUnreadable(opName, err)
	return soapClientFault(intro + wire.ClientErrorText(err))
}

func (h *Handler) logUnreadable(opName string, err error) {
	h.log.Warn("the request could not be read", "operation", opName, "error", truncateText(err.Error(), maxFaultTextLen))
}

// limitExceededFault builds the fault for a request that exceeds a
// configured Config limit (REQ-LIMITS-001; these limits are
// implementation policy, not spec-mandated — ADR-011). E_OUTOFMEMORY is
// the closest standard code for "the server declines due to a resource
// policy."
func limitExceededFault(text string) *soap.Fault {
	return fault(xmlda.ErrOutOfMemory, text)
}
