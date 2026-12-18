package hooks

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"campusmobility/internal/shared/audit"
)

// PaymentReceiver is the rental module's entry point for PG notices.
type PaymentReceiver interface {
	HandlePaymentNotice(ctx context.Context, orderID string) error
}

// PG handles POST /hooks/pg. Only the order number is trusted: the amount and
// the state in a notice are not even read, the rental module asks the PG
// (implementation-plan.md 3.3). The real PG's own signature format comes with
// its adapter (step 10).
type PG struct {
	Secret    []byte
	Tolerance time.Duration    // accepted clock difference for the signature timestamp
	Now       func() time.Time // injected from the clock port by the wiring
	Rentals   PaymentReceiver
	Audit     Auditor
	Log       *slog.Logger
}

type pgNotice struct {
	OrderID string `json:"orderId"`
}

func (h *PG) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g := gate{Secret: h.Secret, Tolerance: h.Tolerance, Now: h.Now, Actor: audit.ActorPG, Audit: h.Audit, Log: h.Log}
	body, ok := g.verified(w, r)
	if !ok {
		return
	}
	var n pgNotice
	if err := json.Unmarshal(body, &n); err != nil || n.OrderID == "" {
		writeJSON(w, http.StatusBadRequest, "BAD_REQUEST")
		return
	}
	if err := h.Rentals.HandlePaymentNotice(r.Context(), n.OrderID); err != nil {
		// The periodic job re-checks; tell the PG to retry later.
		h.Log.Error("pg notice handling failed", "order", n.OrderID, "err", err)
		writeJSON(w, http.StatusServiceUnavailable, "RETRY_LATER")
		return
	}
	writeJSON(w, http.StatusOK, "OK")
}
