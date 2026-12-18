package admin_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/bcrypt"

	"campusmobility/internal/domain/ops"
	"campusmobility/internal/entry/admin"
	"campusmobility/internal/shared/audit"
	"campusmobility/internal/shared/totp"
	"campusmobility/internal/testkit"
)

func TestAllowed(t *testing.T) {
	allow := []netip.Prefix{netip.MustParsePrefix("10.8.0.0/24"), netip.MustParsePrefix("2001:db8::/32")}
	tests := []struct {
		addr string
		want bool
	}{
		{"10.8.0.5:51234", true},
		{"10.8.0.5", true},
		{"[::ffff:10.8.0.5]:443", true}, // IPv4-mapped IPv6 counts as IPv4
		{"[2001:db8::1]:8081", true},
		{"[2001:db8::1%en0]:8081", true}, // zone dropped
		{"10.8.1.5:51234", false},
		{"192.0.2.1:1", false},
		{"[2001:db9::1]:1", false},
		{"", false},
		{"not-an-ip:80", false},
	}
	for _, tt := range tests {
		if got := admin.Allowed(allow, tt.addr); got != tt.want {
			t.Errorf("Allowed(%q) = %v, want %v", tt.addr, got, tt.want)
		}
	}
	if admin.Allowed(nil, "127.0.0.1:1") {
		t.Error("an empty allow list must allow nobody")
	}
}

type fixture struct {
	t     *testing.T
	pool  *pgxpool.Pool
	h     http.Handler
	ops   *ops.Service
	rec   *audit.Recorder
	clock *testkit.Clock
}

func newFixture(t *testing.T, allow string) *fixture {
	t.Helper()
	pool := testkit.DB(t)
	clk := testkit.NewClock()
	cfg := ops.DefaultConfig()
	cfg.BcryptCost = bcrypt.MinCost
	o := ops.New(pool, clk, cfg).Connect(deskModules(pool, clk))
	if err := o.CreateAdmin(context.Background(), "kim", "김운영", "correct-horse-1"); err != nil {
		t.Fatal(err)
	}
	rec := audit.New(pool, clk)
	s := &admin.Server{
		Ops: o, Audit: rec, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Allow:         []netip.Prefix{netip.MustParsePrefix(allow)},
		SecureCookies: true,
		Files: fstest.MapFS{
			"index.html":    {Data: []byte("<html>admin</html>")},
			"assets/app.js": {Data: []byte("console.log('admin')")},
		},
	}
	return &fixture{t: t, pool: pool, h: s.Handler(), ops: o, rec: rec, clock: clk}
}

func (f *fixture) do(method, path, body string, header map[string]string) *httptest.ResponseRecorder {
	f.t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, "http://admin.example:8081"+path, rd)
	req.RemoteAddr = "10.8.0.5:40000"
	for k, v := range header {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, req)
	return w
}

func (f *fixture) audits(action string) []audit.Entry {
	f.t.Helper()
	rows, err := f.rec.Between(context.Background(), time.Unix(0, 0), f.clock.Now().Add(time.Hour), 1000)
	if err != nil {
		f.t.Fatal(err)
	}
	var out []audit.Entry
	for _, r := range rows {
		if r.Action == action {
			out = append(out, r)
		}
	}
	return out
}

var jsonCT = map[string]string{"Content-Type": "application/json"}

// session logs kim in (enrolling the authenticator app) and returns the cookie.
func (f *fixture) session() *http.Cookie {
	f.t.Helper()
	res, err := f.ops.Login(context.Background(), "kim", "correct-horse-1", "")
	if err != nil {
		f.t.Fatal(err)
	}
	code, _ := totp.Code(res.Setup.Secret, totp.Step(f.clock.Now()))
	w := f.do("POST", "/admin/api/v1/login/otp-setup",
		`{"setupToken":"`+res.Setup.Token+`","otp":"`+code+`"}`, jsonCT)
	if w.Code != http.StatusOK {
		f.t.Fatalf("otp setup: %d %s", w.Code, w.Body)
	}
	for _, c := range w.Result().Cookies() {
		if c.Name == admin.SessionCookie {
			return c
		}
	}
	f.t.Fatal("no session cookie")
	return nil
}

