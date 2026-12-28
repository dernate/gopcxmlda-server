package server

import (
	"context"
	"net/http"
	"slices"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/internal/soap"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

func (h *Handler) handleGetProperties(ctx context.Context, w http.ResponseWriter, doc *wire.Document, oc opContext) {
	var env soap.Envelope[wire.GetPropertiesRequest]
	if err := doc.Decode(&env); err != nil {
		h.metrics.IncRequestError("GetProperties", "parse")
		writeFault(w, soapVersion(doc), h.requestDecodeFault("GetProperties", err))
		return
	}
	req := env.Body.Content
	ctx = oc.withLocale(ctx, req)

	if h.backend.Properties == nil {
		h.metrics.IncRequestError("GetProperties", "not_supported")
		writeFault(w, soapVersion(doc), fault(xmlda.ErrNotSupported, "GetProperties is not supported by this server"))
		return
	}
	// PropertyNames is bounded like every other client-supplied list —
	// Browse already did this for the same field. Both lists multiply:
	// the response carries one ItemProperty per item AND per name, and
	// the whole document is assembled in memory before a byte goes out,
	// so two individually-legal lists can still ask for a response
	// neither limit describes. A 215 KB request produced 739 MB.
	if !h.checkItemCount(len(req.PropertyNames)) {
		h.metrics.IncRequestError("GetProperties", "limit_exceeded")
		writeFault(w, soapVersion(doc), sendersFault(limitExceededFault("too many property names in one GetProperties request")))
		return
	}
	if n, m := len(req.ItemIDs), len(req.PropertyNames); h.cfg.MaxItemsPerRequest > 0 && m > 0 &&
		n > h.cfg.MaxItemsPerRequest/m {
		h.metrics.IncRequestError("GetProperties", "limit_exceeded")
		writeFault(w, soapVersion(doc), sendersFault(limitExceededFault("too many item/property combinations in one GetProperties request")))
		return
	}
	if !h.checkItemCount(len(req.ItemIDs)) {
		h.metrics.IncRequestError("GetProperties", "limit_exceeded")
		writeFault(w, soapVersion(doc), sendersFault(limitExceededFault("too many items in one GetProperties request")))
		return
	}
	if h.rejectOverlong(w, doc, "GetProperties", append(propertyNameStrings(req.PropertyNames),
		clientString{field: "ItemPath", value: deref(req.ItemPath)},
		clientString{field: "ClientRequestHandle", value: req.ClientRequestHandle},
		clientString{field: "LocaleID", value: req.LocaleID})...) {
		return
	}

	names := requestedProperties(req.ReturnAllProperties, req.PropertyNames)

	namesForBackend := slices.Clone(names) // which may change them; names is needed again below

	refs := make([]backend.ItemRef, len(req.ItemIDs))
	reqs := make([]backend.PropertyRequest, 0, len(req.ItemIDs))
	results := make([]backend.Result[[]backend.Property], len(req.ItemIDs))
	// reqIdx maps each backend request slot back to its position in
	// req.ItemIDs: an item this server rejects itself is never sent.
	reqIdx := make([]int, 0, len(req.ItemIDs))
	refused := 0
	for i, id := range req.ItemIDs {
		ref := backend.ItemRef{ItemName: id.ItemName}
		switch {
		case id.ItemPath != nil:
			ref.ItemPath = *id.ItemPath
		case req.ItemPath != nil:
			ref.ItemPath = *req.ItemPath
		}
		refs[i] = ref
		if err := h.itemIdentifierError(id.ItemName, id.ItemPath, "", nil); err != nil {
			results[i].ResultID = wire.ItemResultIDFor(err)
			refused++
			continue
		}
		reqs = append(reqs, backend.PropertyRequest{
			Ref:           ref,
			All:           req.ReturnAllProperties,
			Names:         namesForBackend,
			IncludeValues: req.ReturnPropertyValues,
		})
		reqIdx = append(reqIdx, i)
	}
	h.logRefusedItems("GetProperties", refused)

	if len(reqs) > 0 {
		backendResults, err := observeBackend(ctx, h, "GetProperties", h.cfg.BackendTimeout, func() ([]backend.Result[[]backend.Property], error) {
			return h.backend.Properties.GetProperties(ctx, reqs)
		})
		if err != nil {
			h.backendFailed(w, soapVersion(doc), "GetProperties", err)
			return
		}
		backendResults = checkedResults(h, "GetProperties", backendResults, len(reqs))
		for j, i := range reqIdx {
			results[i] = backendResults[j]
		}
	}

	values := h.newReplyValues(ctx, w)
	lists := make([]wire.PropertyReplyList, len(req.ItemIDs))
	var codes []xmlda.ErrorCode
	for i, id := range req.ItemIDs {
		res := results[i]
		// refs[i] already carries the effective path — the item's own
		// ItemPath if it had one, the request-level default otherwise
		// (§3.1.1's hierarchical parameters). Echoing only id.ItemPath
		// dropped the request-level value, so a client that set the path
		// once for the whole request got its items back unqualified and
		// could not match them against what it asked for.
		h.noteCode(res.ResultID)
		h.logAlteredCode("item ResultID", id.ItemName, res.ResultID)
		list := wire.PropertyReplyList{ItemName: id.ItemName, ResultID: res.ResultID}
		if id.ItemPath != nil || req.ItemPath != nil {
			path := refs[i].ItemPath
			list.ItemPath = &path
		}
		// Only an item the backend could resolve at all has properties, or
		// lacks one: an item that itself failed (e.g. E_UNKNOWNITEMNAME)
		// reports none, and appending per-property conditions to it would
		// contradict PropertyReader's documented per-ITEM/per-PROPERTY
		// split. A success code does not make it one.
		asked := names
		if !hasUsableValue(res.ResultID) {
			asked = nil
		}
		var err error
		if list.Properties, err = h.itemProperties(values, res.Value, asked, req.ReturnPropertyValues); err != nil {
			refuseResponse(h, w, "GetProperties", soapVersion(doc), wire.GetPropertiesResponse{}, err, "")
			return
		}
		for _, p := range list.Properties {
			codes = append(codes, p.ResultID)
		}
		lists[i] = list
		codes = append(codes, res.ResultID)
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
	resp := wire.GetPropertiesResponse{
		Result:        h.replyBase(oc, req.ClientRequestHandle, req),
		PropertyLists: lists,
		Errors:        buildErrors(codes, h.errorTextFunc(opts, oc)),
	}
	writeResponse(h, w, "GetProperties", soapVersion(doc), resp)
}

// requestedProperties are the properties that a Browse or GetProperties asks
// for by name, as the backend gets them.
//
// A name without a namespace that is a standard one means that one. Strictly
// it is another, unknown name, but no vendor may use it (§3.1.10, p.39), and
// it is what toolkits send that prefix every element: the PropertyNames
// <accessRights> of the specification's example (p.77) has no namespace once
// the default one is gone.
func requestedProperties(all bool, names []xmlda.QName) []xmlda.QName {
	if all {
		return nil // "PropertyName is ignored" (p.70, p.77)
	}
	out := slices.Clone(names)
	for i, n := range out {
		if n.Space == "" && standardPropertyNames[n.Local] {
			out[i].Space = xmlda.Namespace
		}
	}
	return out
}

// itemProperties are the properties of one item for the reply: those the
// backend returned, and E_INVALIDPID for each of the names asked for that it
// left out. Without that the client could not tell a property that does not
// exist from one that has no value. The error is that of values.next.
func (h *Handler) itemProperties(values *replyValues, props []backend.Property, names []xmlda.QName, includeValues bool) ([]wire.ItemProperty, error) {
	if len(props) == 0 && len(names) == 0 {
		return nil, nil
	}
	out := make([]wire.ItemProperty, 0, max(len(props), len(names)))
	returned := make(map[xmlda.QName]bool, len(names))
	for _, p := range props {
		if !h.hasPropertyName(p) {
			continue
		}
		if err := values.next(); err != nil {
			return nil, err
		}
		ip := h.toItemProperty(values, p, includeValues)
		out = append(out, ip)
		returned[ip.Name] = true
	}
	for _, n := range names {
		if !returned[n] {
			out = append(out, wire.ItemProperty{Name: n, ResultID: xmlda.ErrInvalidPID})
			returned[n] = true
		}
	}
	return out, nil
}

// hasPropertyName reports whether p can be named in a reply, where Name is a
// QName and required (§3.1.10, p.38), and logs it if not. Without a namespace
// the reply would claim it to be a property of OPC XML-DA, since that is the
// default namespace there.
func (h *Handler) hasPropertyName(p backend.Property) bool {
	name := p.QName()
	problem := ""
	switch {
	case name.Local == "":
		problem = "it has neither the ID of a standard property nor a Name"
	case name.Space == "":
		problem = "Namespace is not set, which has to be a URI of the vendor's"
	case xmlda.NewQNameValue(xmlda.QName{Local: name.Local}).CheckEncodable() != nil,
		!xmlda.ValidText(name.Space), name.Space == "http://www.w3.org/2000/xmlns/":
		// A Namespace that is no URI is sent as it is.
		problem = "Name or Namespace is not possible in XML"
	default:
		return true
	}
	h.logItemProblem(h.log.Error, "property name", p.Name, "backend returned an item property that has no usable name; leaving it out",
		"property", quotedName(p.Name), "id", int(p.ID), "problem", problem)
	return false
}

// standardPropertyNames are the local names of the specification's
// properties: IDs 1-8 and 100-108 (§3.1.10, pp.40-42).
var standardPropertyNames = func() map[string]bool {
	m := map[string]bool{}
	for id := xmlda.PropDataType; id <= xmlda.PropTimeZone; id++ {
		if name := xmlda.StandardPropertyName(id); !name.IsZero() {
			m[name.Local] = true
		}
	}
	return m
}()
