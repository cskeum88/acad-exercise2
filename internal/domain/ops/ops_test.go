package ops_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/bcrypt"

	"campusmobility/internal/domain/ops"
	"campusmobility/internal/shared/totp"
	"campusmobility/internal/testkit"
)

const pw = "correct-horse-1"

type fixture struct {
	t     *testing.T
	ctx   context.Context
	pool  *pgxpool.Pool
	clock *testkit.Clock
	ops   *ops.Service
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	pool := testkit.DB(t)
	clk := testkit.NewClock()
	cfg := ops.DefaultConfig()
	cfg.BcryptCost = bcrypt.MinCost
	f := &fixture{t: t, ctx: context.Background(), pool: pool, clock: clk, ops: ops.New(pool, clk, cfg)}
	if err := f.ops.CreateAdmin(f.ctx, "kim", "김운영", pw); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *fixture) exec(sql string, args ...any) {
	f.t.Helper()
	if _, err := f.pool.Exec(f.ctx, sql, args...); err != nil {
		f.t.Fatalf("%s: %v", sql, err)
	}
}

// code returns the authenticator code d steps from now.
func (f *fixture) code(secret string, d int64) string {
	f.t.Helper()
	c, err := totp.Code(secret, totp.Step(f.clock.Now())+d)
	if err != nil {
		f.t.Fatal(err)
	}
	return c
}

// enroll registers kim's authenticator app and returns the key.
func (f *fixture) enroll() string {
	f.t.Helper()
	res, err := f.ops.Login(f.ctx, "kim", pw, "")
	if err != nil || res.Setup == nil {
		f.t.Fatalf("login before enrollment: %+v %v", res, err)
	}
	if _, _, err := f.ops.ConfirmSetup(f.ctx, res.Setup.Token, f.code(res.Setup.Secret, 0)); err != nil {
		f.t.Fatalf("confirm: %v", err)
	}
	return res.Setup.Secret
}

func loginErr(t *testing.T, err error) *ops.LoginError {
	t.Helper()
	var le *ops.LoginError
	if !errors.As(err, &le) {
		t.Fatalf("want *ops.LoginError, got %v", err)
	}
	return le
}

func TestCreateAdminRules(t *testing.T) {
	f := newFixture(t)
	for _, c := range []struct{ id, name, pw string }{
		{"", "x", pw}, {"lee", "", pw}, {"lee", "이", "short"}, {"lee", "이", strings.Repeat("p", 73)},
	} {
		if err := f.ops.CreateAdmin(f.ctx, c.id, c.name, c.pw); err == nil {
			t.Errorf("CreateAdmin(%q, %q, %d bytes) succeeded", c.id, c.name, len(c.pw))
		}
	}
	if err := f.ops.CreateAdmin(f.ctx, "kim", "중복", pw); err == nil {
		t.Error("a second admin with the same ID was created")
	}
	if created, err := f.ops.SeedFirstAdmin(f.ctx, "seed", "씨앗", pw); err != nil || created {
		t.Errorf("SeedFirstAdmin with an admin present: %v %v", created, err)
	}
}

func TestEnrollmentThenLogin(t *testing.T) {
	f := newFixture(t)
	res, err := f.ops.Login(f.ctx, "kim", pw, "123456") // a code before enrollment is ignored
	if err != nil || res.Setup == nil || res.Token != "" {
		t.Fatalf("first login: %+v %v", res, err)
	}
	if !strings.Contains(res.Setup.URI, "secret="+res.Setup.Secret) || res.Admin != (ops.Admin{ID: "kim", Name: "김운영"}) {
		t.Fatalf("setup %+v admin %+v", res.Setup, res.Admin)
	}

	a, token, err := f.ops.ConfirmSetup(f.ctx, res.Setup.Token, f.code(res.Setup.Secret, 0))
	if err != nil || token == "" || a.ID != "kim" || a.Name != "김운영" {
		t.Fatalf("confirm: %+v %q %v", a, token, err)
	}
	if got, err := f.ops.Session(f.ctx, token); err != nil || got.ID != "kim" {
		t.Fatalf("session after enrollment: %+v %v", got, err)
	}
	// The setup token works once.
	if _, _, err := f.ops.ConfirmSetup(f.ctx, res.Setup.Token, f.code(res.Setup.Secret, 1)); !errors.Is(err, ops.ErrOtpSetupFailed) {
		t.Fatalf("second confirm: %v", err)
	}

	// From now on the password alone is not enough, and the enrollment code
	// itself cannot be reused; the next step's code works.
	if _, err := f.ops.Login(f.ctx, "kim", pw, ""); loginErr(t, err).Reason != ops.FailOTP {
		t.Fatalf("login without a code: %v", err)
	}
	if _, err := f.ops.Login(f.ctx, "kim", pw, f.code(res.Setup.Secret, 0)); loginErr(t, err).Reason != ops.FailOTP {
		t.Fatalf("enrollment code reused: %v", err)
	}
	got, err := f.ops.Login(f.ctx, "kim", pw, f.code(res.Setup.Secret, 1))
	if err != nil || got.Token == "" || got.Setup != nil {
		t.Fatalf("login with the next code: %+v %v", got, err)
	}
}

