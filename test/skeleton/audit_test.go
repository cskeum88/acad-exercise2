package skeleton_test

// 1단계 기반: 감사 기록 쓰기 (architecture.md 8장, AD-S002).
// 거부된 요청(서명이 틀린 통보, 거절된 로그인, 통하지 않는 세션 쿠키)과 서버 시작이 남는다.

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"campusmobility/internal/adapter/pg"
	"campusmobility/internal/domain/rental"
	"campusmobility/internal/entry/public"
	"campusmobility/internal/shared/audit"
	"campusmobility/internal/shared/hooksig"
	"campusmobility/internal/wiring"
)

// audits returns the audit rows with the given action, oldest first.
func (e *env) audits(action string) []audit.Entry {
	e.t.Helper()
	rows, err := e.app.Audit.Between(context.Background(), time.Unix(0, 0), e.clock.Now().Add(time.Hour), 1000)
	if err != nil {
		e.t.Fatalf("audit rows: %v", err)
	}
	var out []audit.Entry
	for _, r := range rows {
		if r.Action == action {
			out = append(out, r)
		}
	}
	return out
}

func fromTestClient(t *testing.T, row audit.Entry) {
	t.Helper()
	if !strings.HasPrefix(row.RemoteAddr, "127.0.0.1:") {
		t.Fatalf("remote addr = %q, want the test client's address", row.RemoteAddr)
	}
}

func TestServerStartIsAudited(t *testing.T) {
	e := newEnv(t)
	rows := e.audits(audit.ActionServerStarted)
	if len(rows) != 1 {
		t.Fatalf("server.started rows = %d, want 1", len(rows))
	}
	if r := rows[0]; r.Actor != audit.ActorSystem || r.Result != audit.ResultOK ||
		r.Detail != "env=development pg=mock vendor=mock schoolauth=mock adminotp=mock" || !r.At.Equal(e.clock.Now()) {
		t.Fatalf("server.started row = %+v", r)
	}
}

