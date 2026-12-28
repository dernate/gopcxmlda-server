package server

import (
	"context"
	"net/http"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/internal/soap"
	"github.com/dernate/gopcxmlda-server/internal/wire"
)

func (h *Handler) handleGetStatus(ctx context.Context, w http.ResponseWriter, doc *wire.Document, oc opContext) {
	var env soap.Envelope[wire.GetStatusRequest]
	if err := doc.Decode(&env); err != nil {
		h.metrics.IncRequestError("GetStatus", "parse")
		writeFault(w, soapVersion(doc), h.requestDecodeFault("GetStatus", err))
		return
	}
	req := env.Body.Content

	if h.rejectOverlong(w, doc, "GetStatus",
		clientString{field: "ClientRequestHandle", value: req.ClientRequestHandle},
		clientString{field: "LocaleID", value: req.LocaleID}) {
		return
	}

	// ServeHTTP fetched the status without a locale — it had to, since the
	// request body (and with it the client's LocaleID) was not yet decoded
	// at that point. StatusInfo and VendorInfo are specified as
	// locale-specific, so a client that asked for a locale must have its
	// request actually reach the backend rather than be answered from the
	// locale-less fetch and then told, via RevisedLocaleID, that its
	// locale was honored. Only re-fetch when a locale was requested and
	// the backend claims to support it; otherwise the first fetch already
	// holds the right answer — and for this operation that first fetch is
	// always a live one, since ServeHTTP bypasses Config.StatusCacheTTL
	// for GetStatus specifically (see statusFor).
	status := oc.status
	// The same goes for the invariant locale, whose ID is "". Naming that
	// one to a server that does not have it is asking for the default.
	revised := localeFor(req, status.SupportedLocaleIDs)
	_, asked := req.RequestedLocaleID()
	if asked && len(status.SupportedLocaleIDs) > 0 && (req.LocaleID != "" || revised == "") {
		ctx := oc.withLocale(ctx, req)
		localized, err := observeBackend(ctx, h, "GetStatus", h.cfg.BackendTimeout, func(ctx context.Context) (backend.ServerStatus, error) {
			return h.backend.Status.GetStatus(ctx)
		})
		if err != nil {
			h.backendFailed(w, soapVersion(doc), "GetStatus", err)
			return
		}
		// normalizeStatus, not a bare assignment: this second fetch is a
		// separate backend call and can just as easily come back with an
		// empty State — and ServerState is use="required" in the schema,
		// so a bare assignment made every locale-carrying GetStatus reply
		// schema-invalid while the locale-less one stayed correct. The
		// normalization (and its once-only warning) belongs on every path
		// that takes a ServerStatus from the backend.
		status = h.normalizeStatus(localized)
	}

	used := localeFor(req, status.SupportedLocaleIDs)
	resp := wire.GetStatusResponse{
		Result: wire.ReplyBase{
			RcvTime:             oc.rcvTime,
			ReplyTime:           h.clk.Now(),
			ClientRequestHandle: req.ClientRequestHandle,
			RevisedLocaleID:     used,
			RevisedToInvariant:  revisedToInvariant(req, used, status.SupportedLocaleIDs),
			// The freshly-fetched status is authoritative for the state
			// reported here, not the pre-decode one.
			ServerState: status.State,
		},
		Status: wire.Status{
			StartTime:                  status.StartTime,
			ProductVersion:             status.ProductVersion,
			StatusInfo:                 status.StatusInfo,
			VendorInfo:                 status.VendorInfo,
			SupportedLocaleIDs:         status.SupportedLocaleIDs,
			SupportedInterfaceVersions: []string{wire.InterfaceVersion10},
		},
	}
	writeResponse(h, w, "GetStatus", soapVersion(doc), resp)
}
