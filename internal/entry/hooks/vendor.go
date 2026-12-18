package hooks

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"campusmobility/internal/shared/audit"
)

// VendorReceiver is the rental module's entry point for manufacturer notices.
type VendorReceiver interface {
	HandleVendorNotice(ctx context.Context, bikeID, requestID string) error
}

// Vendor handles POST /hooks/vendor.
type Vendor struct {
	Secret    []byte
	Tolerance time.Duration    // accepted clock difference for the signature timestamp
	Now       func() time.Time // injected from the clock port by the wiring
	Rentals   VendorReceiver
	Audit     Auditor
	Log       *slog.Logger
}

type vendorNotice struct {
	BikeID    string `json:"bikeId"`
	RequestID string `json:"requestId"`
}

func (h *Vendor) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g := gate{Secret: h.Secret, Tolerance: h.Tolerance, Now: h.Now, Actor: audit.ActorVendor, Audit: h.Audit, Log: h.Log}
	body, ok := g.verified(w, r)
	if !ok {
		return
	}
	var n vendorNotice
	// A lock notice may have no request ID (the rider locks the bike by hand).
	if err := json.Unmarshal(body, &n); err != nil || n.BikeID == "" {
		writeJSON(w, http.StatusBadRequest, "BAD_REQUEST")
		return
	}
	if err := h.Rentals.HandleVendorNotice(r.Context(), n.BikeID, n.RequestID); err != nil {
		// The periodic job re-checks; tell the manufacturer to retry later.
		h.Log.Error("vendor notice handling failed", "rental", n.RequestID, "err", err)
		writeJSON(w, http.StatusServiceUnavailable, "RETRY_LATER")
		return
	}
	writeJSON(w, http.StatusOK, "OK")
}
