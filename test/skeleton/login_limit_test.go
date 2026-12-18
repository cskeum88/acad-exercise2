package skeleton_test

// 5단계 로그인 (F01): 로그인 없이는 예약 불가, 그리고 로그인 시도 제한.
//   - 이용 건 경로와 /api/v1/me 는 세션 쿠키가 없거나, 위조됐거나, 만료됐으면 401 UNAUTHENTICATED.
//     자전거 목록(GET /api/v1/bikes)은 지금처럼 로그인 없이 보인다.
//   - 같은 학번·교번으로 15분 안에 5번 틀리면 15분 동안 맞는 비밀번호로도 로그인할 수 없다.
//     거절은 모두 감사 기록(login.rejected)에 남고, 학번이 아니라 사람 번호만 남는다.

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"campusmobility/internal/adapter/pg"
	"campusmobility/internal/entry/public"
	"campusmobility/internal/shared/audit"
	"campusmobility/internal/wiring"
)

const userF = "20260005" // 학생 F: 로그인 시도 제한용 데모 계정

// 끝났다는 기준 "로그인 없이는 예약 불가": 이용 건 경로 모두와 /api/v1/me.
func TestRentalEndpointsNeedALogin(t *testing.T) {
	e := newEnvWith(t, func(c *wiring.Config) { c.AllowDevHeader = false })
	b := newBrowser(t, e)
	b.login(userA, demoPassword)
	session := b.session()
	valid := map[string]string{"Cookie": public.SessionCookie + "=" + session}

	// Control: the same cookie works while the session lives, so the 401s below
	// come from the session, not from a broken request.
	expect(t, e.call("", "GET", "/api/v1/me", nil, valid), http.StatusOK, "")
	e.clock.Advance(wiring.DefaultConfig().SessionTTL) // the session ends at exactly its TTL

	const id = "R-anything" // the login is checked before the rental is looked up
	endpoints := []struct {
		method, path string
		body         any
	}{
		{"POST", "/api/v1/rentals", public.CreateRentalRequest{BikeId: "B001"}},
		{"GET", "/api/v1/rentals/current", nil},
		{"GET", "/api/v1/rentals/" + id, nil},
		{"POST", "/api/v1/rentals/" + id + "/payment", public.ConfirmPaymentRequest{AuthToken: pg.MockAuthOK}},
		{"POST", "/api/v1/rentals/" + id + "/unlock", public.UnlockRequest{BikeId: "B001"}},
		{"POST", "/api/v1/rentals/" + id + "/cancel", nil},
		{"POST", "/api/v1/rentals/" + id + "/extra-payment", public.ConfirmPaymentRequest{AuthToken: pg.MockAuthOK}},
		{"GET", "/api/v1/rentals", nil},
		{"POST", "/api/v1/rentals/" + id + "/fault", public.FaultReportRequest{Kind: public.Tire}},
		{"GET", "/api/v1/credits", nil},
		{"POST", "/api/v1/consents", public.ConsentRequest{Documents: []public.ConsentedDocument{{Kind: public.Terms, Version: "1"}}}},
		{"GET", "/api/v1/me", nil},
	}
	cookies := []struct {
		name   string
		header map[string]string
	}{
		{"no cookie", nil},
		{"forged cookie", map[string]string{"Cookie": public.SessionCookie + "=forged-" + strings.Repeat("x", 40)}},
		{"expired cookie", valid},
		{"dev header without the test switch", map[string]string{public.DevUserHeader: userA}},
	}
	for _, c := range cookies {
		for _, ep := range endpoints {
			t.Run(c.name+" "+ep.method+" "+ep.path, func(t *testing.T) {
				expect(t, e.call("", ep.method, ep.path, ep.body, c.header), http.StatusUnauthorized, "UNAUTHENTICATED")
			})
		}
		// The shared bike list, the fee rule, the published documents and logging out need no login.
		t.Run(c.name+" bike list", func(t *testing.T) {
			expect(t, e.call("", "GET", "/api/v1/bikes", nil, c.header), http.StatusOK, "")
		})
		for _, path := range []string{"/api/v1/fee-rule", "/api/v1/legal-documents"} {
			t.Run(c.name+" "+path, func(t *testing.T) {
				expect(t, e.call("", "GET", path, nil, c.header), http.StatusOK, "")
			})
		}
		t.Run(c.name+" logout", func(t *testing.T) {
			expect(t, e.call("", "POST", "/auth/logout", nil, c.header), http.StatusNoContent, "")
		})
	}

	var rentals int
	if err := e.pool.QueryRow(context.Background(), `SELECT count(*) FROM rentals`).Scan(&rentals); err != nil {
		t.Fatal(err)
	}
	if rentals != 0 {
		t.Fatalf("rentals = %d: a reservation was made without a login", rentals)
	}
}