func TestSessionCookieAttributes(t *testing.T) {
	f := newFixture(t, "10.8.0.0/24")
	c := f.session()
	if c.Path != "/admin/" || !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteStrictMode || c.MaxAge != 0 || c.Value == "" {
		t.Fatalf("cookie %+v: want Path=/admin/, HttpOnly, Secure, SameSite=Strict, browser-session", c)
	}
	w := f.do("POST", "/admin/api/v1/logout", "", map[string]string{"Cookie": c.String()})
	if w.Code != http.StatusNoContent {
		t.Fatalf("logout without a body or Content-Type: %d %s", w.Code, w.Body)
	}
	cleared := w.Result().Cookies()
	if len(cleared) != 1 || cleared[0].MaxAge >= 0 || cleared[0].Path != "/admin/" {
		t.Fatalf("logout cookie %+v", cleared)
	}
	if rows := f.audits(audit.ActionAdminLogout); len(rows) != 1 || rows[0].Actor != "kim" {
		t.Fatalf("logout rows %+v", rows)
	}
	if w := f.do("GET", "/admin/api/v1/me", "", map[string]string{"Cookie": c.String()}); w.Code != http.StatusUnauthorized {
		t.Fatalf("me after logout: %d", w.Code)
	}
}

func TestCrossSiteRequestsAreRefused(t *testing.T) {
	f := newFixture(t, "10.8.0.0/24")
	c := f.session()
	suspend := "/admin/api/v1/bikes/B1/suspend"
	body := `{"reason":"x"}`
	tests := []struct {
		name   string
		header map[string]string
		body   string
		status int
		code   string
	}{
		{"HTML form", map[string]string{"Content-Type": "application/x-www-form-urlencoded"}, "reason=x", 415, "UNSUPPORTED_MEDIA_TYPE"},
		{"text/plain", map[string]string{"Content-Type": "text/plain"}, body, 415, "UNSUPPORTED_MEDIA_TYPE"},
		{"body without a type", nil, body, 415, "UNSUPPORTED_MEDIA_TYPE"},
		{"other origin", map[string]string{"Content-Type": "application/json", "Origin": "https://evil.example"}, body, 403, "FORBIDDEN"},
		{"null origin", map[string]string{"Content-Type": "application/json", "Origin": "null"}, body, 403, "FORBIDDEN"},
	}
	for i, tt := range tests {
		h := map[string]string{"Cookie": c.String()}
		for k, v := range tt.header {
			h[k] = v
		}
		w := f.do("POST", suspend, tt.body, h)
		if w.Code != tt.status || !strings.Contains(w.Body.String(), `"code":"`+tt.code+`"`) {
			t.Errorf("%s: %d %s, want %d %s", tt.name, w.Code, w.Body, tt.status, tt.code)
		}
		if rows := f.audits(audit.ActionAdminRequestRejected); len(rows) != i+1 || rows[i].Target != suspend {
			t.Errorf("%s: request_rejected rows %+v", tt.name, rows)
		}
	}
	// Same origin with JSON goes through (the bike does not exist: 404 from the API).
	w := f.do("POST", suspend, body, map[string]string{
		"Cookie": c.String(), "Content-Type": "application/json; charset=utf-8", "Origin": "https://admin.example:8081",
	})
	if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "BIKE_NOT_FOUND") {
		t.Fatalf("same-origin JSON: %d %s", w.Code, w.Body)
	}
}

