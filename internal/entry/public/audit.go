package public

import (
	"context"
	"net/http"

	"campusmobility/internal/shared/audit"
)

// Rejected logins and sessions go to the audit log (AD-S002). The entry layer
// calls it directly because these requests never reach a domain module
// (architecture.md 5.3 R2). Cookie values and codes are never recorded.

// withClientAddr keeps the request's address in the context, so handlers that
// only get a context can record it.
func withClientAddr(f StrictHandlerFunc, _ string) StrictHandlerFunc {
	return func(ctx context.Context, w http.ResponseWriter, r *http.Request, req any) (any, error) {
		return f(audit.WithRemoteAddr(ctx, audit.ClientAddr(r)), w, r, req)
	}
}

// sessionRejected records a request whose session cookie is unknown or
// expired. Requests without a cookie are not recorded (too noisy).
func (s *Server) sessionRejected(r *http.Request, cookieValue string) {
	if cookieValue == "" {
		return
	}
	s.audit(r.Context(), audit.Entry{
		Actor: audit.ActorAnonymous, Action: audit.ActionSessionRejected, Target: r.URL.Path,
		Result: audit.ResultRejected, RemoteAddr: audit.ClientAddr(r), Detail: "unknown or expired session",
	})
}

// loginRejected records a login callback that was turned away.
func (s *Server) loginRejected(ctx context.Context, reason string) {
	s.audit(ctx, audit.Entry{
		Actor: audit.ActorAnonymous, Action: audit.ActionLoginRejected, Target: "/auth/callback",
		Result: audit.ResultRejected, Detail: reason,
	})
}

// audit writes e; a failure is logged and the request is still rejected.
func (s *Server) audit(ctx context.Context, e audit.Entry) {
	if err := s.Audit.Record(ctx, e); err != nil {
		s.Log.Error("audit record failed", "action", e.Action, "err", err)
	}
}
