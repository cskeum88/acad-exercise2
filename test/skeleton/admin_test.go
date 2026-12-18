package skeleton_test

// 6단계 관리자 (docs/implementation-plan.md 2장): 관리자 리스너(허용 PC·VPN + 인증 앱,
// 30분 미사용 시 로그아웃), 자전거 현황, 이용 중지·재개. 끝났다는 기준은
// "허용 밖 요청은 거부되고 감사 기록에 남음". 관리자 경로는 관리자 포트에만 있다 (4장 조정 1).

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"golang.org/x/crypto/bcrypt"

	"campusmobility/internal/adapter/pg"
	"campusmobility/internal/entry/admin"
	"campusmobility/internal/entry/public"
	"campusmobility/internal/shared/audit"
	"campusmobility/internal/shared/totp"
	"campusmobility/internal/wiring"
)

const (
	adminID       = "kim"
	adminName     = "김운영"
	adminPassword = "operator-pass-1"
)

// adminEnv is the whole app with the admin listener on its own test server.
type adminEnv struct {
	*env
	adminSrv *httptest.Server
}

// newAdminEnv allows this computer on the admin listener (the test client is
// 127.0.0.1) unless change says otherwise, uses the real authenticator app
// check (RFC 6238) and adds one administrator.
func newAdminEnv(t *testing.T, change func(*wiring.Config)) *adminEnv {
	t.Helper()
	e := newEnvWith(t, func(c *wiring.Config) {
		c.AdminAllowCIDRs = []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32"), netip.MustParsePrefix("::1/128")}
		c.AdminFiles = fstest.MapFS{
			"index.html":      {Data: []byte("<html>admin screen</html>")},
			"assets/admin.js": {Data: []byte("admin-bundle")},
		}
		c.Ops.BcryptCost = bcrypt.MinCost
		c.Adapters.AdminOTP = wiring.Real
		if change != nil {
			change(c)
		}
	})
	if err := e.app.Ops.CreateAdmin(context.Background(), adminID, adminName, adminPassword); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(e.app.AdminHandler)
	t.Cleanup(srv.Close)
	return &adminEnv{env: e, adminSrv: srv}
}

// operator is a browser on an operator PC: it keeps the admin cookie.
type operator struct {
	e      *adminEnv
	client *http.Client
}

func (e *adminEnv) operator() *operator {
	jar, _ := cookiejar.New(nil)
	return &operator{e: e, client: &http.Client{Jar: jar}}
}

func (o *operator) do(method, path string, body any) resp {
	o.e.t.Helper()
	var rd io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		rd = bytes.NewReader(raw)
	}
	req, _ := http.NewRequest(method, o.e.adminSrv.URL+path, rd)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := o.client.Do(req)
	if err != nil {
		o.e.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	return resp{status: res.StatusCode, header: res.Header, body: raw}
}

func (o *operator) login(password, otp string) resp {
	body := admin.LoginRequest{AdminId: adminID, Password: password}
	if otp != "" {
		body.Otp = &otp
	}
	return o.do("POST", "/admin/api/v1/login", body)
}

func (o *operator) me() resp { return o.do("GET", "/admin/api/v1/me", nil) }

// code is the authenticator app's code d steps from now.
func (e *adminEnv) code(secret string, d int64) string {
	e.t.Helper()
	c, err := totp.Code(secret, totp.Step(e.clock.Now())+d)
	if err != nil {
		e.t.Fatal(err)
	}
	return c
}

// enroll walks the first login and the authenticator app registration and
// returns the key the app holds.
func (o *operator) enroll() string {
	o.e.t.Helper()
	r := o.login(adminPassword, "")
	expect(o.e.t, r, http.StatusAccepted, "")
	setup := decode[admin.OtpSetup](o.e.t, r)
	expect(o.e.t, o.do("POST", "/admin/api/v1/login/otp-setup",
		admin.OtpSetupConfirm{SetupToken: setup.SetupToken, Otp: o.e.code(setup.Secret, 0)}), http.StatusOK, "")
	return setup.Secret
}