func TestOutsideAllowListIsRefusedEverywhere(t *testing.T) {
	f := newFixture(t, "192.0.2.0/24") // the test client 10.8.0.5 is outside
	for i, p := range []struct{ method, path string }{
		{"GET", "/"}, {"GET", "/assets/app.js"}, {"GET", "/admin/api/v1/me"}, {"POST", "/admin/api/v1/login"},
	} {
		w := f.do(p.method, p.path, `{"adminId":"kim","password":"correct-horse-1"}`, jsonCT)
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), `"code":"FORBIDDEN"`) {
			t.Fatalf("%s %s: %d %s", p.method, p.path, w.Code, w.Body)
		}
		rows := f.audits(audit.ActionAdminIPRejected)
		if len(rows) != i+1 {
			t.Fatalf("%s: ip_rejected rows = %d", p.path, len(rows))
		}
		if r := rows[i]; r.Target != p.path || r.RemoteAddr != "10.8.0.5:40000" || r.Actor != audit.ActorAnonymous || r.Detail != p.method {
			t.Fatalf("%s: row %+v", p.path, r)
		}
	}
	if n := len(f.audits(audit.ActionAdminLoginRejected)) + len(f.audits(audit.ActionAdminOTPSetupIssued)); n != 0 {
		t.Fatalf("a refused request reached the login (%d rows)", n)
	}
}

func TestScreenAndUnknownPaths(t *testing.T) {
	f := newFixture(t, "10.8.0.0/24")
	for _, p := range []string{"/", "/bikes", "/some/deep/link"} {
		w := f.do("GET", p, "", nil)
		if w.Code != http.StatusOK || w.Body.String() != "<html>admin</html>" {
			t.Errorf("%s: %d %q, want the admin screen", p, w.Code, w.Body)
		}
		if w.Header().Get("X-Frame-Options") != "DENY" || !strings.Contains(w.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") {
			t.Errorf("%s: no framing protection: %v", p, w.Header())
		}
	}
	if w := f.do("GET", "/assets/app.js", "", nil); w.Body.String() != "console.log('admin')" {
		t.Errorf("asset: %q", w.Body)
	}
	if w := f.do("POST", "/", "", nil); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST /: %d", w.Code)
	}
	w := f.do("GET", "/admin/api/v1/nothing", "", nil)
	if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), `"code":"NOT_FOUND"`) {
		t.Errorf("unknown API path: %d %s", w.Code, w.Body)
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("API answers must not be cached: %v", w.Header())
	}
	if w := f.do("POST", "/admin/api/v1/login", `{"adminId":`, jsonCT); w.Code != http.StatusBadRequest ||
		!strings.Contains(w.Body.String(), `"code":"BAD_REQUEST"`) {
		t.Errorf("broken JSON: %d %s", w.Code, w.Body)
	}
}

func TestWithoutScreenFiles(t *testing.T) {
	f := newFixture(t, "10.8.0.0/24")
	s := &admin.Server{Ops: f.ops, Audit: f.rec, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Allow: []netip.Prefix{netip.MustParsePrefix("10.8.0.0/24")}}
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "10.8.0.5:1"
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("no screen: %d", w.Code)
	}
	// Built without the screen (only .gitkeep): a clear message instead of a listing.
	h := admin.StaticHandler(fstest.MapFS{".gitkeep": {}})
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "make web") {
		t.Fatalf("empty screen: %d %q", w.Code, w.Body)
	}
}

func TestDeadSessionCookieIsRecordedOnceAndCleared(t *testing.T) {
	f := newFixture(t, "10.8.0.0/24")
	c := f.session()
	f.clock.Advance(30 * time.Minute)
	w := f.do("GET", "/admin/api/v1/bikes", "", map[string]string{"Cookie": c.String()})
	if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), "UNAUTHENTICATED") {
		t.Fatalf("idle session: %d %s", w.Code, w.Body)
	}
	rows := f.audits(audit.ActionSessionRejected)
	if len(rows) != 1 || rows[0].Target != "/admin/api/v1/bikes" || strings.Contains(rows[0].Detail, c.Value) {
		t.Fatalf("session.rejected rows %+v", rows)
	}
	cleared := false
	for _, k := range w.Result().Cookies() {
		cleared = cleared || (k.Name == admin.SessionCookie && k.MaxAge < 0)
	}
	if !cleared {
		t.Fatalf("dead cookie not cleared: %v", w.Header().Values("Set-Cookie"))
	}
}
