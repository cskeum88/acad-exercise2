package admin

import (
	"mime"
	"net/http"
	"net/netip"
	"net/url"
	"strings"

	"campusmobility/internal/shared/audit"
)

// allowlist refuses every request that does not come from the allowed
// operator PCs and VPN (architecture.md 5.2), screen files included, with 403
// FORBIDDEN and an audit row. It runs before anything else. The server
// firewall is the first wall; this is the second.
func (s *Server) allowlist(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		addr := audit.ClientAddr(r)
		ctx := audit.WithRemoteAddr(r.Context(), addr)
		if !Allowed(s.Allow, addr) {
			s.record(ctx, audit.Entry{
				Actor: audit.ActorAnonymous, Action: audit.ActionAdminIPRejected, Target: r.URL.Path,
				Result: audit.ResultRejected, Detail: r.Method,
			})
			w.Header().Set("Cache-Control", "no-store")
			writeError(w, http.StatusForbidden, "FORBIDDEN", "허용된 운영자 PC나 VPN에서만 접속할 수 있습니다")
			return
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// Allowed reports whether addr ("ip:port" or "ip") is inside one of the
// prefixes. IPv4-mapped IPv6 addresses count as IPv4.
func Allowed(allow []netip.Prefix, addr string) bool {
	ip, ok := parseIP(addr)
	if !ok {
		return false
	}
	for _, p := range allow {
		if p.IsValid() && p.Contains(ip) {
			return true
		}
	}
	return false
}

func parseIP(addr string) (netip.Addr, bool) {
	if ap, err := netip.ParseAddrPort(addr); err == nil {
		return ap.Addr().Unmap().WithZone(""), true
	}
	if ip, err := netip.ParseAddr(addr); err == nil {
		return ip.Unmap().WithZone(""), true
	}
	return netip.Addr{}, false
}

// sameOrigin refuses cross-site requests that change something. For POST and
// the other unsafe methods:
//   - a body or a Content-Type must be application/json, which an HTML form
//     on another site cannot send (logout has no body and may omit it);
//   - an Origin header, when the browser sends one, must be this host.
//
// The session cookie is also SameSite=Strict; this check does not rely on it.
func (s *Server) sameOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			next.ServeHTTP(w, r)
			return
		}
		ct := r.Header.Get("Content-Type")
		if ct != "" || r.ContentLength != 0 {
			if mt, _, err := mime.ParseMediaType(ct); err != nil || mt != "application/json" {
				s.rejectRequest(w, r, http.StatusUnsupportedMediaType, "UNSUPPORTED_MEDIA_TYPE",
					"요청 형식은 application/json 이어야 합니다", "content type")
				return
			}
		}
		if origin := r.Header.Get("Origin"); origin != "" {
			u, err := url.Parse(origin)
			if err != nil || u.Host == "" || !strings.EqualFold(u.Host, r.Host) {
				s.rejectRequest(w, r, http.StatusForbidden, "FORBIDDEN", "다른 사이트에서 보낸 요청은 받지 않습니다", "origin")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) rejectRequest(w http.ResponseWriter, r *http.Request, status int, code, msg, detail string) {
	s.record(r.Context(), audit.Entry{
		Actor: audit.ActorAnonymous, Action: audit.ActionAdminRequestRejected, Target: r.URL.Path,
		Result: audit.ResultRejected, Detail: detail,
	})
	writeError(w, status, code, msg)
}

// securityHeaders keeps the admin screen out of frames on other sites and
// the API answers out of caches.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Frame-Options", "DENY")
		h.Set("Content-Security-Policy", "frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		if strings.HasPrefix(r.URL.Path, "/admin/") {
			h.Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}