// The development default is the mock authenticator app: the password alone
// logs in, there is no enrollment, and the login screen is told so. The real
// check above stays the one production uses (Config.Check refuses the mock).
func TestAdminMockAuthenticatorChecksOnlyThePassword(t *testing.T) {
	e := newAdminEnv(t, func(c *wiring.Config) { c.Adapters.AdminOTP = wiring.Mock })
	o := e.operator()

	opts := o.do("GET", "/admin/api/v1/login/options", nil)
	expect(t, opts, http.StatusOK, "")
	if got := decode[admin.LoginOptions](t, opts).Authenticator; got != admin.Mock {
		t.Errorf("login options authenticator = %q, want mock", got)
	}

	expect(t, o.login("wrong-password", ""), http.StatusUnauthorized, "LOGIN_FAILED")
	r := o.login(adminPassword, "")
	expect(t, r, http.StatusOK, "")
	if got := decode[admin.Admin](t, r); got.AdminId != adminID {
		t.Errorf("logged in as %q, want %q", got.AdminId, adminID)
	}
	expect(t, o.me(), http.StatusOK, "")
	// Any code is ignored, also a stale one from an earlier registration.
	expect(t, e.operator().login(adminPassword, "123456"), http.StatusOK, "")

	// Wrong passwords still lock the account.
	x := e.operator()
	for i := 0; i < 4; i++ {
		expect(t, x.login("wrong-password", ""), http.StatusUnauthorized, "LOGIN_FAILED")
	}
	expect(t, x.login("wrong-password", ""), http.StatusTooManyRequests, "LOGIN_LOCKED")
	expect(t, x.login(adminPassword, ""), http.StatusTooManyRequests, "LOGIN_LOCKED")
}

func TestAdminLoginOptionsWithTheRealApp(t *testing.T) {
	e := newAdminEnv(t, nil)
	opts := e.operator().do("GET", "/admin/api/v1/login/options", nil)
	expect(t, opts, http.StatusOK, "")
	if got := decode[admin.LoginOptions](t, opts).Authenticator; got != admin.App {
		t.Errorf("login options authenticator = %q, want app", got)
	}
}

