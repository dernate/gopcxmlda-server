package server

import (
	"context"
	"net/http"

	"github.com/dernate/gopcxmlda-server/internal/soap"
	"github.com/dernate/gopcxmlda-server/internal/subscription"
	"github.com/dernate/gopcxmlda-server/internal/wire"
)

// handleSubscriptionCancel implements SubscriptionCancel. Per
// REQ-SUBSCRIPTION-011, the response has no ReplyBase at all, so this
// handler — unlike every other operation — does not need the current
// ServerState.
func (h *Handler) handleSubscriptionCancel(ctx context.Context, w http.ResponseWriter, doc *wire.Document) {
	var env soap.Envelope[wire.SubscriptionCancelRequest]
	if err := doc.Decode(&env); err != nil {
		h.metrics.IncRequestError("SubscriptionCancel", "parse")
		writeFault(w, soapVersion(doc), h.requestDecodeFault("SubscriptionCancel", err))
		return
	}
	req := env.Body.Content

	if h.rejectOverlong(w, doc, "SubscriptionCancel",
		clientString{field: "ClientRequestHandle", value: req.ClientRequestHandle}) {
		return
	}

	// Idempotent no-op on an unknown or already-cancelled handle —
	// REQ-SUBSCRIPTION-014; the return value is intentionally not
	// inspected, since the response has no field to report it in anyway.
	h.subs.Cancel(subscription.Handle(req.ServerSubHandle))

	writeResponse(h, w, "SubscriptionCancel", soapVersion(doc), wire.SubscriptionCancelResponse{ClientRequestHandle: req.ClientRequestHandle})
}
