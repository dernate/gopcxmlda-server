package server

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/internal/soap"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

func (h *Handler) handleBrowse(ctx context.Context, w http.ResponseWriter, doc *wire.Document, oc opContext) {
	var env soap.Envelope[wire.BrowseRequest]
	if err := doc.Decode(&env); err != nil {
		h.metrics.IncRequestError("Browse", "parse")
		writeFault(w, soapVersion(doc), h.requestDecodeFault("Browse", err))
		return
	}
	req := env.Body.Content
	ctx = oc.withLocale(ctx, req)

	if h.backend.Browser == nil {
		h.metrics.IncRequestError("Browse", "not_supported")
		writeFault(w, soapVersion(doc), fault(xmlda.ErrNotSupported, "Browse is not supported by this server"))
		return
	}

	// BrowseFilter is an enumeration in the schema, and E_INVALIDFILTER is
	// the specification's code for a value outside it. Forwarding an
	// unrecognized filter to the backend instead left it to guess, with no
	// vocabulary to say the request made no sense. (An absent attribute is
	// not this case: wire.BrowseRequest.UnmarshalXML substitutes the
	// schema's own default of "all".)
	if !req.BrowseFilter.IsValid() {
		h.metrics.IncRequestError("Browse", "invalid_filter")
		writeFault(w, soapVersion(doc), fault(xmlda.ErrInvalidFilter, xmlda.StandardErrorText(xmlda.ErrInvalidFilter)))
		return
	}

	backendCursor, ok := h.parseContinuationToken(req.ContinuationPoint, *req)
	if !ok {
		h.metrics.IncRequestError("Browse", "invalid_continuation_point")
		writeFault(w, soapVersion(doc), fault(xmlda.ErrInvalidContinuationPoint, xmlda.StandardErrorText(xmlda.ErrInvalidContinuationPoint)))
		return
	}

	if !h.checkItemCount(len(req.PropertyNames)) {
		h.metrics.IncRequestError("Browse", "limit_exceeded")
		writeFault(w, soapVersion(doc), sendersFault(limitExceededFault("too many property names in one Browse request")))
		return
	}
	// Unlike Read, Write and Subscribe, Browse addresses one item with the
	// whole request, and §3.8.2 lists the two item codes among its faults.
	if h.rejectOverlong(w, doc, "Browse", append(propertyNameStrings(req.PropertyNames),
		clientString{field: "ItemName", value: req.ItemName, code: xmlda.ErrInvalidItemName},
		clientString{field: "ItemPath", value: deref(req.ItemPath), code: xmlda.ErrInvalidItemPath},
		clientString{field: "ClientRequestHandle", value: req.ClientRequestHandle},
		clientString{field: "LocaleID", value: req.LocaleID})...) {
		return
	}

	ref := backend.ItemRef{ItemName: req.ItemName}
	if req.ItemPath != nil {
		ref.ItemPath = *req.ItemPath
	}

	// Browse is the one operation whose response size the client can
	// leave unbounded (MaxElementsReturned=0 means "no limit"), and the
	// whole response is assembled in memory before a byte goes out. Clamp
	// the client's request to the server's own ceiling before the backend
	// call, and enforce it again afterwards for a backend that ignores it.
	maxElements := h.cfg.MaxBrowseElements
	requested := int(req.MaxElementsReturned) // negative or 0 both mean "no client limit"
	if requested > 0 && (maxElements <= 0 || requested < maxElements) {
		maxElements = requested
	}
	// PropertyNames multiplies with the elements: 1000 names on 5000
	// elements are five million properties. GetProperties refuses such a
	// product; here a smaller page does the job without refusing anything,
	// since §3.8.1 lets the server return a continuation point "at a value
	// less than MaxElementsReturned". The budget is a full page on which
	// every element carries every standard property, so only a request for
	// more names than that is affected.
	names := requestedProperties(req.ReturnAllProperties, req.PropertyNames)
	if h.cfg.MaxBrowseElements > 0 && len(names) > len(standardPropertyNames) {
		page := max(1, h.cfg.MaxBrowseElements*len(standardPropertyNames)/len(names))
		maxElements = min(maxElements, page)
	}

	breq := backend.BrowseRequest{
		Ref:                  ref,
		ContinuationPoint:    backendCursor,
		MaxElementsReturned:  maxElements,
		Filter:               req.BrowseFilter,
		ElementNameFilter:    req.ElementNameFilter,
		VendorFilter:         req.VendorFilter,
		ReturnAllProperties:  req.ReturnAllProperties,
		ReturnPropertyValues: req.ReturnPropertyValues,
		PropertyNames:        slices.Clone(names), // needed again below
	}
	bres, err := observeBackend(ctx, h, "Browse", h.cfg.BackendTimeout, func(ctx context.Context) (backend.BrowseResult, error) {
		return h.backend.Browser.Browse(ctx, breq)
	})
	if err != nil {
		h.browseFailed(w, soapVersion(doc), err)
		return
	}

	// A cursor exists to fetch the rest, so there is one, whatever the
	// backend's own flag says.
	cursor := bres.ContinuationPoint
	moreElements := bres.MoreElements || cursor != ""

	// A backend that returned more than it was asked for is truncated here
	// rather than trusted ("Server must not return any more elements than
	// this value", §3.8.1), or the ceiling above would be advisory only.
	// Its cursor goes with the surplus: it points behind everything the
	// backend returned, so continuing there would skip the elements cut
	// off here without the client ever knowing. MoreElements without a
	// continuation point is the reply of a server that cannot page — the
	// client learns that the result is incomplete and can narrow its
	// filter or raise its limit.
	if returned := len(bres.Elements); maxElements > 0 && returned > maxElements {
		bres.Elements = bres.Elements[:maxElements]
		moreElements = true
		cursor = ""
		h.log.Error("backend returned more Browse elements than requested; the surplus is unreachable for the client — "+
			"honor BrowseRequest.MaxElementsReturned and return a cursor when more elements remain",
			"requested", maxElements, "returned", returned)
	}

	includeValues := req.ReturnPropertyValues
	values := h.newReplyValues(ctx, w)
	elements := make([]wire.BrowseElement, len(bres.Elements))
	// Every per-property condition a returned element carries needs an
	// Errors entry, exactly as Read/Write/GetProperties produce for their
	// own items: §3.8.2 gives BrowseResponse an Errors list, and this
	// handler was the only one of the six that never filled it — so a
	// property that failed to read (E_INVALIDPID, E_ACCESS_DENIED) arrived
	// with a ResultID and no text, in a response a client reads as
	// error-free.
	var codes []xmlda.ErrorCode
	for i, el := range bres.Elements {
		be := wire.BrowseElement{Name: el.Name, IsItem: el.IsItem, HasChildren: el.HasChildren}
		if el.Ref != nil {
			be.ItemName = el.Ref.ItemName
			path := el.Ref.ItemPath
			be.ItemPath = &path
			h.logAlteredText("Browse element ItemName", be.ItemName, be.ItemName)
			h.logAlteredText("Browse element ItemPath", be.ItemName, path)
		}
		h.logAlteredText("Browse element Name", el.Name, el.Name)
		asked := names
		if !el.IsItem {
			asked = nil // a mere branch need not have any
		}
		var err error
		if be.Properties, err = h.itemProperties(values, el.Properties, asked, includeValues); err != nil {
			refuseResponse(h, w, "Browse", soapVersion(doc), err, "")
			return
		}
		for _, p := range be.Properties {
			codes = append(codes, p.ResultID)
		}
		elements[i] = be
	}

	opts := wire.RequestOptions{
		ClientRequestHandle: req.ClientRequestHandle,
		LocaleID:            req.LocaleID,
		// Resolved through the request's OWN accessor, then passed on as an
		// explicit value: Browse and GetProperties declare
		// ReturnErrorText with default="false" while RequestOptions
		// declares default="true", so handing the raw pointer to a
		// RequestOptions would silently apply the wrong default whenever
		// the client omits the attribute.
		ReturnErrorText: boolPtr(req.ReturnErrorTextOrDefault()),
	}
	resp := wire.BrowseResponse{
		MoreElements:      moreElements,
		ContinuationPoint: h.buildContinuationToken(*req, cursor),
		Result:            h.replyBase(oc, req.ClientRequestHandle, req),
		Elements:          elements,
		Errors:            buildErrors(codes, h.errorTextFunc(opts, oc)),
	}
	writeResponse(h, w, "Browse", soapVersion(doc), resp)
}

