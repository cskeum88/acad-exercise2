package skeleton_test

// 화면 확인용 확장 (12-10): 로그인·로그아웃, 반납과 요금 확정, 다시 예약.
// 요금 규칙 파일·추가 요금 결제(3단계)와 실제 학교 로그인(5단계)은 그 단계에서 보탠다.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"testing"
	"time"

	"campusmobility/internal/adapter/pg"
	"campusmobility/internal/entry/public"
	"campusmobility/internal/wiring"
)

// browser is an HTTP client with cookies that does not follow redirects, so
// each hop of the login can be checked.
type browser struct {
	t      *testing.T
	base   string
	client *http.Client
}

func newBrowser(t *testing.T, e *env) *browser {
	jar, _ := cookiejar.New(nil)
	return &browser{t: t, base: e.srv.URL, client: &http.Client{
		Jar:           jar,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (b *browser) do(method, path string, form url.Values) *http.Response {
	b.t.Helper()
	var req *http.Request
	if form != nil {
		req, _ = http.NewRequest(method, b.base+path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		req, _ = http.NewRequest(method, b.base+path, nil)
	}
	res, err := b.client.Do(req)
	if err != nil {
		b.t.Fatalf("%s %s: %v", method, path, err)
	}
	res.Body.Close()
	return res
}

func location(t *testing.T, res *http.Response) string {
	t.Helper()
	if res.StatusCode != http.StatusFound {
		t.Fatalf("status = %d, want 302", res.StatusCode)
	}
	return res.Header.Get("Location")
}

// login walks the whole school login and returns the callback URL it used.
func (b *browser) login(userID, password string) string {
	b.t.Helper()
	page := location(b.t, b.do("GET", "/auth/login", nil))
	u, _ := url.Parse(page)
	if u.Path != "/dev/schoolauth/login" {
		b.t.Fatalf("login goes to %s", page)
	}
	if res := b.do("GET", page, nil); res.StatusCode != http.StatusOK {
		b.t.Fatalf("school login page: %d", res.StatusCode)
	}
	form := url.Values{
		"state": {u.Query().Get("state")}, "redirect_uri": {u.Query().Get("redirect_uri")},
		"user_id": {userID}, "password": {password},
	}
	res := b.do("POST", "/dev/schoolauth/login", form)
	if res.StatusCode != http.StatusFound {
		return ""
	}
	callback := location(b.t, res)
	if home := location(b.t, b.do("GET", callback, nil)); home != "/" {
		b.t.Fatalf("after callback: %s", home)
	}
	return callback
}

func (b *browser) me() (int, string) {
	b.t.Helper()
	req, _ := http.NewRequest("GET", b.base+"/api/v1/me", nil)
	res, err := b.client.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	defer res.Body.Close()
	var m public.Me
	if res.StatusCode == http.StatusOK {
		_ = decodeBody(res, &m)
	}
	return res.StatusCode, m.UserId
}

func TestLoginLogout(t *testing.T) {
	e := newEnvWith(t, func(c *wiring.Config) { c.AllowDevHeader = false })
	b := newBrowser(t, e)

	if st, _ := b.me(); st != http.StatusUnauthorized {
		t.Fatalf("before login: %d", st)
	}
	// 비밀번호가 틀리면 학교 화면에 남고 코드가 나오지 않는다.
	if cb := b.login("20260003", "wrong"); cb != "" {
		t.Fatal("wrong password must not log in")
	}
	if cb := b.login("19990001", demoPassword); cb != "" {
		t.Fatal("unknown account must not log in")
	}

	callback := b.login("20260003", demoPassword)
	if st, id := b.me(); st != http.StatusOK || id != "20260003" {
		t.Fatalf("after login: %d %s", st, id)
	}
	// 학교가 준 코드는 한 번만 쓸 수 있다.
	if loc := location(t, b.do("GET", callback, nil)); loc != "/?login=failed" {
		t.Fatalf("reused code: %s", loc)
	}
	// state가 다르면 거절한다 (다른 사이트가 시작한 로그인).
	if loc := location(t, b.do("GET", "/auth/callback?code=x&state=forged", nil)); loc != "/?login=failed" {
		t.Fatalf("forged state: %s", loc)
	}

	// 로그아웃하면 세션이 지워져, 쿠키를 다시 보내도 통하지 않는다.
	base, _ := url.Parse(e.srv.URL)
	var session string
	for _, c := range b.client.Jar.Cookies(base) {
		if c.Name == public.SessionCookie {
			session = c.Value
		}
	}
	if session == "" {
		t.Fatal("no session cookie")
	}
	if res := b.do("POST", "/auth/logout", nil); res.StatusCode != http.StatusNoContent {
		t.Fatalf("logout: %d", res.StatusCode)
	}
	if st, _ := b.me(); st != http.StatusUnauthorized {
		t.Fatalf("after logout: %d", st)
	}
	r := e.call("", "GET", "/api/v1/me", nil, map[string]string{"Cookie": public.SessionCookie + "=" + session})
	expect(t, r, http.StatusUnauthorized, "UNAUTHENTICATED")

	// 테스트용 헤더는 설정으로 켜지 않으면 무시된다.
	expect(t, e.call(userA, "GET", "/api/v1/me", nil, nil), http.StatusUnauthorized, "UNAUTHENTICATED")
	// 학교 로그인 화면은 이 사이트 안으로만 돌려보낸다.
	if res := b.do("GET", "/dev/schoolauth/login?state=s&redirect_uri=https://evil.example/cb", nil); res.StatusCode != http.StatusBadRequest {
		t.Fatalf("open redirect: %d", res.StatusCode)
	}
}

// ride takes a rental to in_use and returns it.
func (e *env) ride(user, bike string) public.Rental {
	e.t.Helper()
	r := e.reserve(user, bike)
	expect(e.t, e.pay(user, r.Id, pg.MockAuthOK), http.StatusOK, "")
	expect(e.t, e.unlock(user, r.Id, bike), http.StatusAccepted, "")
	eventually(e.t, 5*time.Second, "in_use", func() bool {
		cur := e.call(user, "GET", "/api/v1/rentals/current", nil, nil)
		return cur.status == http.StatusOK && decode[public.Rental](e.t, cur).State == public.InUse
	})
	return r
}

func (e *env) rental(user, id string) public.Rental {
	e.t.Helper()
	r := e.call(user, "GET", "/api/v1/rentals/"+id, nil, nil)
	expect(e.t, r, http.StatusOK, "")
	return decode[public.Rental](e.t, r)
}

// 찾기 → 예약 → 결제 → 잠금 해제 → 이용 → 반납 → 다시 예약.
func TestReturnAndReserveAgain(t *testing.T) {
	e := newEnv(t)
	r := e.ride(userA, "B003")

	e.clock.Advance(12 * time.Minute)
	cur := decode[public.Rental](t, e.call(userA, "GET", "/api/v1/rentals/current", nil, nil))
	if cur.CurrentFareKrw == nil || *cur.CurrentFareKrw != 1000 {
		t.Fatalf("running fare: %+v", cur.CurrentFareKrw)
	}

	// 화면의 "반납하기 (모의)" 버튼 = 이용자가 자물쇠를 잠근다.
	expect(t, e.call("", "POST", "/dev/vendor/bikes/B003/lock", nil, nil), http.StatusAccepted, "")
	eventually(t, 5*time.Second, "settled by the lock notice", func() bool {
		return e.rental(userA, r.Id).State == public.Settled
	})
	got := e.rental(userA, r.Id)
	if got.RideMinutes == nil || *got.RideMinutes != 12 || got.FareKrw == nil || *got.FareKrw != 1000 ||
		got.ExtraKrw == nil || *got.ExtraKrw != 0 || got.LockedAt == nil {
		t.Fatalf("receipt: %+v", got)
	}
	expect(t, e.call(userA, "GET", "/api/v1/rentals/current", nil, nil), http.StatusNoContent, "")
	if n, sum := e.ledgerCount(r.Id); n != 1 || sum != 1000 {
		t.Fatalf("ledger = %d entries, %d won", n, sum)
	}
	// 남의 영수증은 "없음"으로 답한다.
	expect(t, e.call(userB, "GET", "/api/v1/rentals/"+r.Id, nil, nil), http.StatusNotFound, "RENTAL_NOT_FOUND")

	eventually(t, 5*time.Second, "B003 is available again", func() bool {
		return available(t, decode[public.BikeList](t, e.call(userB, "GET", "/api/v1/bikes", nil, nil)), "B003")
	})
	again := e.reserve(userA, "B003")
	if again.Id == r.Id || again.State != public.PaymentPending {
		t.Fatalf("reserve again: %+v", again)
	}
}

// 30분을 넘으면 10분마다 300원: 47분 = 1,600원, 600원은 미수금으로 남는다.
func TestOverTimeFare(t *testing.T) {
	e := newEnv(t)
	r := e.ride(userA, "B007")
	e.clock.Advance(47 * time.Minute)
	if err := e.app.MockVendor.Lock("B007"); err != nil {
		t.Fatal(err)
	}
	eventually(t, 5*time.Second, "due", func() bool { return e.rental(userA, r.Id).State == public.Due })
	got := e.rental(userA, r.Id)
	if *got.FareKrw != 1600 || *got.ExtraKrw != 600 || *got.RideMinutes != 47 {
		t.Fatalf("fare: %d extra %d minutes %d", *got.FareKrw, *got.ExtraKrw, *got.RideMinutes)
	}
	// 미수금 건은 화면이 계속 보여 준다 (추가 요금 결제는 3단계).
	cur := e.call(userA, "GET", "/api/v1/rentals/current", nil, nil)
	if decode[public.Rental](t, cur).State != public.Due {
		t.Fatalf("current: %s", cur.body)
	}
}

// 잠금 통보가 끊겨도 1분마다 조회해 반납된다.
func TestReturnNoticeLost(t *testing.T) {
	e := newEnv(t)
	r := e.ride(userA, "B009")
	e.app.MockVendor.Wait()
	e.app.MockVendor.DropNotifications(true)

	e.clock.Advance(5 * time.Minute)
	if err := e.app.MockVendor.Lock("B009"); err != nil {
		t.Fatal(err)
	}
	if st := e.state(r.Id); st != "in_use" {
		t.Fatalf("without a notice the ride goes on until the check: %s", st)
	}
	if err := e.app.Rentals.CheckDue(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := e.rental(userA, r.Id); got.State != public.Settled || *got.RideMinutes != 5 {
		t.Fatalf("after the check: %+v", got)
	}
}

func decodeBody(res *http.Response, v any) error { return json.NewDecoder(res.Body).Decode(v) }

// 3분 안에 결제하지 않은 예약은 취소·만료되어 자전거가 풀린다 (2단계 규칙 중 먼저 당겨 온 것).
func TestUnpaidReservationExpires(t *testing.T) {
	e := newEnv(t)
	r := e.reserve(userA, "B005")
	ctx := context.Background()

	e.clock.Advance(3 * time.Minute) // 마감 시각 그 자체는 아직 유효
	if err := e.app.Rentals.CheckDue(ctx); err != nil {
		t.Fatal(err)
	}
	if st := e.state(r.Id); st != "payment_pending" {
		t.Fatalf("at the deadline: %s", st)
	}
	e.clock.Advance(time.Second)
	if err := e.app.Rentals.CheckDue(ctx); err != nil {
		t.Fatal(err)
	}
	if st := e.state(r.Id); st != "cancelled" {
		t.Fatalf("after the deadline: %s", st)
	}
	expect(t, e.call(userA, "GET", "/api/v1/rentals/current", nil, nil), http.StatusNoContent, "")
	e.reserve(userB, "B005") // 자전거가 다시 풀렸다
}

// 재시작 뒤 확인 시각이 빠진 이용 중인 건도 다시 확인해 반납된다.
func TestResumeAfterRestart(t *testing.T) {
	e := newEnv(t)
	r := e.ride(userA, "B006")
	e.app.MockVendor.Wait()
	e.app.MockVendor.DropNotifications(true)
	ctx := context.Background()
	if _, err := e.pool.Exec(ctx, `UPDATE rentals SET next_check_at = NULL WHERE id = $1`, r.Id); err != nil {
		t.Fatal(err)
	}
	e.clock.Advance(20 * time.Minute)
	if err := e.app.MockVendor.Lock("B006"); err != nil {
		t.Fatal(err)
	}
	if err := e.app.Rentals.CheckDue(ctx); err != nil {
		t.Fatal(err)
	}
	if st := e.state(r.Id); st != "in_use" {
		t.Fatalf("lost check time: nothing looks at it: %s", st)
	}
	if err := e.app.Rentals.ResumeAfterRestart(ctx); err != nil {
		t.Fatal(err)
	}
	if err := e.app.Rentals.CheckDue(ctx); err != nil {
		t.Fatal(err)
	}
	if got := e.rental(userA, r.Id); got.State != public.Settled || *got.RideMinutes != 20 {
		t.Fatalf("after resume: %+v", got)
	}
}
