package wiring

// ADMIN_SECRET_KEY 로 시작한 서버는 인증 앱 키를 암호화해서 둔다 (9-1단계)

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"

	"campusmobility/internal/domain/ops"
	"campusmobility/internal/shared/totp"
	"campusmobility/internal/testkit"
)

func TestBuildWithAnAdminSecretKey(t *testing.T) {
	ctx := context.Background()
	pool := testkit.DB(t)
	clk := testkit.NewClock()
	c := devConfig()
	c.Adapters.AdminOTP = Real
	c.Ops.BcryptCost = bcrypt.MinCost
	start := func(key string) (*ops.Service, string) {
		t.Helper()
		var log bytes.Buffer
		c.AdminSecretKey = key
		app, err := Build(ctx, pool, clk, c, slog.New(slog.NewTextHandler(&log, nil)))
		if err != nil {
			t.Fatal(err)
		}
		if key != "" && strings.Contains(log.String(), key) {
			t.Error("the log holds the key")
		}
		return app.Ops, log.String()
	}
	stored := func() (v string) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT totp_secret FROM admins WHERE id = 'kim'`).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}

	// Development without a key: plain as before, and said so.
	o, log := start("")
	if !strings.Contains(log, "ADMIN_SECRET_KEY is not set") {
		t.Errorf("log %q, want the warning", log)
	}
	if err := o.CreateAdmin(ctx, "kim", "김운영", "correct-horse-1"); err != nil {
		t.Fatal(err)
	}
	res, err := o.Login(ctx, "kim", "correct-horse-1", "")
	if err != nil {
		t.Fatal(err)
	}
	code := func() string {
		code, err := totp.Code(res.Setup.Secret, totp.Step(clk.Now()))
		if err != nil {
			t.Fatal(err)
		}
		return code
	}
	if _, _, err := o.ConfirmSetup(ctx, res.Setup.Token, code()); err != nil {
		t.Fatal(err)
	}
	if stored() != res.Setup.Secret {
		t.Fatalf("stored %q without a key", stored())
	}

	// The next start with a key encrypts it, and the same app still logs in.
	key := randomKey(32)
	for _, when := range []string{"first start with the key", "the next start"} {
		o, log := start(key)
		if v := stored(); !totp.Sealed(v) || strings.Contains(v, res.Setup.Secret) {
			t.Errorf("%s: stored as %q", when, v)
		}
		if strings.Contains(log, "ADMIN_SECRET_KEY is not set") || strings.Contains(log, res.Setup.Secret) {
			t.Errorf("%s: log %q", when, log)
		}
		clk.Advance(totp.Period)
		if got, err := o.Login(ctx, "kim", "correct-horse-1", code()); err != nil || got.Token == "" {
			t.Errorf("%s: login %+v %v", when, got, err)
		}
	}

	// A start with another key says who cannot log in.
	if _, log := start(randomKey(32)); !strings.Contains(log, "admin=kim") || !strings.Contains(log, "another key") {
		t.Errorf("log %q, want kim named", log)
	}
}