func TestSetupTokenLimits(t *testing.T) {
	f := newFixture(t)
	first, _ := f.ops.Login(f.ctx, "kim", pw, "")
	second, _ := f.ops.Login(f.ctx, "kim", pw, "")
	// A new login replaces the pending enrollment.
	if _, _, err := f.ops.ConfirmSetup(f.ctx, first.Setup.Token, f.code(first.Setup.Secret, 0)); !errors.Is(err, ops.ErrOtpSetupFailed) {
		t.Fatalf("replaced setup token: %v", err)
	}
	// Wrong codes name the admin for the audit log; the fifth one ends the setup.
	for i := range 5 {
		a, _, err := f.ops.ConfirmSetup(f.ctx, second.Setup.Token, "000000")
		if !errors.Is(err, ops.ErrOtpSetupFailed) || a.ID != "kim" {
			t.Fatalf("wrong code %d: %+v %v", i+1, a, err)
		}
	}
	if a, _, err := f.ops.ConfirmSetup(f.ctx, second.Setup.Token, f.code(second.Setup.Secret, 0)); !errors.Is(err, ops.ErrOtpSetupFailed) || a.ID != "" {
		t.Fatalf("after 5 wrong codes: %+v %v", a, err)
	}
	// Ten minutes, then the token is gone.
	third, _ := f.ops.Login(f.ctx, "kim", pw, "")
	f.clock.Advance(10 * time.Minute)
	if _, _, err := f.ops.ConfirmSetup(f.ctx, third.Setup.Token, f.code(third.Setup.Secret, 0)); !errors.Is(err, ops.ErrOtpSetupFailed) {
		t.Fatalf("expired setup: %v", err)
	}
	if _, _, err := f.ops.ConfirmSetup(f.ctx, "", "000000"); !errors.Is(err, ops.ErrOtpSetupFailed) {
		t.Fatalf("empty token: %v", err)
	}
	var secret *string
	if err := f.pool.QueryRow(f.ctx, `SELECT totp_secret FROM admins WHERE id = 'kim'`).Scan(&secret); err != nil || secret != nil {
		t.Fatalf("nothing was enrolled, but totp_secret = %v (%v)", secret, err)
	}
}

func TestLoginFailuresAndLock(t *testing.T) {
	f := newFixture(t)
	secret := f.enroll()
	f.clock.Advance(time.Minute)

	// Unknown IDs are refused like a wrong password, naming nobody.
	le := loginErr(t, mustFail(f.ops.Login(f.ctx, "nobody", pw, f.code(secret, 0))))
	if le.Err != ops.ErrLoginFailed || le.AdminID != "" || le.Reason != ops.FailCredentials {
		t.Fatalf("unknown id: %+v", le)
	}

	// Four failures, then a success resets the count.
	for range 4 {
		le := loginErr(t, mustFail(f.ops.Login(f.ctx, "kim", "wrong-password", f.code(secret, 0))))
		if le.Err != ops.ErrLoginFailed || le.AdminID != "kim" || le.Reason != ops.FailCredentials {
			t.Fatalf("wrong password: %+v", le)
		}
	}
	if _, err := f.ops.Login(f.ctx, "kim", pw, f.code(secret, 0)); err != nil {
		t.Fatalf("right login after 4 failures: %v", err)
	}
	f.clock.Advance(totp.Period)

	// Five in a row, wrong password or wrong code alike, lock the account.
	for i := range 5 {
		password, code := pw, "000000"
		if i%2 == 0 {
			password = "wrong-password"
		}
		le := loginErr(t, mustFail(f.ops.Login(f.ctx, "kim", password, code)))
		if i < 4 && le.Err != ops.ErrLoginFailed {
			t.Fatalf("failure %d: %+v", i+1, le)
		}
		if i == 4 && (le.Err != ops.ErrLoginLocked || le.Detail() != "failed+locked") {
			t.Fatalf("fifth failure: %+v detail %q", le, le.Detail())
		}
	}
	// Locked: even the right password and code are refused, for 15 minutes.
	f.clock.Advance(15*time.Minute - time.Second)
	le = loginErr(t, mustFail(f.ops.Login(f.ctx, "kim", pw, f.code(secret, 0))))
	if le.Err != ops.ErrLoginLocked || le.Reason != ops.FailLocked || le.Detail() != "locked" {
		t.Fatalf("while locked: %+v", le)
	}
	f.clock.Advance(time.Second)
	if _, err := f.ops.Login(f.ctx, "kim", pw, f.code(secret, 0)); err != nil {
		t.Fatalf("after 15 minutes: %v", err)
	}
}

