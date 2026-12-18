package ops_test

// 인증 앱 키의 암호화 (9-1단계, ADMIN_SECRET_KEY)

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"

	"campusmobility/internal/domain/ops"
	"campusmobility/internal/shared/totp"
)

// newSealer makes a key for one test; nothing key-shaped is written down.
func newSealer(t *testing.T) *totp.Sealer {
	t.Helper()
	b := make([]byte, totp.SealKeyBytes)
	_, _ = rand.Read(b)
	s, err := totp.NewSealer(base64.StdEncoding.EncodeToString(b))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// startWith restarts the module with sealer, as a server with that
// ADMIN_SECRET_KEY (nil: none), and returns its log.
func (f *fixture) startWith(sealer *totp.Sealer) *bytes.Buffer {
	f.t.Helper()
	var log bytes.Buffer
	cfg := ops.DefaultConfig()
	cfg.BcryptCost = bcrypt.MinCost
	cfg.Sealer = sealer
	cfg.Log = slog.New(slog.NewTextHandler(&log, nil))
	f.ops = ops.New(f.pool, f.clock, cfg)
	if err := f.ops.SealStoredKeys(f.ctx); err != nil {
		f.t.Fatal(err)
	}
	return &log
}

// stored returns what the database holds as the key of id's app.
func (f *fixture) stored(id string) string {
	f.t.Helper()
	var v string
	if err := f.pool.QueryRow(f.ctx, `SELECT coalesce(totp_secret, '') FROM admins WHERE id = $1`, id).Scan(&v); err != nil {
		f.t.Fatal(err)
	}
	return v
}

func (f *fixture) storedSetup() string {
	f.t.Helper()
	var v string
	if err := f.pool.QueryRow(f.ctx, `SELECT secret FROM admin_otp_setups`).Scan(&v); err != nil {
		f.t.Fatal(err)
	}
	return v
}

// wantRefused checks that kim cannot log in with the right password and code,
// that the stored key stays as it is, and that the log says why without it.
func (f *fixture) wantRefused(log *bytes.Buffer, secret, why string) {
	f.t.Helper()
	before := f.stored("kim")
	f.clock.Advance(totp.Period)
	log.Reset()
	le := loginErr(f.t, mustFail(f.ops.Login(f.ctx, "kim", pw, f.code(secret, 0))))
	if le.Err != ops.ErrLoginFailed || le.Detail() != "otp_key" || le.AdminID != "kim" {
		f.t.Errorf("login: %v %q", le, le.Detail())
	}
	if f.stored("kim") != before {
		f.t.Error("the stored key was replaced")
	}
	if n := f.open("kim"); n != 0 {
		f.t.Errorf("%d sessions and registrations started", n)
	}
	if s := log.String(); !strings.Contains(s, "admin=kim") || !strings.Contains(s, why) || !strings.Contains(s, "admin reset-otp") {
		f.t.Errorf("log %q, want kim, %q and the way out", s, why)
	}
	f.wantNoKeyIn(log, secret)
}

func (f *fixture) wantNoKeyIn(log *bytes.Buffer, secret string) {
	f.t.Helper()
	if s := log.String(); strings.Contains(s, secret) || f.stored("kim") != "" && strings.Contains(s, f.stored("kim")) {
		f.t.Errorf("the log holds the key: %q", s)
	}
}

func TestKeysAreStoredEncrypted(t *testing.T) {
	f := newFixture(t)
	sealer := newSealer(t)
	log := f.startWith(sealer)

	res, err := f.ops.Login(f.ctx, "kim", pw, "")
	if err != nil {
		t.Fatal(err)
	}
	secret := res.Setup.Secret
	if v := f.storedSetup(); !totp.Sealed(v) || strings.Contains(v, secret) {
		t.Errorf("the pending registration is stored as %q", v)
	}
	if _, _, err := f.ops.ConfirmSetup(f.ctx, res.Setup.Token, f.code(secret, 0)); err != nil {
		t.Fatal(err)
	}
	if v := f.stored("kim"); !totp.Sealed(v) || strings.Contains(v, secret) {
		t.Errorf("the registered key is stored as %q", v)
	}
	f.wantSession(f.login("kim", pw, secret), true)

	// The same key after a restart changes nothing.
	before := f.stored("kim")
	again := f.startWith(sealer)
	if f.stored("kim") != before || again.Len() != 0 {
		t.Errorf("a restart changed the stored key or logged %q", again)
	}
	f.wantSession(f.login("kim", pw, secret), true)
	f.wantNoKeyIn(log, secret)
}

// Development without a key stores the keys as they are, as before.
func TestWithoutAKeyStoredPlain(t *testing.T) {
	f := newFixture(t)
	f.startWith(nil)
	secret := f.enroll()
	if v := f.stored("kim"); v != secret {
		t.Errorf("stored %q, want the plain key", v)
	}
	f.wantSession(f.login("kim", pw, secret), true)
}

// The first start with a key encrypts what was stored plain: the registered
// app and the registration somebody is in the middle of.
func TestFirstStartWithAKeyEncryptsPlainKeys(t *testing.T) {
	f := newFixture(t)
	secret := f.enroll()
	if err := f.ops.CreateAdmin(f.ctx, "lee", "이운영", pw); err != nil {
		t.Fatal(err)
	}
	lee, err := f.ops.Login(f.ctx, "lee", pw, "")
	if err != nil {
		t.Fatal(err)
	}
	if f.stored("kim") != secret || f.storedSetup() != lee.Setup.Secret {
		t.Fatal("the test needs plain keys to begin with")
	}

	log := f.startWith(newSealer(t))
	if v := f.stored("kim"); !totp.Sealed(v) || strings.Contains(v, secret) {
		t.Errorf("kim's key is stored as %q", v)
	}
	if v := f.storedSetup(); !totp.Sealed(v) || strings.Contains(v, lee.Setup.Secret) {
		t.Errorf("lee's pending key is stored as %q", v)
	}
	if !strings.Contains(log.String(), "count=2") {
		t.Errorf("log %q, want two keys encrypted", log)
	}
	f.wantNoKeyIn(log, secret)
	f.wantSession(f.login("kim", pw, secret), true)
	if _, _, err := f.ops.ConfirmSetup(f.ctx, lee.Setup.Token, f.code(lee.Setup.Secret, 0)); err != nil {
		t.Errorf("lee goes on registering: %v", err)
	}
}

func TestKeyThatCannotBeOpened(t *testing.T) {
	f := newFixture(t)
	right := newSealer(t)
	f.startWith(right)
	secret := f.enroll()
	f.exec(`DELETE FROM admin_sessions`)
	good := f.stored("kim")

	// Another key, or none: said at the start already.
	for name, tt := range map[string]struct {
		sealer *totp.Sealer
		why    string
	}{
		"another key": {newSealer(t), "another key"},
		"no key":      {nil, "no key"},
	} {
		log := f.startWith(tt.sealer)
		if tt.sealer != nil && (!strings.Contains(log.String(), "admin=kim") || !strings.Contains(log.String(), tt.why)) {
			t.Errorf("%s: the start logged %q", name, log)
		}
		f.wantRefused(log, secret, tt.why)
	}

	// lee's key copied to kim's row, by somebody who can write the database.
	log := f.startWith(right)
	if err := f.ops.CreateAdmin(f.ctx, "lee", "이운영", pw); err != nil {
		t.Fatal(err)
	}
	res, err := f.ops.Login(f.ctx, "lee", pw, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.ops.ConfirmSetup(f.ctx, res.Setup.Token, f.code(res.Setup.Secret, 0)); err != nil {
		t.Fatal(err)
	}
	f.exec(`UPDATE admins SET totp_secret = (SELECT totp_secret FROM admins WHERE id = 'lee'), totp_last_step = 0 WHERE id = 'kim'`)
	f.wantRefused(log, res.Setup.Secret, "another administrator")

	// A plain key written while the server runs opens nothing either.
	f.exec(`UPDATE admins SET totp_secret = $1 WHERE id = 'kim'`, secret)
	f.wantRefused(log, secret, "not encrypted")

	// The right key and the right value work again; the failures before this did not matter.
	f.exec(`UPDATE admins SET totp_secret = $1 WHERE id = 'kim'`, good)
	if n := f.count(`SELECT failed_logins FROM admins WHERE id = 'kim'`); n != 4 {
		t.Errorf("%d failures counted, want all 4", n)
	}
	f.wantSession(f.login("kim", pw, secret), true)
}

// The way out when the key is lost: register the app again.
func TestResetAuthenticatorAfterLosingTheKey(t *testing.T) {
	f := newFixture(t)
	f.startWith(newSealer(t))
	old := f.enroll()
	f.exec(`DELETE FROM admin_sessions`)
	log := f.startWith(newSealer(t))
	f.wantRefused(log, old, "another key")
	if err := f.ops.ResetAuthenticator(f.ctx, "ubuntu", "kim"); err != nil {
		t.Fatal(err)
	}
	f.wantSession(f.login("kim", pw, f.enroll()), true)
}

// A registration begun under another key fails, and logging in again begins a new one.
func TestPendingRegistrationThatCannotBeOpened(t *testing.T) {
	f := newFixture(t)
	f.startWith(newSealer(t))
	res, err := f.ops.Login(f.ctx, "kim", pw, "")
	if err != nil {
		t.Fatal(err)
	}
	log := f.startWith(newSealer(t))
	a, token, err := f.ops.ConfirmSetup(f.ctx, res.Setup.Token, f.code(res.Setup.Secret, 0))
	if !errors.Is(err, ops.ErrOtpSetupFailed) || token != "" || a.ID != "kim" {
		t.Errorf("confirm: %+v %v", a, err)
	}
	if f.stored("kim") != "" || !strings.Contains(log.String(), "admin=kim") || strings.Contains(log.String(), res.Setup.Secret) {
		t.Errorf("stored %v, log %q", f.stored("kim") != "", log)
	}
	f.wantSession(f.login("kim", pw, f.enroll()), true)
}
