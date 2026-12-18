package ops_test

// 관리자 계정 명령 (9-1단계): 추가, 막기, 풀기, 비밀번호와 인증 앱 다시 정하기

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"campusmobility/internal/domain/ops"
	"campusmobility/internal/shared/audit"
	"campusmobility/internal/shared/totp"
)

const newPW = "battery-staple-2"

func (f *fixture) count(sql string, args ...any) int {
	f.t.Helper()
	var n int
	if err := f.pool.QueryRow(f.ctx, sql, args...).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

// open counts the sessions and pending app registrations of id.
func (f *fixture) open(id string) int {
	f.t.Helper()
	return f.count(`SELECT (SELECT count(*) FROM admin_sessions WHERE admin_id = $1) + (SELECT count(*) FROM admin_otp_setups WHERE admin_id = $1)`, id)
}

// pending leaves a half-finished app registration of id, as a login does.
func (f *fixture) pending(id string) {
	f.t.Helper()
	f.exec(`INSERT INTO admin_otp_setups (token_hash, admin_id, secret, created_at, expires_at) VALUES ($1 || '-pending', $1, 'x', $2, $3)`,
		id, f.clock.Now(), f.clock.Now().Add(time.Hour))
}

func (f *fixture) audits() []audit.Entry {
	f.t.Helper()
	rows, err := audit.New(f.pool, f.clock).Between(f.ctx, time.Unix(0, 0), f.clock.Now().Add(time.Hour), 1000)
	if err != nil {
		f.t.Fatal(err)
	}
	return rows
}

// wantAudits checks that exactly these actions on kim are recorded, from the
// server's command line.
func (f *fixture) wantAudits(want ...string) {
	f.t.Helper()
	rows := f.audits()
	if len(rows) != len(want) {
		f.t.Fatalf("%d audit rows %+v, want %q", len(rows), rows, want)
	}
	for i, r := range rows {
		if r.Action != want[i] || r.Target != "admin:kim" || r.Actor != "server-cli" || r.Result != "ok" || r.Detail != "서버 명령줄 · 서버 계정 ubuntu" {
			f.t.Errorf("audit row %d: %+v, want %s of kim", i, r, want[i])
		}
	}
}

// login logs id in with the app that holds secret and returns the session.
func (f *fixture) login(id, password, secret string) string {
	f.t.Helper()
	f.clock.Advance(totp.Period)
	res, err := f.ops.Login(f.ctx, id, password, f.code(secret, 0))
	if err != nil || res.Token == "" {
		f.t.Fatalf("login of %s: %+v %v", id, res, err)
	}
	return res.Token
}

func (f *fixture) wantSession(token string, alive bool) {
	f.t.Helper()
	_, err := f.ops.Session(f.ctx, token)
	if alive && err != nil || !alive && !errors.Is(err, ops.ErrUnauthenticated) {
		f.t.Errorf("session: %v, want alive %v", err, alive)
	}
}

func TestAddAdmin(t *testing.T) {
	f := newFixture(t)
	if err := f.ops.AddAdmin(f.ctx, "ubuntu", "lee.sj", "이 수진", pw); err != nil {
		t.Fatal(err)
	}
	res, err := f.ops.Login(f.ctx, "lee.sj", pw, "")
	if err != nil || res.Setup == nil || res.Admin.Name != "이 수진" {
		t.Fatalf("first login: %+v %v, want the app registration", res, err)
	}
	if err := f.ops.AddAdmin(f.ctx, "ubuntu", "lee.sj", "다른 사람", newPW); !errors.Is(err, ops.ErrAdminExists) {
		t.Errorf("the same ID again: %v", err)
	}
	if err := f.ops.AddAdmin(f.ctx, "ubuntu", "system", "서버", newPW); !errors.Is(err, ops.ErrAdminIDTaken) {
		t.Errorf("an ID the audit log uses: %v", err)
	}
	if n := f.count(`SELECT count(*) FROM admins`); n != 2 {
		t.Errorf("%d administrators, want kim and lee.sj", n)
	}
	rows := f.audits()
	if len(rows) != 1 {
		t.Fatalf("%d audit rows, want one: what was refused changed nothing", len(rows))
	}
	if r := rows[0]; r.Actor != "server-cli" || r.Action != "admin.account_added" || r.Target != "admin:lee.sj" ||
		r.Result != "ok" || r.Detail != "서버 명령줄 · 서버 계정 ubuntu" || !r.At.Equal(f.clock.Now()) {
		t.Errorf("audit row %+v", r)
	}
}

func TestCheckNewAdmin(t *testing.T) {
	for _, tt := range []struct {
		id, name string
		want     error
	}{
		{"kim", "김", nil},
		{"k2", "김운영", nil},
		{"a.b_c-d9", strings.Repeat("가", 50), nil},
		{"a" + strings.Repeat("b", 31), "김", nil},
		{"a" + strings.Repeat("b", 32), "김", ops.ErrAdminID},
		{"k", "김", ops.ErrAdminID},
		{"", "김", ops.ErrAdminID},
		{"Kim", "김", ops.ErrAdminID},
		{"9kim", "김", ops.ErrAdminID},
		{"kim lee", "김", ops.ErrAdminID},
		{"kim\n", "김", ops.ErrAdminID},
		{"김운영", "김", ops.ErrAdminID},
		// What the audit log calls those who are not a person.
		{"system", "김", ops.ErrAdminIDTaken},
		{"anonymous", "김", ops.ErrAdminIDTaken},
		{"vendor", "김", ops.ErrAdminIDTaken},
		{"pg", "김", ops.ErrAdminIDTaken},
		{"server-cli", "김", ops.ErrAdminIDTaken},
		{"kim", "", ops.ErrAdminName},
		{"kim", "  ", ops.ErrAdminName},
		{"kim", " 김", ops.ErrAdminName},
		{"kim", "김\n운영", ops.ErrAdminName},
		{"kim", "\xff", ops.ErrAdminName},
		{"kim", strings.Repeat("가", 51), ops.ErrAdminName},
	} {
		if err := ops.CheckNewAdmin(tt.id, tt.name); !errors.Is(err, tt.want) {
			t.Errorf("%q %q: %v, want %v", tt.id, tt.name, err, tt.want)
		}
	}
}

func TestPasswordLength(t *testing.T) {
	f := newFixture(t)
	for n, ok := range map[int]bool{0: false, 7: false, 8: true, 72: true, 73: false} {
		p := strings.Repeat("p", n)
		for what, err := range map[string]error{
			"add":   f.ops.AddAdmin(f.ctx, "ubuntu", fmt.Sprintf("len%d", n), "이름", p),
			"reset": f.ops.ResetPassword(f.ctx, "ubuntu", "kim", p),
		} {
			if ok && err != nil || !ok && !errors.Is(err, ops.ErrAdminPassword) {
				t.Errorf("%s with %d bytes: %v", what, n, err)
			}
		}
	}
}

func TestDisableThenEnable(t *testing.T) {
	f := newFixture(t)
	if err := f.ops.CreateAdmin(f.ctx, "lee", "이운영", pw); err != nil {
		t.Fatal(err)
	}
	secret := f.enroll()
	first, second := f.login("kim", pw, secret), f.login("kim", pw, secret)
	f.pending("kim")
	lee, err := f.ops.Login(f.ctx, "lee", pw, "")
	if err != nil {
		t.Fatal(err)
	}

	if err := f.ops.DisableAdmin(f.ctx, "ubuntu", "kim"); err != nil {
		t.Fatal(err)
	}
	f.wantSession(first, false)
	if n := f.open("kim"); n != 0 {
		t.Errorf("%d sessions and registrations of kim left", n)
	}
	f.clock.Advance(totp.Period)
	if le := loginErr(t, mustFail(f.ops.Login(f.ctx, "kim", pw, f.code(secret, 0)))); le.Err != ops.ErrLoginFailed {
		t.Errorf("login while stopped: %v", le)
	}
	if err := f.ops.DisableAdmin(f.ctx, "ubuntu", "kim"); !errors.Is(err, ops.ErrAdminDisabled) {
		t.Errorf("stopping twice: %v", err)
	}
	// Somebody else's registration is untouched.
	if _, _, err := f.ops.ConfirmSetup(f.ctx, lee.Setup.Token, f.code(lee.Setup.Secret, 0)); err != nil {
		t.Errorf("lee's registration: %v", err)
	}

	if err := f.ops.EnableAdmin(f.ctx, "ubuntu", "kim"); err != nil {
		t.Fatal(err)
	}
	f.wantSession(second, false) // an ended session does not come back
	f.wantSession(f.login("kim", pw, secret), true)
	if err := f.ops.EnableAdmin(f.ctx, "ubuntu", "kim"); !errors.Is(err, ops.ErrAdminEnabled) {
		t.Errorf("enabling twice: %v", err)
	}
	f.wantAudits("admin.account_disabled", "admin.account_enabled")
}

func TestResetPassword(t *testing.T) {
	f := newFixture(t)
	secret := f.enroll()
	token := f.login("kim", pw, secret)
	f.pending("kim")
	for range 5 {
		_, _ = f.ops.Login(f.ctx, "kim", "wrong-password", "")
	}
	if _, err := f.ops.Login(f.ctx, "kim", pw, ""); !errors.Is(err, ops.ErrLoginLocked) {
		t.Fatalf("after 5 failures: %v", err)
	}

	if err := f.ops.ResetPassword(f.ctx, "ubuntu", "kim", newPW); err != nil {
		t.Fatal(err)
	}
	f.wantSession(token, false)
	if n := f.open("kim"); n != 0 {
		t.Errorf("%d sessions and registrations left", n)
	}
	// The lock is lifted and the app is still the same one.
	f.wantSession(f.login("kim", newPW, secret), true)
	f.clock.Advance(totp.Period)
	if le := loginErr(t, mustFail(f.ops.Login(f.ctx, "kim", pw, f.code(secret, 0)))); le.Reason != ops.FailCredentials {
		t.Errorf("the old password: %v", le)
	}
	var hash string
	if err := f.pool.QueryRow(f.ctx, `SELECT password_hash FROM admins WHERE id = 'kim'`).Scan(&hash); err != nil || !strings.HasPrefix(hash, "$2") {
		t.Errorf("password stored as %q (%v), want bcrypt", hash, err)
	}
	f.wantAudits("admin.password_reset")
}

func TestResetAuthenticator(t *testing.T) {
	f := newFixture(t)
	old := f.enroll()
	token := f.login("kim", pw, old)
	f.pending("kim")

	if err := f.ops.ResetAuthenticator(f.ctx, "ubuntu", "kim"); err != nil {
		t.Fatal(err)
	}
	f.wantSession(token, false)
	if n := f.open("kim"); n != 0 {
		t.Errorf("%d sessions and registrations left", n)
	}
	// The password alone starts no session: it registers an app again.
	if secret := f.enroll(); secret == old {
		t.Error("the new registration has the old key")
	}
	if _, err := f.ops.Login(f.ctx, "kim", pw, f.code(old, 1)); !errors.Is(err, ops.ErrLoginFailed) {
		t.Errorf("the old app: %v", err)
	}
	f.wantAudits("admin.otp_reset")
}

// A stopped account stays stopped when its password or app is reset.
func TestResetsDoNotEnable(t *testing.T) {
	f := newFixture(t)
	f.exec(`UPDATE admins SET disabled_at = $1 WHERE id = 'kim'`, f.clock.Now())
	if err := f.ops.ResetPassword(f.ctx, "ubuntu", "kim", newPW); err != nil {
		t.Fatal(err)
	}
	if err := f.ops.ResetAuthenticator(f.ctx, "ubuntu", "kim"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.ops.Login(f.ctx, "kim", newPW, ""); !errors.Is(err, ops.ErrLoginFailed) {
		t.Errorf("login of a stopped account: %v", err)
	}
}

func TestAccountChangesOfNobody(t *testing.T) {
	f := newFixture(t)
	for what, err := range map[string]error{
		"disable":        f.ops.DisableAdmin(f.ctx, "ubuntu", "nobody"),
		"enable":         f.ops.EnableAdmin(f.ctx, "ubuntu", "nobody"),
		"reset password": f.ops.ResetPassword(f.ctx, "ubuntu", "nobody", newPW),
		"reset app":      f.ops.ResetAuthenticator(f.ctx, "ubuntu", "nobody"),
	} {
		if !errors.Is(err, ops.ErrAdminNotFound) {
			t.Errorf("%s: %v", what, err)
		}
	}
	f.wantAudits()
}

// Without its audit row no change stays.
func TestNoAuditRowNoChange(t *testing.T) {
	f := newFixture(t)
	token := f.login("kim", pw, f.enroll())
	f.pending("kim")
	if err := f.ops.CreateAdmin(f.ctx, "out", "막힌 사람", pw); err != nil {
		t.Fatal(err)
	}
	f.exec(`UPDATE admins SET disabled_at = $1 WHERE id = 'out'`, f.clock.Now())
	everything := func() (s string) {
		if err := f.pool.QueryRow(f.ctx, `SELECT (SELECT string_agg(a::text, ';' ORDER BY id) FROM admins a) ||
			(SELECT string_agg(s::text, ';' ORDER BY token_hash) FROM admin_sessions s) ||
			(SELECT string_agg(p::text, ';' ORDER BY token_hash) FROM admin_otp_setups p)`).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	before := everything()
	f.exec(`ALTER TABLE audit_log ADD CONSTRAINT broken CHECK (false) NOT VALID`)

	for what, err := range map[string]error{
		"add":            f.ops.AddAdmin(f.ctx, "ubuntu", "lee", "이운영", pw),
		"disable":        f.ops.DisableAdmin(f.ctx, "ubuntu", "kim"),
		"enable":         f.ops.EnableAdmin(f.ctx, "ubuntu", "out"),
		"reset password": f.ops.ResetPassword(f.ctx, "ubuntu", "kim", newPW),
		"reset app":      f.ops.ResetAuthenticator(f.ctx, "ubuntu", "kim"),
	} {
		if err == nil || !strings.Contains(err.Error(), "audit") {
			t.Errorf("%s: %v, want the audit failure", what, err)
		}
	}
	if after := everything(); after != before {
		t.Errorf("something changed without an audit row:\nbefore %s\nafter  %s", before, after)
	}
	f.wantSession(token, true)
}

func TestAccounts(t *testing.T) {
	f := newFixture(t)
	if err := f.ops.CreateAdmin(f.ctx, "choi", "최운영", pw); err != nil {
		t.Fatal(err)
	}
	f.enroll()
	for range 5 {
		_, _ = f.ops.Login(f.ctx, "choi", "wrong-password", "")
	}
	if err := f.ops.DisableAdmin(f.ctx, "ubuntu", "kim"); err != nil {
		t.Fatal(err)
	}
	got, err := f.ops.Accounts(f.ctx)
	if err != nil || len(got) != 2 {
		t.Fatalf("%+v %v", got, err)
	}
	if c := got[0]; c.ID != "choi" || c.Name != "최운영" || c.Disabled || c.OTPRegistered ||
		c.LockedUntil == nil || !c.LockedUntil.Equal(f.clock.Now().Add(15*time.Minute)) {
		t.Errorf("choi: %+v", c)
	}
	if k := got[1]; k.ID != "kim" || !k.Disabled || !k.OTPRegistered || k.LockedUntil != nil {
		t.Errorf("kim: %+v", k)
	}
	f.clock.Advance(15 * time.Minute) // the lock ends exactly then
	if got, _ := f.ops.Accounts(f.ctx); len(got) != 2 || got[0].LockedUntil != nil {
		t.Errorf("still shown as locked: %+v", got)
	}
}

// A login that had already checked the old password or app when a command
// ended everything leaves no session and no registration behind.
func TestLoginDuringAnAccountCommand(t *testing.T) {
	disable := func(f *fixture) error { return f.ops.DisableAdmin(f.ctx, "ubuntu", "kim") }
	password := func(f *fixture) error { return f.ops.ResetPassword(f.ctx, "ubuntu", "kim", newPW) }
	app := func(f *fixture) error { return f.ops.ResetAuthenticator(f.ctx, "ubuntu", "kim") }
	// Each returns the request to run, once everything before it is done.
	withApp := func(f *fixture) func() error {
		code := f.code(f.enroll(), 1)
		return func() error { _, err := f.ops.Login(f.ctx, "kim", pw, code); return err }
	}
	firstLogin := func(f *fixture) func() error {
		return func() error { _, err := f.ops.Login(f.ctx, "kim", pw, ""); return err }
	}
	registering := func(f *fixture) func() error {
		res, err := f.ops.Login(f.ctx, "kim", pw, "")
		if err != nil {
			f.t.Fatal(err)
		}
		code := f.code(res.Setup.Secret, 0)
		return func() error { _, _, err := f.ops.ConfirmSetup(f.ctx, res.Setup.Token, code); return err }
	}
	// Not a command, but the same rule: somebody else with the password
	// finishes registering an app while the first login goes on.
	var other func() error
	beingOvertaken := func(f *fixture) func() error { other = registering(f); return firstLogin(f) }
	overtake := func(*fixture) error { return other() }
	for _, tt := range []struct {
		name    string
		prepare func(*fixture) func() error
		command func(*fixture) error
		left    int // sessions and registrations
	}{
		{"login and disable", withApp, disable, 0},
		{"login and reset password", withApp, password, 0},
		{"login and reset app", withApp, app, 0},
		{"first login and disable", firstLogin, disable, 0},
		{"first login and reset password", firstLogin, password, 0},
		{"registering and disable", registering, disable, 0},
		{"registering and reset password", registering, password, 0},
		{"registering and reset app", registering, app, 0},
		{"first login and somebody else's registration", beingOvertaken, overtake, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			request := tt.prepare(f)

			// Holding the account's row makes both wait, the command first.
			// Waiters for a row queue with a lock on the tuple: the first
			// one has it, the others wait for it.
			hold, err := f.pool.Begin(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = hold.Rollback(f.ctx) }()
			if _, err := hold.Exec(f.ctx, `SELECT 1 FROM admins WHERE id = 'kim' FOR UPDATE`); err != nil {
				t.Fatal(err)
			}
			commanded, requested := make(chan error, 1), make(chan error, 1)
			queued := func(granted bool) func() bool {
				return func() bool {
					return f.count(`SELECT count(*) FROM pg_locks WHERE locktype = 'tuple' AND relation = 'admins'::regclass AND granted = $1`, granted) > 0
				}
			}
			go func() { commanded <- tt.command(f) }()
			eventually(t, "the command waits", queued(true))
			go func() { requested <- request() }()
			eventually(t, "the request waits", func() bool { return len(requested) > 0 || queued(false)() })
			if err := hold.Rollback(f.ctx); err != nil {
				t.Fatal(err)
			}

			if err := <-commanded; err != nil {
				t.Errorf("command: %v", err)
			}
			if err := <-requested; !errors.Is(err, ops.ErrLoginFailed) && !errors.Is(err, ops.ErrOtpSetupFailed) {
				t.Errorf("request: %v, want it refused", err)
			}
			if strings.HasPrefix(tt.name, "registering") && f.count(`SELECT count(*) FROM admins WHERE totp_secret IS NOT NULL`) != 0 {
				t.Error("the app was registered")
			}
			if n := f.open("kim"); n != tt.left {
				t.Errorf("%d sessions and registrations left, want %d", n, tt.left)
			}
		})
	}
}

// A change that does not stay leaves no audit row either.
func TestNoChangeNoAuditRow(t *testing.T) {
	f := newFixture(t)
	f.exec(`CREATE FUNCTION fail_at_commit() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'not committed'; END $$`)
	f.exec(`CREATE CONSTRAINT TRIGGER fail_at_commit AFTER INSERT OR UPDATE ON admins
		DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION fail_at_commit()`)
	for what, err := range map[string]error{
		"add":            f.ops.AddAdmin(f.ctx, "ubuntu", "lee", "이운영", pw),
		"reset password": f.ops.ResetPassword(f.ctx, "ubuntu", "kim", newPW),
	} {
		if err == nil || !strings.Contains(err.Error(), "not committed") {
			t.Errorf("%s: %v, want the failed commit", what, err)
		}
	}
	f.wantAudits()
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("never: %s", what)
		}
	}
}