func TestAdminEnrollmentAndLogin(t *testing.T) {
	e := newAdminEnv(t, nil)
	o := e.operator()

	expect(t, o.me(), http.StatusUnauthorized, "UNAUTHENTICATED")

	// First login: right password, no authenticator app yet → enrollment, no session.
	r := o.login(adminPassword, "")
	expect(t, r, http.StatusAccepted, "")
	setup := decode[admin.OtpSetup](t, r)
	if len(setup.Secret) != 32 || setup.SetupToken == "" || len(r.header.Values("Set-Cookie")) != 0 {
		t.Fatalf("setup %+v, cookies %q", setup, r.header.Values("Set-Cookie"))
	}
	u, err := url.Parse(setup.OtpauthUri)
	if err != nil || u.Scheme != "otpauth" || u.Query().Get("secret") != setup.Secret ||
		u.Query().Get("issuer") != totp.Issuer || u.Path != "/"+totp.Issuer+":"+adminID {
		t.Fatalf("otpauth uri %q (%v)", setup.OtpauthUri, err)
	}
	expect(t, o.me(), http.StatusUnauthorized, "UNAUTHENTICATED")

	// A wrong code does not finish the enrollment.
	expect(t, o.do("POST", "/admin/api/v1/login/otp-setup",
		admin.OtpSetupConfirm{SetupToken: setup.SetupToken, Otp: "000000"}), http.StatusUnauthorized, "OTP_SETUP_FAILED")

	// The code the app shows finishes it and logs in.
	r = o.do("POST", "/admin/api/v1/login/otp-setup", admin.OtpSetupConfirm{SetupToken: setup.SetupToken, Otp: e.code(setup.Secret, 0)})
	expect(t, r, http.StatusOK, "")
	if got := decode[admin.Admin](t, r); got != (admin.Admin{AdminId: adminID, Name: adminName, IdleTimeoutSeconds: 1800}) {
		t.Fatalf("admin %+v", got)
	}
	me := o.me()
	expect(t, me, http.StatusOK, "")
	if decode[admin.Admin](t, me).AdminId != adminID {
		t.Fatalf("me %s", me.body)
	}

	expect(t, o.do("POST", "/admin/api/v1/logout", nil), http.StatusNoContent, "")
	expect(t, o.me(), http.StatusUnauthorized, "UNAUTHENTICATED")

	// From now on: password and the app's code. The next step's code works
	// right away; the same code a second time does not.
	next := e.code(setup.Secret, 1)
	expect(t, o.login(adminPassword, ""), http.StatusUnauthorized, "LOGIN_FAILED")
	expect(t, o.login(adminPassword, next), http.StatusOK, "")
	expect(t, o.me(), http.StatusOK, "")
	expect(t, e.operator().login(adminPassword, next), http.StatusUnauthorized, "LOGIN_FAILED")

	// The audit log tells the story without secrets.
	if rows := e.audits(audit.ActionAdminOTPSetupIssued); len(rows) != 1 || rows[0].Actor != adminID {
		t.Errorf("otp_setup_issued %+v", rows)
	}
	if rows := e.audits(audit.ActionAdminOTPEnrolled); len(rows) != 1 || rows[0].Actor != adminID {
		t.Errorf("otp_enrolled %+v", rows)
	}
	if rows := e.audits(audit.ActionAdminLoginOK); len(rows) != 1 || rows[0].Actor != adminID || rows[0].Target != "/admin/api/v1/login" {
		t.Errorf("login_ok %+v", rows)
	}
	if rows := e.audits(audit.ActionAdminLogout); len(rows) != 1 || rows[0].Actor != adminID {
		t.Errorf("logout %+v", rows)
	}
	rejected := e.audits(audit.ActionAdminLoginRejected)
	if len(rejected) != 3 {
		t.Fatalf("login_rejected %+v, want the wrong setup code, the missing code and the reused code", rejected)
	}
	for i, target := range []string{"/admin/api/v1/login/otp-setup", "/admin/api/v1/login", "/admin/api/v1/login"} {
		if r := rejected[i]; r.Actor != adminID || r.Detail != "otp" || r.Target != target || r.Result != audit.ResultRejected {
			t.Errorf("login_rejected[%d] = %+v", i, r)
		}
		fromTestClient(t, rejected[i])
	}
	for _, r := range append(e.audits(audit.ActionAdminLoginOK), rejected...) {
		if strings.Contains(r.Detail+r.Target, adminPassword) || strings.Contains(r.Detail+r.Target, setup.Secret) {
			t.Fatalf("a secret leaked into the audit log: %+v", r)
		}
	}
}

func TestAdminLoginFailuresLockFor15Minutes(t *testing.T) {
	e := newAdminEnv(t, nil)
	o := e.operator()
	secret := o.enroll()
	e.clock.Advance(time.Minute)

	// Every wrong part gets the same answer.
	wrongPW := o.login("wrong-password", e.code(secret, 0))
	wrongCode := o.login(adminPassword, "000000")
	unknown := o.do("POST", "/admin/api/v1/login", admin.LoginRequest{AdminId: "nobody", Password: adminPassword})
	for _, r := range []resp{wrongPW, wrongCode, unknown} {
		expect(t, r, http.StatusUnauthorized, "LOGIN_FAILED")
		if !bytes.Equal(r.body, wrongPW.body) {
			t.Fatalf("answers differ: %s vs %s", r.body, wrongPW.body)
		}
	}

	// Two failures so far for kim; three more lock the account.
	expect(t, o.login("wrong-password", ""), http.StatusUnauthorized, "LOGIN_FAILED")
	expect(t, o.login("wrong-password", ""), http.StatusUnauthorized, "LOGIN_FAILED")
	expect(t, o.login("wrong-password", ""), http.StatusTooManyRequests, "LOGIN_LOCKED")

	// Locked: the right password and code are refused too, until 15 minutes pass.
	expect(t, o.login(adminPassword, e.code(secret, 0)), http.StatusTooManyRequests, "LOGIN_LOCKED")
	e.clock.Advance(14 * time.Minute)
	expect(t, o.login(adminPassword, e.code(secret, 0)), http.StatusTooManyRequests, "LOGIN_LOCKED")
	e.clock.Advance(time.Minute)
	expect(t, o.login(adminPassword, e.code(secret, 0)), http.StatusOK, "")
	expect(t, o.me(), http.StatusOK, "")

	var details []string
	for _, r := range e.audits(audit.ActionAdminLoginRejected) {
		details = append(details, r.Actor+":"+r.Detail)
	}
	want := []string{"kim:failed", "kim:otp", "anonymous:failed", "kim:failed", "kim:failed", "kim:failed+locked", "kim:locked", "kim:locked"}
	if strings.Join(details, " ") != strings.Join(want, " ") {
		t.Fatalf("login_rejected = %q, want %q", details, want)
	}
}

