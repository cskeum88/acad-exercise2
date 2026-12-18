package wiring

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"testing/fstest"

	"golang.org/x/crypto/bcrypt"

	"campusmobility/internal/domain/ops"
	"campusmobility/internal/testkit"
)

func TestSeedDevAdmin(t *testing.T) {
	ctx := context.Background()
	pool := testkit.DB(t)
	clk := testkit.NewClock()
	c := devConfig()
	c.Ops.BcryptCost = bcrypt.MinCost

	// Never in production, never without a demo password.
	prod := c
	prod.Env = Production
	noPW := c
	noPW.DemoPassword = ""
	for name, cfg := range map[string]Config{"production": prod, "no demo password": noPW} {
		if created, err := SeedDevAdmin(ctx, pool, clk, cfg); err != nil || created {
			t.Fatalf("%s: created %v, err %v", name, created, err)
		}
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM admins`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("admins = %d (%v), want none", n, err)
	}

	c.DemoPassword = "demo-pass-1234"
	created, err := SeedDevAdmin(ctx, pool, clk, c)
	if err != nil || !created {
		t.Fatalf("first seed: created %v, err %v", created, err)
	}
	if created, err := SeedDevAdmin(ctx, pool, clk, c); err != nil || created {
		t.Fatalf("second seed: created %v, err %v", created, err)
	}

	// The demo administrator logs in with the demo password and is asked to
	// register the authenticator app; the password is stored one-way.
	o := ops.New(pool, clk, c.Ops)
	res, err := o.Login(ctx, DevAdminID, "demo-pass-1234", "")
	if err != nil || res.Setup == nil || res.Token != "" || res.Admin.Name != DevAdminName {
		t.Fatalf("demo admin login: %+v, %v", res, err)
	}
	var hash string
	if err := pool.QueryRow(ctx, `SELECT password_hash FROM admins WHERE id = $1`, DevAdminID).Scan(&hash); err != nil {
		t.Fatal(err)
	}
	if hash == "demo-pass-1234" || bcrypt.CompareHashAndPassword([]byte(hash), []byte("demo-pass-1234")) != nil {
		t.Fatalf("password is not stored as a bcrypt hash: %q", hash)
	}
	if _, err := o.Login(ctx, DevAdminID, "wrong-password", ""); !errors.Is(err, ops.ErrLoginFailed) {
		t.Fatalf("wrong password: %v", err)
	}
}

// The two listeners share no paths: admin paths only on AdminHandler, the
// user API and screen only on Handler (architecture.md 4장 조정 1).
func TestListenersAreSeparate(t *testing.T) {
	pool := testkit.DB(t)
	c := devConfig()
	c.WebFiles = fstest.MapFS{"index.html": {Data: []byte("user screen")}}
	c.AdminFiles = fstest.MapFS{"index.html": {Data: []byte("admin screen")}}
	c.AdminAllowCIDRs = []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}
	app, err := Build(context.Background(), pool, testkit.NewClock(), c, discard())
	if err != nil {
		t.Fatal(err)
	}
	serve := func(h http.Handler, method, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		req.RemoteAddr = "192.0.2.7:5000"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	for _, p := range []string{"/admin/api/v1/me", "/admin/api/v1/bikes", "/admin/", "/admin"} {
		if rec := serve(app.Handler, http.MethodGet, p); rec.Code != http.StatusNotFound {
			t.Errorf("public %s: %d %q, want 404", p, rec.Code, rec.Body.String())
		}
	}
	if rec := serve(app.Handler, http.MethodPost, "/admin/api/v1/login"); rec.Code != http.StatusNotFound {
		t.Errorf("public admin login: %d, want 404", rec.Code)
	}
	if rec := serve(app.Handler, http.MethodGet, "/"); rec.Body.String() != "user screen" {
		t.Errorf("public screen: %q", rec.Body.String())
	}

	if rec := serve(app.AdminHandler, http.MethodGet, "/admin/api/v1/me"); rec.Code != http.StatusUnauthorized {
		t.Errorf("admin me without a session: %d, want 401", rec.Code)
	}
	if rec := serve(app.AdminHandler, http.MethodGet, "/"); rec.Body.String() != "admin screen" {
		t.Errorf("admin screen: %q", rec.Body.String())
	}
	for _, p := range []string{"/api/v1/bikes", "/api/v1/me", "/auth/login", "/hooks/vendor"} {
		rec := serve(app.AdminHandler, http.MethodGet, p)
		if rec.Body.String() != "admin screen" {
			t.Errorf("admin listener %s: %d %q, want only the admin screen fallback", p, rec.Code, rec.Body.String())
		}
	}
}
