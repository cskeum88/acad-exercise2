// Package hooks is 외부 통보 수신 경계. It passes only signature-verified
// notifications to the rental module and never calls external systems itself
// (architecture.md 5.2, AD-S001). Only the IDs in a notice are trusted; the
// rental module re-queries the real state through the device and payment ports.
package hooks

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"time"

	"campusmobility/internal/shared/audit"
	"campusmobility/internal/shared/hooksig"
)

// Auditor records rejected notices (architecture.md 5.3 R2 exception).
type Auditor interface {
	Record(ctx context.Context, e audit.Entry) error
}

const maxBody = 64 << 10

// gate lets only genuine notices of one sender through.
type gate struct {
	Secret    []byte
	Tolerance time.Duration // accepted clock difference for the signature timestamp
	Now       func() time.Time
	Actor     string // who the notice claims to come from, for the audit log
	Audit     Auditor
	Log       *slog.Logger
}

// verified returns the body of a notice whose signature is right. Otherwise
// it has answered the request, recorded the refusal and returns false.
func (g gate) verified(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if err != nil || len(body) > maxBody {
		writeJSON(w, http.StatusBadRequest, "BAD_REQUEST")
		return nil, false
	}
	if err := hooksig.Verify(g.Secret, r.Header.Get(hooksig.Header), body, g.Now(), g.Tolerance); err != nil {
		// The body is not trusted, so only the reason is recorded. State is untouched.
		g.Log.Warn("notice rejected", "from", g.Actor, "reason", err.Error(), "remote", audit.ClientAddr(r))
		if aerr := g.Audit.Record(r.Context(), audit.Entry{
			Actor: g.Actor, Action: audit.ActionHookSignatureRejected, Target: r.URL.Path,
			Result: audit.ResultRejected, RemoteAddr: audit.ClientAddr(r), Detail: err.Error(),
		}); aerr != nil {
			g.Log.Error("audit record failed", "action", audit.ActionHookSignatureRejected, "err", aerr)
		}
		writeJSON(w, http.StatusUnauthorized, "INVALID_SIGNATURE")
		return nil, false
	}
	return body, true
}

func writeJSON(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"code": code})
}