// schoolLogin posts the school login form and returns the status, the body and where it sends the browser.
func (b *browser) schoolLogin(userID, password string) (int, string, string) {
	b.t.Helper()
	page := location(b.t, b.do("GET", "/auth/login", nil))
	u, _ := url.Parse(page)
	form := url.Values{
		"state": {u.Query().Get("state")}, "redirect_uri": {u.Query().Get("redirect_uri")},
		"user_id": {userID}, "password": {password},
	}
	req, _ := http.NewRequest("POST", b.base+"/dev/schoolauth/login", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := b.client.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(body), res.Header.Get("Location")
}

const (
	wrongMessage  = "학번이나 비밀번호가 맞지 않아요."
	lockedMessage = "로그인에 여러 번 실패해 이 학번·교번은 잠시 잠겼어요."
)

func TestFiveWrongPasswordsLockTheID(t *testing.T) {
	e := newEnvWith(t, func(c *wiring.Config) { c.AllowDevHeader = false })
	b := newBrowser(t, e)
	b.login(userF, demoPassword) // 학생 F has logged in before: the audit rows name the person
	person := e.person(userF)
	if st := b.do("POST", "/auth/logout", nil).StatusCode; st != http.StatusNoContent {
		t.Fatalf("logout: %d", st)
	}

	// 4 wrong passwords: refused, still open.
	for i := 1; i <= 4; i++ {
		st, body, _ := b.schoolLogin(userF, "wrong")
		if st != http.StatusUnauthorized || !strings.Contains(body, wrongMessage) || strings.Contains(body, lockedMessage) {
			t.Fatalf("wrong password %d: %d", i, st)
		}
		e.clock.Advance(time.Minute)
	}
	// The 5th locks it and already says when it opens: 09:04 + 15 minutes.
	st, body, _ := b.schoolLogin(userF, "wrong")
	if st != http.StatusTooManyRequests || !strings.Contains(body, lockedMessage) || !strings.Contains(body, "09:19부터 다시 로그인할 수 있어요.") {
		t.Fatalf("5th wrong password: %d %s", st, body)
	}
	// The 6th, with the right password, is refused the same way: no code is issued.
	e.clock.Advance(14*time.Minute + 59*time.Second)
	st, body, loc := b.schoolLogin(userF, demoPassword)
	if st != http.StatusTooManyRequests || loc != "" || !strings.Contains(body, "09:19부터") {
		t.Fatalf("right password while locked: %d location %q", st, loc)
	}
	if code, _ := b.me(); code != http.StatusUnauthorized {
		t.Fatalf("me while locked: %d", code)
	}
	// Other people are not locked (the limit is per ID, not per address).
	if cb := b.login(userB, demoPassword); cb == "" {
		t.Fatal("another student could not log in from the same address")
	}
	b.do("POST", "/auth/logout", nil)

	// Every refusal is in the audit log, by person id, never by 학번.
	rows := e.audits(audit.ActionLoginRejected)
	if len(rows) != 6 {
		t.Fatalf("login.rejected rows = %d, want 6: %+v", len(rows), rows)
	}
	until := "until 2026-12-14T09:19:00+09:00"
	for i, want := range []string{"failed", "failed", "failed", "failed", "failed+locked " + until, "locked " + until} {
		r := rows[i]
		if r.Actor != audit.ActorAnonymous || r.Target != "person:"+person || r.Result != audit.ResultRejected || r.Detail != want {
			t.Fatalf("row %d = %+v, want detail %q on person:%s", i, r, want, person)
		}
		fromTestClient(t, r)
		if strings.Contains(r.Actor+r.Target+r.Detail, userF) {
			t.Fatalf("row %d holds the 학번: %+v", i, r)
		}
	}

	// At exactly 15 minutes after the lock it opens, and the right password logs in.
	e.clock.Advance(time.Second)
	b.login(userF, demoPassword)
	if code, who := b.me(); code != http.StatusOK || who != userF {
		t.Fatalf("after the lock: %d %s", code, who)
	}
}

// 잠기기 전에 받은 일회용 코드라도, 잠긴 뒤에 돌아오면 거절한다 (계정 모듈이 콜백에서 다시 본다).
func TestCodeIssuedBeforeTheLockIsRefused(t *testing.T) {
	e := newEnvWith(t, func(c *wiring.Config) { c.AllowDevHeader = false })
	b := newBrowser(t, e)
	st, _, callback := b.schoolLogin(userF, demoPassword)
	if st != http.StatusFound || callback == "" {
		t.Fatalf("right password: %d", st)
	}
	attacker := newBrowser(t, e)
	for range 5 {
		attacker.schoolLogin(userF, "wrong")
	}
	if loc := location(t, b.do("GET", callback, nil)); loc != "/?login=failed" {
		t.Fatalf("callback after the lock goes to %q", loc)
	}
	if code, _ := b.me(); code != http.StatusUnauthorized {
		t.Fatalf("me: %d, want no session", code)
	}
	rows := e.audits(audit.ActionLoginRejected)
	last := rows[len(rows)-1]
	if last.Target != "/auth/callback" || last.Detail != "locked until 2026-12-14T09:15:00+09:00" {
		t.Fatalf("callback refusal = %+v", last)
	}
	fromTestClient(t, last)
}

// 없는 학번도 같게 세고 잠근다 (있는 학번인지 알려 주지 않는다). 감사 기록에는 누구인지 남지 않는다.
func TestUnknownIDIsLockedTheSameWay(t *testing.T) {
	e := newEnvWith(t, func(c *wiring.Config) { c.AllowDevHeader = false })
	b := newBrowser(t, e)
	for i := 1; i <= 5; i++ {
		st, _, _ := b.schoolLogin("19990001", "wrong")
		if want := map[bool]int{true: http.StatusTooManyRequests, false: http.StatusUnauthorized}[i == 5]; st != want {
			t.Fatalf("attempt %d: %d, want %d", i, st, want)
		}
	}
	for _, r := range e.audits(audit.ActionLoginRejected) {
		if r.Target != "" || strings.Contains(r.Detail, "19990001") {
			t.Fatalf("row names the entered ID: %+v", r)
		}
	}
}
