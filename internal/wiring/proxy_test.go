package wiring

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"testing/fstest"

	"campusmobility/internal/shared/audit"
	"campusmobility/internal/testkit"
)

// 프록시 뒤에서는 모든 요청이 프록시에서 온 것처럼 보인다. 누가 보냈는지는 믿기로 한 프록시가 적은 마지막 주소만 믿는다.
func TestClientAddrs(t *testing.T) {
	trusted := []netip.Addr{netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("::1")}
	for name, tt := range map[string]struct {
		peer      string
		forwarded []string
		want      string
	}{
		"through the proxy":                   {"127.0.0.1:5000", []string{"10.8.0.7"}, "10.8.0.7"},
		"through the proxy over IPv6":         {"[::1]:5000", []string{"2001:db8::7"}, "2001:db8::7"},
		"proxy address mapped to IPv6":        {"[::ffff:127.0.0.1]:5000", []string{"10.8.0.7"}, "10.8.0.7"},
		"client address mapped to IPv6":       {"127.0.0.1:5000", []string{"::ffff:10.8.0.7"}, "10.8.0.7"},
		"client wrote an address itself":      {"127.0.0.1:5000", []string{"10.8.0.7, 203.0.113.9"}, "203.0.113.9"},
		"client sent a header of its own":     {"127.0.0.1:5000", []string{"10.8.0.7", "203.0.113.9"}, "203.0.113.9"},
		"proxy names nobody":                  {"127.0.0.1:5000", nil, unknownAddr},
		"proxy writes an empty header":        {"127.0.0.1:5000", []string{""}, unknownAddr},
		"last entry is not an address":        {"127.0.0.1:5000", []string{"10.8.0.7, somebody"}, unknownAddr},
		"last entry is empty":                 {"127.0.0.1:5000", []string{"10.8.0.7,"}, unknownAddr},
		"not the proxy, with a header":        {"203.0.113.9:5000", []string{"10.8.0.7"}, "203.0.113.9:5000"},
		"another address of this computer":    {"127.0.0.2:5000", []string{"10.8.0.7"}, "127.0.0.2:5000"},
		"not the proxy, without a header":     {"203.0.113.9:5000", nil, "203.0.113.9:5000"},
		"connection without a usable address": {"@", []string{"10.8.0.7"}, "@"},
	} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = tt.peer
		for _, f := range tt.forwarded {
			req.Header.Add("X-Forwarded-For", f)
		}
		got := ""
		clientAddrs(trusted, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = audit.ClientAddr(r) })).
			ServeHTTP(httptest.NewRecorder(), req)
		if got != tt.want {
			t.Errorf("%s: %q, want %q", name, got, tt.want)
		}
		if req.RemoteAddr != tt.peer {
			t.Errorf("%s: the request it was given changed to %q", name, req.RemoteAddr)
		}
	}
}

// 관리자 화면은 프록시 뒤에서도 허용한 주소에만 열리고, 거절한 요청은 실제 주소로 감사 기록에 남는다.
func TestAdminListenerBehindAProxy(t *testing.T) {
	const proxy = "127.0.0.1:5000"
	vpn := []netip.Prefix{netip.MustParsePrefix("10.8.0.0/24")}
	thisComputer := []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")} // the development default
	named := []netip.Addr{netip.MustParseAddr("127.0.0.1")}
	for name, tt := range map[string]struct {
		allow     []netip.Prefix
		trusted   []netip.Addr
		peer      string
		forwarded string
		want      int
		recorded  string // the address in the audit log when refused
	}{
		"operator":                              {vpn, named, proxy, "10.8.0.7", http.StatusOK, ""},
		"stranger":                              {vpn, named, proxy, "203.0.113.9", http.StatusForbidden, "203.0.113.9"},
		"stranger who claims to be an operator": {vpn, named, proxy, "10.8.0.7, 203.0.113.9", http.StatusForbidden, "203.0.113.9"},
		"past the proxy with a claim":           {vpn, named, "203.0.113.9:5000", "10.8.0.7", http.StatusForbidden, "203.0.113.9:5000"},
		"nobody named":                          {vpn, named, proxy, "", http.StatusForbidden, unknownAddr},
		"this computer allowed, stranger":       {thisComputer, named, proxy, "203.0.113.9", http.StatusForbidden, "203.0.113.9"},
		"proxy not named in the settings":       {thisComputer, nil, proxy, "203.0.113.9", http.StatusForbidden, unknownAddr},
		"not named, operator":                   {vpn, nil, proxy, "10.8.0.7", http.StatusForbidden, unknownAddr},
		"developer PC without a proxy":          {thisComputer, nil, proxy, "", http.StatusOK, ""},
	} {
		t.Run(name, func(t *testing.T) {
			c := devConfig()
			c.AdminFiles = fstest.MapFS{"index.html": {Data: []byte("admin screen")}}
			c.AdminAllowCIDRs, c.TrustedProxies = tt.allow, tt.trusted
			pool := testkit.DB(t)
			app, err := Build(context.Background(), pool, testkit.NewClock(), c, discard())
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.RemoteAddr = tt.peer
			if tt.forwarded != "" {
				req.Header.Set("X-Forwarded-For", tt.forwarded)
			}
			rec := httptest.NewRecorder()
			app.AdminHandler.ServeHTTP(rec, req)
			if rec.Code != tt.want {
				t.Fatalf("%d %q, want %d", rec.Code, rec.Body.String(), tt.want)
			}
			recorded := ""
			if err := pool.QueryRow(context.Background(), `SELECT coalesce(max(remote_addr), '') FROM audit_log WHERE action = $1`,
				audit.ActionAdminIPRejected).Scan(&recorded); err != nil {
				t.Fatal(err)
			}
			if recorded != tt.recorded {
				t.Errorf("recorded address %q, want %q", recorded, tt.recorded)
			}
		})
	}
}

// 공개 주소로 들어온 요청도 실제 주소로 남는다. 프록시를 정하지 않으면 머리글을 믿지 않는다.
func TestPublicListenerBehindAProxy(t *testing.T) {
	for name, tt := range map[string]struct {
		trusted []netip.Addr
		want    string
	}{
		"proxy named":     {[]netip.Addr{netip.MustParseAddr("127.0.0.1")}, "203.0.113.9"},
		"proxy not named": {nil, "127.0.0.1:5000"},
	} {
		t.Run(name, func(t *testing.T) {
			c := devConfig()
			c.AllowDevHeader, c.TrustedProxies = false, tt.trusted
			pool := testkit.DB(t)
			app, err := Build(context.Background(), pool, testkit.NewClock(), c, discard())
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
			req.RemoteAddr = "127.0.0.1:5000"
			req.Header.Set("X-Forwarded-For", "203.0.113.9")
			req.Header.Set("Cookie", "cm_session=not-a-session")
			rec := httptest.NewRecorder()
			app.Handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("%d, want 401", rec.Code)
			}
			recorded := ""
			if err := pool.QueryRow(context.Background(), `SELECT coalesce(max(remote_addr), '') FROM audit_log WHERE action = $1`,
				audit.ActionSessionRejected).Scan(&recorded); err != nil {
				t.Fatal(err)
			}
			if recorded != tt.want {
				t.Errorf("recorded address %q, want %q", recorded, tt.want)
			}
		})
	}
}
