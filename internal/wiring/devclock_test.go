package wiring

// DEV_CLOCK_ADJUSTABLE: 개발 서버의 시계를 앞으로 옮기는 경로 (화면 시험에서 47분 이용을 보이려고).
// 켰을 때만 경로가 있고, 모듈과 모의 어댑터가 모두 같은 시계를 쓰며, 운영 설정은 켜지 않는다.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"campusmobility/internal/testkit"
)

func TestCheckRefusesTheAdjustableClockInProduction(t *testing.T) {
	c := devConfig()
	c.DevClockAdjustable = true
	if err := c.Check(); err != nil {
		t.Fatalf("development may move its clock: %v", err)
	}
	p := prodConfig()
	p.DevClockAdjustable = true
	if ps := problems(t, p.Check()); !hasProblem(ps, "DEV_CLOCK_ADJUSTABLE is set") {
		t.Fatalf("production with an adjustable clock must be refused, got %q", ps)
	}
}

func serve(app *App, method, path, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	app.Handler.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
	return rec
}

func TestClockRoutesOnlyWhenAdjustable(t *testing.T) {
	pool := testkit.DB(t)
	clk := testkit.NewClock()
	c := devConfig()
	c.VendorNotifyDelay = time.Hour // no notification leaves this test
	app, err := Build(context.Background(), pool, clk, c, discard())
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if app.DevClock != nil || app.Clock != clk {
		t.Fatalf("clock %T, dev clock %v: the given clock must be used as it is", app.Clock, app.DevClock)
	}
	for _, path := range []string{"/dev/clock/advance", "/dev/clock/reset"} {
		if rec := serve(app, http.MethodPost, path, `{"minutes": 47}`); rec.Code != http.StatusNotFound {
			t.Errorf("POST %s = %d without DEV_CLOCK_ADJUSTABLE, want 404", path, rec.Code)
		}
	}
}

func TestAdjustableClockIsTheClockOfEverything(t *testing.T) {
	pool := testkit.DB(t)
	clk := testkit.NewClock()
	c := devConfig()
	c.DevClockAdjustable = true
	c.VendorNotifyDelay = time.Hour
	app, err := Build(context.Background(), pool, clk, c, discard())
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if app.DevClock == nil || app.Clock != app.DevClock {
		t.Fatalf("app clock %T, want the adjustable clock", app.Clock)
	}

	rec := serve(app, http.MethodPost, "/dev/clock/advance", `{"minutes": 47}`)
	var out struct{ Now string }
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		t.Fatalf("advance: %d %s", rec.Code, rec.Body.String())
	}
	want := clk.Now().Add(47 * time.Minute)
	if out.Now != want.Format(time.RFC3339) || !app.Clock.Now().Equal(want) {
		t.Fatalf("now %s (app %s), want %s", out.Now, app.Clock.Now(), want)
	}
	if rec := serve(app, http.MethodGet, "/dev/clock/advance", ""); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET advance = %d, want 405", rec.Code)
	}
	if rec := serve(app, http.MethodPost, "/dev/clock/advance", `{"minutes": 0}`); rec.Code != http.StatusBadRequest {
		t.Errorf("advance 0 = %d, want 400", rec.Code)
	}

	// The mock manufacturer reports the lock time from the same clock.
	if err := app.MockVendor.Unlock(context.Background(), "B001", "r1"); err != nil {
		t.Fatal(err)
	}
	if err := app.MockVendor.Lock("B001"); err != nil {
		t.Fatal(err)
	}
	st, err := app.MockVendor.GetStatus(context.Background(), "B001")
	if err != nil || st.LockedAt == nil || !st.LockedAt.Equal(want) {
		t.Fatalf("lock time %v (%v), want the advanced %s", st.LockedAt, err, want)
	}

	if rec := serve(app, http.MethodPost, "/dev/clock/reset", ""); rec.Code != http.StatusOK || !app.Clock.Now().Equal(clk.Now()) {
		t.Fatalf("reset: %d, now %s", rec.Code, app.Clock.Now())
	}
}
