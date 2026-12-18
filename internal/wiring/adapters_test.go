package wiring

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"campusmobility/internal/adapter/pg"
	"campusmobility/internal/adapter/vendor"
	"campusmobility/internal/port"
	"campusmobility/internal/testkit"
)

// Stand-ins for the step-10 real adapters, to show that choosing "real"
// swaps adapters without touching anything outside this package.
type fakePayment struct{ port.Payment }
type fakeDevice struct{ port.Device }
type fakeAuth struct{ port.Auth }

func (fakeAuth) LoginURL(state, _ string) string {
	return "https://sso.example.ac.kr/login?state=" + state
}

func useFakeRealAdapters(t *testing.T) {
	t.Helper()
	p, d, a := realPayment, realDevice, realAuth
	t.Cleanup(func() { realPayment, realDevice, realAuth = p, d, a })
	realPayment = func(Config, port.Clock, *slog.Logger) (port.Payment, error) { return fakePayment{}, nil }
	realDevice = func(Config, port.Clock, *slog.Logger) (port.Device, error) { return fakeDevice{}, nil }
	realAuth = func(Config, port.Clock, *slog.Logger) (port.Auth, error) { return fakeAuth{}, nil }
}

func discard() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestRealAdaptersReplaceMocksAndDropDevRoutes(t *testing.T) {
	useFakeRealAdapters(t)
	pool := testkit.DB(t)
	c := devConfig()
	c.Adapters = AllAdapters(Real)
	if err := c.Check(); err != nil {
		t.Fatalf("with real adapters present, development must start: %v", err)
	}
	app, err := Build(context.Background(), pool, testkit.NewClock(), c, discard())
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if app.MockPG != nil || app.MockVendor != nil {
		t.Fatal("mock adapters built although real ones were chosen")
	}

	for _, r := range []struct{ method, path string }{
		{http.MethodGet, "/dev/schoolauth/login"},
		{http.MethodPost, "/dev/vendor/bikes/B001/lock"},
		{http.MethodPost, "/dev/vendor/bikes/B001/battery"},
		{http.MethodPost, "/dev/vendor/bikes/B001/position"},
		{http.MethodPost, "/dev/vendor/bikes/B001/jam"},
		{http.MethodPost, "/dev/vendor/outage"},
		{http.MethodPost, "/dev/pg/outage"},
	} {
		rec := httptest.NewRecorder()
		app.Handler.ServeHTTP(rec, httptest.NewRequest(r.method, r.path, nil))
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s %s = %d: mock-only route served with real adapters", r.method, r.path, rec.Code)
		}
	}

	// The account module now sends people to the (fake) real school login.
	rec := httptest.NewRecorder()
	app.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/auth/login", nil))
	if loc := rec.Header().Get("Location"); !strings.HasPrefix(loc, "https://sso.example.ac.kr/login") {
		t.Fatalf("login goes to %q (status %d), want the real school login", loc, rec.Code)
	}
}

func TestMockAdaptersServeDevRoutes(t *testing.T) {
	pool := testkit.DB(t)
	c := devConfig()
	c.VendorNotifyDelay = time.Hour // no notification leaves this test
	app, err := Build(context.Background(), pool, testkit.NewClock(), c, discard())
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if app.MockPG == nil || app.MockVendor == nil {
		t.Fatal("mock adapters missing")
	}
	rec := httptest.NewRecorder()
	app.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/dev/schoolauth/login?state=s&redirect_uri=/auth/callback", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("mock school login page = %d, want 200", rec.Code)
	}

	// Each outage route stops and starts its own system only.
	answers := func() [2]bool { // manufacturer, PG
		t.Helper()
		v, p := app.MockVendor.Ping(context.Background()), app.MockPG.Ping(context.Background())
		if (v != nil && !errors.Is(v, vendor.ErrDown)) || (p != nil && !errors.Is(p, pg.ErrDown)) {
			t.Fatalf("ping: manufacturer %v, PG %v", v, p)
		}
		return [2]bool{v == nil, p == nil}
	}
	for _, s := range []struct {
		path, body string
		want       [2]bool
	}{
		{"/dev/vendor/outage", `{"down": true}`, [2]bool{false, true}},
		{"/dev/vendor/outage", `{"down": false}`, [2]bool{true, true}},
		{"/dev/pg/outage", `{"down": true}`, [2]bool{true, false}},
		{"/dev/pg/outage", `{"down": false}`, [2]bool{true, true}},
	} {
		rec := httptest.NewRecorder()
		app.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, s.path, strings.NewReader(s.body)))
		if rec.Code != http.StatusNoContent {
			t.Fatalf("POST %s %s = %d, want 204", s.path, s.body, rec.Code)
		}
		if got := answers(); got != s.want {
			t.Errorf("after POST %s %s: manufacturer and PG answer %v, want %v", s.path, s.body, got, s.want)
		}
	}
}