// toItemProperty converts a backend.Property, whose name hasPropertyName has
// found to be one, to the wire wire.ItemProperty
// shape, including its Value only when the request asked for property
// values, the backend actually supplied one, and the property's result code
// allows it (hasUsableValue).
func (h *Handler) toItemProperty(values *replyValues, p backend.Property, includeValues bool) wire.ItemProperty {
	h.noteCode(p.ResultID)
	name := p.QName()
	p.ResultID, _ = h.sendableCode("property ResultID", name.Local, p.ResultID)
	ip := wire.ItemProperty{
		Name:        name,
		Description: p.Description,
		ResultID:    p.ResultID,
	}
	h.logAlteredText("property Description", name.Local, p.Description)
	if p.Ref != nil {
		ip.ItemName = p.Ref.ItemName
		path := p.Ref.ItemPath
		ip.ItemPath = &path
		h.logAlteredText("property ItemName", ip.ItemName, ip.ItemName)
		h.logAlteredText("property ItemPath", ip.ItemName, path)
	}
	// IsValid, not just includeValues: a property the backend could not
	// read (ResultID set, e.g. E_INVALIDPID) leaves Value at its zero,
	// and a zero Value has no declared type. Handing one to the encoder
	// fails the whole document, which writeResponse can only report as a
	// blanket E_FAIL fault — discarding every other item's data over one
	// missing property value.
	// A nil one is left out like that of an item (see xmlda.NewNil), and so
	// is one next to a code that says it is of no use.
	if includeValues && hasUsableValue(p.ResultID) && p.Value.IsValid() && !p.Value.IsNil() {
		// The same treatment an item's value gets; see
		// Handler.buildItemValue.
		if err := values.check(&p.Value); errors.Is(err, errNotLookedAt) {
			ip.ResultID = xmlda.ErrOutOfMemory
			return ip
		} else if err != nil {
			h.logItemProblem(h.log.Error, "property value", name.String(), "the backend's value for a property cannot be encoded; reporting E_FAIL for the property",
				"property", name.String(), "error", err.Error())
			ip.ResultID = xmlda.ErrFail
			return ip
		}
		v := p.Value
		ip.Value = &v
	}
	return ip
}