func TestCodeUsedOnceUnderConcurrency(t *testing.T) {
	f := newFixture(t)
	secret := f.enroll()
	code := f.code(secret, 1)
	var wg sync.WaitGroup
	results := make(chan error, 8)
	for range 8 {
		wg.Go(func() {
			_, err := f.ops.Login(f.ctx, "kim", pw, code)
			results <- err
		})
	}
	wg.Wait()
	close(results)
	ok := 0
	for err := range results {
		if err == nil {
			ok++
		} else if why := loginErr(t, err).Reason; why != ops.FailOTP && why != ops.FailLocked {
			t.Errorf("unexpected refusal: %v", err) // a late one may find the login locked by the others' failures
		}
	}
	if ok != 1 {
		t.Fatalf("%d logins with the same code, want 1", ok)
	}
}

func TestSessionIdleAndCap(t *testing.T) {
	f := newFixture(t)
	secret := f.enroll()
	res, err := f.ops.Login(f.ctx, "kim", pw, f.code(secret, 1))
	if err != nil {
		t.Fatal(err)
	}
	// Used every 29 minutes it lives until 12 hours after login.
	start := f.clock.Now()
	for f.clock.Now().Add(29 * time.Minute).Before(start.Add(12 * time.Hour)) {
		f.clock.Advance(29 * time.Minute)
		if _, err := f.ops.Session(f.ctx, res.Token); err != nil {
			t.Fatalf("active session ended after %s: %v", f.clock.Now().Sub(start), err)
		}
	}
	f.clock.Advance(start.Add(12 * time.Hour).Sub(f.clock.Now()))
	if _, err := f.ops.Session(f.ctx, res.Token); !errors.Is(err, ops.ErrUnauthenticated) {
		t.Fatalf("session at 12 hours: %v", err)
	}

	// 30 minutes without requests end it, exactly at the limit.
	f.clock.Advance(time.Minute)
	res, err = f.ops.Login(f.ctx, "kim", pw, f.code(secret, 0))
	if err != nil {
		t.Fatal(err)
	}
	f.clock.Advance(30 * time.Minute)
	if _, err := f.ops.Session(f.ctx, res.Token); !errors.Is(err, ops.ErrUnauthenticated) {
		t.Fatalf("session after 30 idle minutes: %v", err)
	}

	// Logout ends it at once; unknown tokens are fine.
	f.clock.Advance(time.Minute)
	res, _ = f.ops.Login(f.ctx, "kim", pw, f.code(secret, 0))
	if err := f.ops.Logout(f.ctx, res.Token); err != nil {
		t.Fatal(err)
	}
	if _, err := f.ops.Session(f.ctx, res.Token); !errors.Is(err, ops.ErrUnauthenticated) {
		t.Fatalf("session after logout: %v", err)
	}
	if err := f.ops.Logout(f.ctx, "unknown"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.ops.Session(f.ctx, ""); !errors.Is(err, ops.ErrUnauthenticated) {
		t.Fatalf("empty token: %v", err)
	}
}

func TestDisabledAdmin(t *testing.T) {
	f := newFixture(t)
	secret := f.enroll()
	res, err := f.ops.Login(f.ctx, "kim", pw, f.code(secret, 1))
	if err != nil {
		t.Fatal(err)
	}
	f.exec(`UPDATE admins SET disabled_at = $1 WHERE id = 'kim'`, f.clock.Now())
	if _, err := f.ops.Session(f.ctx, res.Token); !errors.Is(err, ops.ErrUnauthenticated) {
		t.Fatalf("session of a disabled admin: %v", err)
	}
	f.clock.Advance(totp.Period)
	le := loginErr(t, mustFail(f.ops.Login(f.ctx, "kim", pw, f.code(secret, 0))))
	if le.Err != ops.ErrLoginFailed || le.Reason != ops.FailCredentials {
		t.Fatalf("disabled admin login: %+v", le)
	}
}

// insertRental puts a rental in the given state on a bike, bypassing the
// rental module (ops only reads rentals).
func (f *fixture) insertRental(id, bike, state string) {
	f.t.Helper()
	now := f.clock.Now()
	f.exec(`INSERT INTO people (id, login_id, name, kind, created_at) VALUES ($1, $1, $1, 'student', $2)`, "p_"+id, now)
	f.exec(`INSERT INTO rentals (id, user_id, bike_id, state, prepay_krw, fee_rule_version, created_at, payment_deadline, updated_at)
		VALUES ($1, $2, $3, $4, 1000, 1, $5, $5, $5)`, id, "p_"+id, bike, state, now)
	f.clock.Advance(time.Second)
}

func TestBikeStatusView(t *testing.T) {
	f := newFixture(t)
	for _, b := range []string{"B1", "B2", "B3", "B4", "B5", "B6", "B7", "B8"} {
		f.exec(`INSERT INTO bikes (id, name, map_x, map_y, battery_percent) VALUES ($1, $1 || ' 이름', 10, 20, 55)`, b)
	}
	f.insertRental("R1", "B1", "payment_pending")
	f.insertRental("R2", "B2", "unlocking")
	f.insertRental("R3", "B3", "in_use")
	f.insertRental("R4", "B4", "returning")
	f.insertRental("R5", "B5", "settled") // finished rentals do not count
	f.insertRental("R6", "B6", "returning")
	f.insertRental("R7", "B6", "reserved") // the newest rental in progress wins
	f.insertRental("R8", "B7", "in_use")
	if _, err := f.ops.Suspend(f.ctx, "kim", "B7", "브레이크 점검"); err != nil { // suspended while riding
		t.Fatal(err)
	}
	if _, err := f.ops.Suspend(f.ctx, "kim", "B8", "배터리 교체"); err != nil {
		t.Fatal(err)
	}

	bikes, asOf, err := f.ops.Bikes(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !asOf.Equal(f.clock.Now()) {
		t.Errorf("asOf %s, want the clock's %s", asOf, f.clock.Now())
	}
	want := map[string]ops.BikeStatus{
		"B1": ops.StatusReserved, "B2": ops.StatusReserved, "B3": ops.StatusInUse, "B4": ops.StatusInUse,
		"B5": ops.StatusAvailable, "B6": ops.StatusReserved, "B7": ops.StatusInUse, "B8": ops.StatusSuspended,
	}
	if len(bikes) != len(want) {
		t.Fatalf("%d bikes, want %d", len(bikes), len(want))
	}
	for _, b := range bikes {
		if b.Status != want[b.ID] {
			t.Errorf("%s: status %s, want %s", b.ID, b.Status, want[b.ID])
		}
		if b.Name != b.ID+" 이름" || b.MapX != 10 || b.MapY != 20 || b.BatteryPercent != 55 {
			t.Errorf("%s: %+v", b.ID, b)
		}
		if b.Suspended != (b.ID == "B7" || b.ID == "B8") {
			t.Errorf("%s: suspended %v", b.ID, b.Suspended)
		}
	}
	// Suspending did not touch the ride in progress.
	var state string
	if err := f.pool.QueryRow(f.ctx, `SELECT state FROM rentals WHERE id = 'R8'`).Scan(&state); err != nil || state != "in_use" {
		t.Fatalf("rental on the suspended bike: %q %v", state, err)
	}
}

func TestSuspendAndResume(t *testing.T) {
	f := newFixture(t)
	f.exec(`INSERT INTO bikes (id, name, map_x, map_y, battery_percent) VALUES ('B1', '정문', 1, 2, 90)`)

	b, err := f.ops.Suspend(f.ctx, "kim", "B1", "  체인 빠짐  ")
	if err != nil {
		t.Fatal(err)
	}
	if !b.Suspended || b.Status != ops.StatusSuspended || *b.SuspendedReason != "체인 빠짐" ||
		*b.SuspendedBy != "kim" || !b.SuspendedAt.Equal(f.clock.Now()) {
		t.Fatalf("suspended bike: %+v", b)
	}

	// Reasons are 1 to 200 characters (Korean counts per character).
	for _, r := range []string{"", "   ", strings.Repeat("가", 201)} {
		if _, err := f.ops.Resume(f.ctx, "B1", r); !errors.Is(err, ops.ErrReasonRequired) {
			t.Errorf("resume with %d-rune reason: %v", len([]rune(r)), err)
		}
		if _, err := f.ops.Suspend(f.ctx, "kim", "B1", r); !errors.Is(err, ops.ErrReasonRequired) {
			t.Errorf("suspend with %d-rune reason: %v", len([]rune(r)), err)
		}
	}
	if _, err := f.ops.Suspend(f.ctx, "kim", "B404", "사유"); !errors.Is(err, ops.ErrBikeNotFound) {
		t.Errorf("unknown bike: %v", err)
	}
	if _, err := f.ops.Resume(f.ctx, "B404", "사유"); !errors.Is(err, ops.ErrBikeNotFound) {
		t.Errorf("unknown bike: %v", err)
	}

	b, err = f.ops.Resume(f.ctx, "B1", strings.Repeat("가", 200))
	if err != nil {
		t.Fatal(err)
	}
	if b.Suspended || b.Status != ops.StatusAvailable || b.SuspendedReason != nil || b.SuspendedAt != nil || b.SuspendedBy != nil {
		t.Fatalf("resumed bike: %+v", b)
	}
	var suspended bool
	if err := f.pool.QueryRow(f.ctx, `SELECT suspended FROM bikes WHERE id = 'B1'`).Scan(&suspended); err != nil || suspended {
		t.Fatalf("bikes.suspended = %v (%v)", suspended, err)
	}
}

func mustFail(_ ops.LoginResult, err error) error { return err }

// 캠퍼스 밖 표시 (F21): 목록, 이용 중지, 이용 재개가 모두 같은 값을 준다. 상태는 바뀌지 않는다.
func TestOutsideCampus(t *testing.T) {
	f := newFixture(t)
	f.exec(`INSERT INTO bikes (id, name, map_x, map_y, battery_percent)
		VALUES ('IN', '안', 50, 50, 90), ('EDGE', '경계', 100, 50, 90), ('OUT', '밖', 101, 50, 90)`)

	check := func(svc *ops.Service, want map[string]bool) {
		t.Helper()
		bikes, _, err := svc.Bikes(f.ctx)
		if err != nil || len(bikes) != len(want) {
			t.Fatalf("%d bikes, err %v", len(bikes), err)
		}
		for _, b := range bikes {
			if b.OutsideCampus != want[b.ID] || b.Status != ops.StatusAvailable {
				t.Errorf("list %s: outside %v status %s, want %v and available", b.ID, b.OutsideCampus, b.Status, want[b.ID])
			}
		}
		for id, outside := range want {
			if b, err := svc.Suspend(f.ctx, "kim", id, "점검"); err != nil || b.OutsideCampus != outside || b.Status != ops.StatusSuspended {
				t.Errorf("suspend %s: %+v %v, want outside %v", id, b, err, outside)
			}
			if b, err := svc.Resume(f.ctx, id, "점검 끝"); err != nil || b.OutsideCampus != outside || b.Status != ops.StatusAvailable {
				t.Errorf("resume %s: %+v %v, want outside %v", id, b, err, outside)
			}
		}
	}

	cfg := ops.DefaultConfig()
	cfg.Campus = campus(t, `{"boundary": [[0,0],[100,0],[100,100],[0,100]]}`)
	check(ops.New(f.pool, f.clock, cfg), map[string]bool{"IN": false, "EDGE": false, "OUT": true})

	// Without a map nothing is marked.
	check(f.ops, map[string]bool{"IN": false, "EDGE": false, "OUT": false})
}