func TestAdminSessionIdleTimeout(t *testing.T) {
	e := newAdminEnv(t, nil)
	o := e.operator()
	secret := o.enroll()

	// Requests keep the session alive...
	for range 3 {
		e.clock.Advance(29 * time.Minute)
		expect(t, o.do("GET", "/admin/api/v1/bikes", nil), http.StatusOK, "")
	}
	// ...30 minutes without one end it.
	e.clock.Advance(30 * time.Minute)
	expect(t, o.me(), http.StatusUnauthorized, "UNAUTHENTICATED")
	if rows := e.audits(audit.ActionSessionRejected); len(rows) != 1 || rows[0].Target != "/admin/api/v1/me" {
		t.Fatalf("session.rejected %+v", rows)
	}

	// Even in constant use a session ends 12 hours after login.
	expect(t, o.login(adminPassword, e.code(secret, 0)), http.StatusOK, "")
	start := e.clock.Now()
	for e.clock.Now().Add(29 * time.Minute).Before(start.Add(12 * time.Hour)) {
		e.clock.Advance(29 * time.Minute)
		expect(t, o.me(), http.StatusOK, "")
	}
	e.clock.Advance(start.Add(12 * time.Hour).Sub(e.clock.Now()))
	expect(t, o.me(), http.StatusUnauthorized, "UNAUTHENTICATED")
}

func adminBike(t *testing.T, list admin.AdminBikeList, id string) admin.AdminBike {
	t.Helper()
	for _, b := range list.Bikes {
		if b.Id == id {
			return b
		}
	}
	t.Fatalf("bike %s not in the admin list", id)
	return admin.AdminBike{}
}

func (e *adminEnv) userList() public.BikeList {
	e.t.Helper()
	if err := e.app.Discovery.Sync(context.Background()); err != nil { // the every-second job
		e.t.Fatal(err)
	}
	r := e.call(userB, "GET", "/api/v1/bikes", nil, nil)
	expect(e.t, r, http.StatusOK, "")
	return decode[public.BikeList](e.t, r)
}

