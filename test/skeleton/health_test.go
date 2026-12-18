package skeleton_test

// 9-1단계 상태 확인 (docs/implementation-plan.md 2장 9단계, AD-A001, api/openapi.yaml getHealth).
// 외부 감시 서비스가 로그인 없이 서버가 이용자를 받을 수 있는지 묻는다. 이유는 알려 주지 않는다.

import (
	"context"
	"net/http"
	"testing"
	"time"

	"campusmobility/internal/entry/public"
	"campusmobility/internal/shared/audit"
	"campusmobility/internal/wiring"
)

// health asks a second later than the last time, so the answer is a new one.
func (e *env) health(header map[string]string) resp {
	e.t.Helper()
	e.clock.Advance(time.Second)
	return e.call("", "GET", "/healthz", nil, header)
}

// runJobs runs the periodic jobs until the test ends.
func (e *env) runJobs() (stop func()) {
	e.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { e.app.Jobs.Run(ctx); close(done) }()
	stop = func() { cancel(); <-done }
	e.t.Cleanup(stop)
	eventually(e.t, 5*time.Second, "the periodic jobs to start", func() bool { return e.app.Jobs.Stuck() == "" })
	return stop
}

func wantHealth(t *testing.T, when string, r resp, ok bool) {
	t.Helper()
	status, body := http.StatusServiceUnavailable, `{"ok":false}`
	if ok {
		status, body = http.StatusOK, `{"ok":true}`
	}
	if got := string(r.body); r.status != status || got != body+"\n" && got != body {
		t.Fatalf("%s: %d %q, want %d %s", when, r.status, got, status, body)
	}
	if cc := r.header.Get("Cache-Control"); cc != "no-store" {
		t.Errorf("%s: Cache-Control = %q, want no-store", when, cc)
	}
	if c := r.header.Get("Set-Cookie"); c != "" {
		t.Errorf("%s: it sets a cookie: %s", when, c)
	}
}

func TestHealthz(t *testing.T) {
	e := newEnv(t)
	wantHealth(t, "before the periodic jobs run", e.health(nil), false)
	e.runJobs()
	wantHealth(t, "running", e.health(nil), true)

	// A cookie is not looked at: no database lookup, no audit row for a wrong one.
	wantHealth(t, "with a dead session cookie", e.health(map[string]string{"Cookie": public.SessionCookie + "=dead"}), true)
	if rows := e.audits(audit.ActionSessionRejected); len(rows) != 0 {
		t.Errorf("a cookie on the health check left %d audit rows", len(rows))
	}
	if r := e.call("", "HEAD", "/healthz", nil, nil); r.status != http.StatusOK || len(r.body) != 0 {
		t.Errorf("HEAD: %d %q, want 200 without a body", r.status, r.body)
	}
	if r := e.call("", "POST", "/healthz", nil, nil); r.status != http.StatusMethodNotAllowed {
		t.Errorf("POST: %d, want 405", r.status)
	}
}

// A PG or manufacturer outage pauses new reservations and nothing else (F43):
// the server still serves people, so the operator is not woken up for it.
func TestHealthzDuringAnOutsideOutage(t *testing.T) {
	e := newEnv(t)
	e.runJobs()
	for _, sys := range outsideSystems {
		sys.down(e, true)
	}
	e.watch()
	e.watch()
	if !e.app.Rentals.ReservationsPaused() {
		t.Fatal("reservations are not paused: this test checks nothing")
	}
	wantHealth(t, "the PG and the manufacturer are down", e.health(nil), true)
}

func TestHealthzWithoutTheDatabase(t *testing.T) {
	e := newEnv(t)
	stop := e.runJobs()
	wantHealth(t, "running", e.health(nil), true)
	stop()
	e.pool.Close()
	wantHealth(t, "database gone", e.health(nil), false)
	// The list comes from memory: the app still answers, so the watchdog,
	// which asks for it, does not restart the app for a database.
	expect(t, e.bikeList(""), http.StatusOK, "")
}

// Requests within the same second get the same answer without a new look.
func TestHealthzReusesTheAnswerForASecond(t *testing.T) {
	e := newEnv(t)
	stop := e.runJobs()
	wantHealth(t, "running", e.health(nil), true)
	stop()
	e.pool.Close()
	wantHealth(t, "database gone, the same second", e.call("", "GET", "/healthz", nil, nil), true)
	wantHealth(t, "database gone, a second later", e.health(nil), false)
}

// The development clock jumps when a test shows a long ride. No job took that
// long, so nothing is stuck and the watchdog does not restart the server.
func TestHealthzIgnoresJumpsOfTheDevelopmentClock(t *testing.T) {
	e := newEnvWith(t, func(c *wiring.Config) { c.DevClockAdjustable = true })
	e.runJobs()
	if _, err := e.app.DevClock.Advance(24 * time.Hour); err != nil {
		t.Fatal(err)
	}
	if got := e.app.Jobs.Stuck(); got != "" {
		t.Fatalf("the clock jumped a day: %s", got)
	}
	wantHealth(t, "a day later", e.health(nil), true)
}
