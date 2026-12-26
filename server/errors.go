package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/soap"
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
func backendErrorFault(err error) *soap.Fault {
	code := backend.ErrorCodeFor(err)
	return fault(code, xmlda.StandardErrorText(code))
}

// backendFailed answers a request whose backend call failed as a whole.
// The client gets the generic text of the mapped code (backendErrorFault),
// so the log is where the cause can be found, and the only place.
func (h *Handler) backendFailed(w http.ResponseWriter, version soap.Version, opName string, err error) {
	h.noteBackendFailure(opName, err)
	writeFault(w, version, backendErrorFault(err))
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

// soapClientFault is a plain SOAP-standard fault (namespace soap.NS11,
// this library always emits SOAP 1.1 — testing-strategy.md), used for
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

// mustUnderstandFault is SOAP 1.1 §4.4's own fault code for a header
// block the recipient was told it had to understand and does not. It is
// not an OPC XML-DA condition — nothing about the operation failed — so
// it carries the SOAP namespace, like soapClientFault.
func mustUnderstandFault(err *soap.MustUnderstandError) *soap.Fault {
	return &soap.Fault{
		Code: soap.QName{Space: soap.NS11, Local: "MustUnderstand"},
		Text: err.Error(),
	}
}

// requestDecodeFault builds the fault for bucket 3 of
// xmlda.IdentifyOperation's documented failure model: the operation was
// recognized, but decoding its typed request body failed (e.g. an
// invalid dateTime). This text is about the client's own malformed
// input, not a server secret, so including the underlying parse error is
// appropriate here (mirrors the real-world fault text observed in
// testdata/faults/fault_soap12_invalid_datetime.response.xml).
func requestDecodeFault(opName string, err error) *soap.Fault {
	// A mustUnderstand header block is not a malformed request — the
	// document is fine, the server just cannot honor what it promises —
	// and SOAP gives it its own fault code (§4.2.3, §4.4).
	var mu *soap.MustUnderstandError
	if errors.As(err, &mu) {
		return mustUnderstandFault(mu)
	}
	return soapClientFault("invalid " + opName + " request: " + err.Error())
}

// limitExceededFault builds the fault for a request that exceeds a
// configured Config limit (REQ-LIMITS-001; these limits are
// implementation policy, not spec-mandated — ADR-011). E_OUTOFMEMORY is
// the closest standard code for "the server declines due to a resource
// policy."
func limitExceededFault(text string) *soap.Fault {
	return fault(xmlda.ErrOutOfMemory, text)
}

// overloadFault builds the fault for a request in excess of the limit on
// concurrent ones; kind is "" or the operation that has its own, followed by
// a space.
//
// E_BUSY would be the wrong code in spite of its name: it is defined as "The
// server is currently processing another polled refresh for one or more of
// the subscriptions" (§3.1.9, p.37), which a client answers by waiting for
// its own other request to end. E_OUTOFMEMORY is what this server answers
// at every other limit, and a fault of every operation.
func overloadFault(kind string, limit int) *soap.Fault {
	return limitExceededFault(fmt.Sprintf(
		"the server is already processing the %d %srequests it is configured to process at a time; try again later", limit, kind))
}