func TestAdminSuspendAndResumeReachUsers(t *testing.T) {
	e := newAdminEnv(t, nil)
	o := e.operator()
	reason := admin.ReasonRequest{Reason: "브레이크 고장 신고"}

	// Not logged in: nothing.
	expect(t, o.do("GET", "/admin/api/v1/bikes", nil), http.StatusUnauthorized, "UNAUTHENTICATED")
	expect(t, o.do("POST", "/admin/api/v1/bikes/B001/suspend", reason), http.StatusUnauthorized, "UNAUTHENTICATED")
	o.enroll()

	// The status view: one bike reserved by user A, the rest available. Each view is recorded.
	ride := e.reserve(userA, "B002")
	r := o.do("GET", "/admin/api/v1/bikes", nil)
	expect(t, r, http.StatusOK, "")
	list := decode[admin.AdminBikeList](t, r)
	if len(list.Bikes) != 10 || !list.AsOf.Equal(e.clock.Now()) {
		t.Fatalf("%d bikes as of %s", len(list.Bikes), list.AsOf)
	}
	if b := adminBike(t, list, "B001"); b.Status != admin.AdminBikeStatusAvailable || b.Suspended || b.Name != "정문 1" ||
		b.MapX != 120 || b.MapY != 420 || b.BatteryPercent != 92 {
		t.Fatalf("B001 %+v", b)
	}
	if b := adminBike(t, list, "B002"); b.Status != admin.AdminBikeStatusReserved {
		t.Fatalf("B002 %+v", b)
	}
	viewed := e.audits(audit.ActionAdminViewed)
	if len(viewed) != 1 || viewed[0].Actor != adminID || viewed[0].Target != "bikes" {
		t.Fatalf("admin.viewed %+v", viewed)
	}
	fromTestClient(t, viewed[0])

	// Suspend B001: users see it unavailable after the next sync and cannot reserve it.
	r = o.do("POST", "/admin/api/v1/bikes/B001/suspend", reason)
	expect(t, r, http.StatusOK, "")
	b := decode[admin.AdminBike](t, r)
	if !b.Suspended || b.Status != admin.AdminBikeStatusSuspended || *b.SuspendedReason != reason.Reason ||
		*b.SuspendedBy != adminID || !b.SuspendedAt.Equal(e.clock.Now()) {
		t.Fatalf("suspended B001 %+v", b)
	}
	if available(t, e.userList(), "B001") {
		t.Fatal("users still see the suspended B001 as available")
	}
	expect(t, e.call(userB, "POST", "/api/v1/rentals", public.CreateRentalRequest{BikeId: "B001"}, nil), http.StatusForbidden, "BIKE_UNAVAILABLE")

	// Suspending a reserved bike lets that rental go on to the end.
	r = o.do("POST", "/admin/api/v1/bikes/B002/suspend", admin.ReasonRequest{Reason: "점검 예정"})
	expect(t, r, http.StatusOK, "")
	if b := decode[admin.AdminBike](t, r); b.Status != admin.AdminBikeStatusReserved || !b.Suspended {
		t.Fatalf("suspended B002 with a rental %+v", b)
	}
	expect(t, e.pay(userA, ride.Id, pg.MockAuthOK), http.StatusOK, "")

	// Reasons are required, 1 to 200 characters; unknown bikes are 404.
	expect(t, o.do("POST", "/admin/api/v1/bikes/B003/suspend", admin.ReasonRequest{Reason: " "}), http.StatusBadRequest, "REASON_REQUIRED")
	expect(t, o.do("POST", "/admin/api/v1/bikes/B003/suspend", admin.ReasonRequest{Reason: strings.Repeat("가", 201)}), http.StatusBadRequest, "REASON_REQUIRED")
	expect(t, o.do("POST", "/admin/api/v1/bikes/B001/resume", admin.ReasonRequest{}), http.StatusBadRequest, "REASON_REQUIRED")
	expect(t, o.do("POST", "/admin/api/v1/bikes/B999/suspend", reason), http.StatusNotFound, "BIKE_NOT_FOUND")
	expect(t, o.do("POST", "/admin/api/v1/bikes/B999/resume", reason), http.StatusNotFound, "BIKE_NOT_FOUND")

	// Resume reverses it.
	r = o.do("POST", "/admin/api/v1/bikes/B001/resume", admin.ReasonRequest{Reason: "수리 완료"})
	expect(t, r, http.StatusOK, "")
	if b := decode[admin.AdminBike](t, r); b.Suspended || b.Status != admin.AdminBikeStatusAvailable || b.SuspendedReason != nil || b.SuspendedBy != nil {
		t.Fatalf("resumed B001 %+v", b)
	}
	if !available(t, e.userList(), "B001") {
		t.Fatal("users do not see the resumed B001")
	}
	expect(t, e.call(userB, "POST", "/api/v1/rentals", public.CreateRentalRequest{BikeId: "B001"}, nil), http.StatusCreated, "")

	// Each change is recorded with who, which bike and why.
	type row struct{ actor, target, detail string }
	got := func(action string) []row {
		var out []row
		for _, r := range e.audits(action) {
			fromTestClient(t, r)
			out = append(out, row{r.Actor, r.Target, r.Detail})
		}
		return out
	}
	if s := got(audit.ActionAdminBikeSuspended); len(s) != 2 || s[0] != (row{adminID, "B001", reason.Reason}) || s[1] != (row{adminID, "B002", "점검 예정"}) {
		t.Fatalf("bike_suspended %+v", s)
	}
	if s := got(audit.ActionAdminBikeResumed); len(s) != 1 || s[0] != (row{adminID, "B001", "수리 완료"}) {
		t.Fatalf("bike_resumed %+v", s)
	}
}