func TestMixedAdaptersPickEachSystemSeparately(t *testing.T) {
	useFakeRealAdapters(t)
	c := devConfig()
	c.Adapters = Adapters{PG: Real, Vendor: Mock, SchoolAuth: Real}
	o, err := newOutside(c, testkit.NewClock(), discard())
	if err != nil {
		t.Fatalf("newOutside: %v", err)
	}
	if _, ok := o.payment.(fakePayment); !ok || o.mockPG != nil {
		t.Errorf("PG: got %T, want the real adapter", o.payment)
	}
	if o.mockVendor == nil || o.device != port.Device(o.mockVendor) {
		t.Errorf("manufacturer: got %T, want the mock", o.device)
	}
	if _, ok := o.auth.(fakeAuth); !ok {
		t.Errorf("school login: got %T, want the real adapter", o.auth)
	}
	if _, ok := o.devRoutes["/dev/schoolauth/login"]; ok {
		t.Error("mock login page registered with the real school login")
	}
	if _, ok := o.devRoutes["POST /dev/vendor/bikes/{id}/lock"]; !ok {
		t.Error("mock lock button missing with the mock manufacturer")
	}
	if _, ok := o.devRoutes["POST /dev/vendor/bikes/{id}/battery"]; !ok {
		t.Error("mock battery change missing with the mock manufacturer")
	}
	if _, ok := o.devRoutes["POST /dev/vendor/bikes/{id}/position"]; !ok {
		t.Error("mock bike move missing with the mock manufacturer")
	}
	if _, ok := o.devRoutes["POST /dev/vendor/bikes/{id}/jam"]; !ok {
		t.Error("mock jammed lock missing with the mock manufacturer")
	}
	if _, ok := o.devRoutes["POST /dev/vendor/outage"]; !ok {
		t.Error("mock manufacturer outage missing with the mock manufacturer")
	}
	if _, ok := o.devRoutes["POST /dev/pg/outage"]; ok {
		t.Error("mock PG outage registered with the real PG")
	}

	// The other way round: only the PG is a mock.
	c.Adapters = Adapters{PG: Mock, Vendor: Real, SchoolAuth: Real}
	if o, err = newOutside(c, testkit.NewClock(), discard()); err != nil {
		t.Fatalf("newOutside: %v", err)
	}
	if _, ok := o.devRoutes["POST /dev/pg/outage"]; !ok || len(o.devRoutes) != 1 {
		t.Errorf("with only the PG a mock: %d development routes, want the PG outage alone", len(o.devRoutes))
	}
}

func TestNewOutsideRefusesMissingAdapters(t *testing.T) {
	c := devConfig()
	c.Adapters = AllAdapters(Real) // real constructors are still nil
	c.DemoPassword = ""
	if _, err := newOutside(c, testkit.NewClock(), discard()); err == nil || !strings.Contains(err.Error(), "step 10") {
		t.Fatalf("want the step-10 error, got %v", err)
	}
	c.Adapters = AllAdapters(Mock)
	if _, err := newOutside(c, testkit.NewClock(), discard()); err == nil || !strings.Contains(err.Error(), "DEMO_PASSWORD") {
		t.Fatalf("mock school login without a demo password: got %v", err)
	}
}