// 서명이 틀린 통보는 401로 거절되고, 감사 기록에 하나씩 남으며, 상태는 그대로다.
func TestForgedVendorNoticeIsAudited(t *testing.T) {
	e := newEnv(t)
	r := e.reserve(userA, "B005")
	expect(t, e.pay(userA, r.Id, pg.MockAuthOK), http.StatusOK, "")

	body, _ := json.Marshal(map[string]string{"bikeId": "B005", "requestId": r.Id, "event": "unlocked"})
	now := e.clock.Now()
	post := func(sig string) int {
		t.Helper()
		req, _ := http.NewRequest("POST", e.srv.URL+"/hooks/vendor", bytes.NewReader(body))
		if sig != "" {
			req.Header.Set(hooksig.Header, sig)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}

	forged := []struct{ sig, reason string }{
		{hooksig.Sign(bytes.Repeat([]byte("x"), 32), now, body), hooksig.ErrMismatch.Error()},
		{hooksig.Sign(e.secret, now.Add(-10*time.Minute), body), hooksig.ErrExpired.Error()},
		{"", hooksig.ErrMalformed.Error()},
	}
	for i, f := range forged {
		if st := post(f.sig); st != http.StatusUnauthorized {
			t.Fatalf("forged #%d: status = %d, want 401", i, st)
		}
		rows := e.audits(audit.ActionHookSignatureRejected)
		if len(rows) != i+1 {
			t.Fatalf("forged #%d: audit rows = %d, want %d", i, len(rows), i+1)
		}
		row := rows[i]
		if row.Actor != audit.ActorVendor || row.Target != "/hooks/vendor" ||
			row.Result != audit.ResultRejected || row.Detail != f.reason {
			t.Fatalf("forged #%d: row = %+v", i, row)
		}
		fromTestClient(t, row)
		if got := e.state(r.Id); got != rental.Reserved {
			t.Fatalf("forged #%d changed the state to %s", i, got)
		}
		if n, _ := e.ledgerCount(r.Id); n != 1 {
			t.Fatalf("forged #%d: ledger entries = %d, want 1", i, n)
		}
	}

	// A genuine notice is not a rejected request.
	if st := post(hooksig.Sign(e.secret, now, body)); st != http.StatusOK {
		t.Fatalf("genuine notice: %d", st)
	}
	if n := len(e.audits(audit.ActionHookSignatureRejected)); n != len(forged) {
		t.Fatalf("audit rows after a genuine notice = %d, want %d", n, len(forged))
	}
}

// state가 다르거나 코드가 다시 쓰이면 로그인은 거절되고 감사 기록에 남는다.
func TestRejectedLoginIsAudited(t *testing.T) {
	e := newEnvWith(t, func(c *wiring.Config) { c.AllowDevHeader = false })
	b := newBrowser(t, e)

	if loc := location(t, b.do("GET", "/auth/callback?code=x&state=forged", nil)); loc != "/?login=failed" {
		t.Fatalf("forged state: %s", loc)
	}
	rows := e.audits(audit.ActionLoginRejected)
	if len(rows) != 1 {
		t.Fatalf("login.rejected rows = %d, want 1", len(rows))
	}
	if r := rows[0]; r.Actor != audit.ActorAnonymous || r.Target != "/auth/callback" ||
		r.Result != audit.ResultRejected || r.Detail != "state mismatch" {
		t.Fatalf("forged state row = %+v", r)
	}
	fromTestClient(t, rows[0])

	callback := b.login("20260003", demoPassword)
	if n := len(e.audits(audit.ActionLoginRejected)); n != 1 {
		t.Fatalf("a good login was recorded as rejected (%d rows)", n)
	}
	if loc := location(t, b.do("GET", callback, nil)); loc != "/?login=failed" {
		t.Fatalf("reused code: %s", loc)
	}
	rows = e.audits(audit.ActionLoginRejected)
	if len(rows) != 2 || rows[1].Detail != "code rejected" {
		t.Fatalf("reused code rows = %+v", rows)
	}
	fromTestClient(t, rows[1])
	if strings.Contains(rows[1].Target+rows[1].Detail, "code=") {
		t.Fatalf("the school's code leaked into the audit log: %+v", rows[1])
	}
}

// 통하지 않는 세션 쿠키는 401과 감사 기록. 쿠키가 없으면 남기지 않는다.
func TestRejectedSessionIsAudited(t *testing.T) {
	e := newEnvWith(t, func(c *wiring.Config) { c.AllowDevHeader = false })

	// No cookie at all: 401, but nothing is recorded (too noisy).
	expect(t, e.call("", "GET", "/api/v1/me", nil, nil), http.StatusUnauthorized, "UNAUTHENTICATED")
	expect(t, e.call("", "GET", "/api/v1/bikes", nil, nil), http.StatusOK, "")
	if n := len(e.audits(audit.ActionSessionRejected)); n != 0 {
		t.Fatalf("requests without a cookie were recorded: %d rows", n)
	}

	// A forged cookie: 401 and one row, without the cookie value. The
	// forwarded header is ignored: no reverse proxy is trusted here.
	const forged = "forged-session-token-value"
	r := e.call("", "GET", "/api/v1/me", nil, map[string]string{
		"Cookie": public.SessionCookie + "=" + forged, "X-Forwarded-For": "203.0.113.9",
	})
	expect(t, r, http.StatusUnauthorized, "UNAUTHENTICATED")
	rows := e.audits(audit.ActionSessionRejected)
	if len(rows) != 1 {
		t.Fatalf("session.rejected rows = %d, want 1", len(rows))
	}
	row := rows[0]
	if row.Actor != audit.ActorAnonymous || row.Target != "/api/v1/me" || row.Result != audit.ResultRejected {
		t.Fatalf("forged cookie row = %+v", row)
	}
	fromTestClient(t, row)
	if strings.Contains(row.Actor+row.Target+row.Detail+row.RemoteAddr, forged) {
		t.Fatalf("the cookie value leaked into the audit log: %+v", row)
	}
	// The dead cookie is cleared so it is not recorded again on every request.
	cleared := false
	for _, c := range (&http.Response{Header: r.header}).Cookies() {
		if c.Name == public.SessionCookie && c.MaxAge < 0 {
			cleared = true
		}
	}
	if !cleared {
		t.Fatalf("forged cookie not cleared: Set-Cookie = %q", r.header.Values("Set-Cookie"))
	}

	// A valid session is not recorded; the same cookie after it expires is.
	b := newBrowser(t, e)
	b.login("20260003", demoPassword)
	if st, id := b.me(); st != http.StatusOK || id != "20260003" {
		t.Fatalf("after login: %d %s", st, id)
	}
	if n := len(e.audits(audit.ActionSessionRejected)); n != 1 {
		t.Fatalf("a valid session was recorded as rejected (%d rows)", n)
	}
	e.clock.Advance(wiring.DefaultConfig().SessionTTL + time.Minute)
	if st, _ := b.me(); st != http.StatusUnauthorized {
		t.Fatalf("expired session: %d, want 401", st)
	}
	rows = e.audits(audit.ActionSessionRejected)
	if len(rows) != 2 || rows[1].Target != "/api/v1/me" || !rows[1].At.Equal(e.clock.Now()) {
		t.Fatalf("expired session rows = %+v", rows)
	}
	// The browser dropped the cleared cookie: the next request is a plain
	// "not logged in" and adds no row.
	if st, _ := b.me(); st != http.StatusUnauthorized {
		t.Fatalf("after the cookie was cleared: %d, want 401", st)
	}
	if n := len(e.audits(audit.ActionSessionRejected)); n != 2 {
		t.Fatalf("a cleared cookie was recorded again (%d rows)", n)
	}
}