// 끝났다는 기준: 허용 밖 요청은 거부되고 감사 기록에 남는다. 화면 파일도 마찬가지다.
func TestAdminOutsideAllowListIsRefusedAndRecorded(t *testing.T) {
	e := newAdminEnv(t, func(c *wiring.Config) {
		c.AdminAllowCIDRs = []netip.Prefix{netip.MustParsePrefix("10.8.0.0/24")} // the test client is not in it
	})
	o := e.operator()
	reqs := []struct {
		method, path string
		body         any
	}{
		{"GET", "/", nil},
		{"GET", "/assets/admin.js", nil},
		{"GET", "/admin/api/v1/me", nil},
		{"POST", "/admin/api/v1/login", admin.LoginRequest{AdminId: adminID, Password: adminPassword}},
	}
	for i, q := range reqs {
		r := o.do(q.method, q.path, q.body)
		expect(t, r, http.StatusForbidden, "FORBIDDEN")
		if bytes.Contains(r.body, []byte("admin")) && !bytes.Contains(r.body, []byte("FORBIDDEN")) {
			t.Fatalf("%s leaked the screen: %s", q.path, r.body)
		}
		rows := e.audits(audit.ActionAdminIPRejected)
		if len(rows) != i+1 {
			t.Fatalf("%s: ip_rejected rows = %d, want %d", q.path, len(rows), i+1)
		}
		if row := rows[i]; row.Actor != audit.ActorAnonymous || row.Target != q.path || row.Result != audit.ResultRejected {
			t.Fatalf("%s: row %+v", q.path, row)
		}
		fromTestClient(t, rows[i])
	}
	if n := len(e.audits(audit.ActionAdminOTPSetupIssued)) + len(e.audits(audit.ActionAdminLoginRejected)); n != 0 {
		t.Fatalf("a refused request reached the login: %d rows", n)
	}
}

// The admin paths and screen exist only on the admin listener (4장 조정 1, R3).
func TestPublicListenerHasNoAdmin(t *testing.T) {
	e := newAdminEnv(t, nil)
	for _, q := range []struct{ method, path string }{
		{"GET", "/admin/api/v1/me"}, {"GET", "/admin/api/v1/bikes"}, {"POST", "/admin/api/v1/login"},
		{"POST", "/admin/api/v1/bikes/B001/suspend"}, {"GET", "/admin/"},
		{"GET", "/admin/api/v1/attention"}, {"POST", "/admin/api/v1/rentals/search"}, {"GET", "/admin/api/v1/rentals/x"},
		{"GET", "/admin/api/v1/rentals/x/person"}, {"POST", "/admin/api/v1/rentals/x/end"}, {"POST", "/admin/api/v1/rentals/x/refund/retry"},
		{"GET", "/admin/api/v1/faults"}, {"POST", "/admin/api/v1/faults/1/resolve"}, {"GET", "/admin/api/v1/payments/unpaid"},
		{"GET", "/admin/api/v1/payments/mismatches"}, {"POST", "/admin/api/v1/payments/mismatches/1/check"},
		{"GET", "/admin/api/v1/alerts"}, {"GET", "/admin/api/v1/fee-rules"}, {"GET", "/admin/api/v1/audit"},
	} {
		r := e.call("", q.method, q.path, admin.ReasonRequest{Reason: "x"}, nil)
		if r.status != http.StatusNotFound {
			t.Errorf("public %s %s: %d %s, want 404", q.method, q.path, r.status, r.body)
		}
	}
	if r := e.call("", "GET", "/assets/admin.js", nil, nil); bytes.Contains(r.body, []byte("admin-bundle")) {
		t.Fatal("the public listener served an admin screen file")
	}
	if r := e.call("", "GET", "/", nil, nil); bytes.Contains(r.body, []byte("admin screen")) {
		t.Fatal("the public listener served the admin screen")
	}
	// The admin listener serves its own screen.
	if r := e.operator().do("GET", "/", nil); r.status != http.StatusOK || !bytes.Contains(r.body, []byte("admin screen")) {
		t.Fatalf("admin screen: %d %s", r.status, r.body)
	}
}
