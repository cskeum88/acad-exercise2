package wiring

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"campusmobility/internal/testkit"
)

// devConfig is a development configuration with mock adapters, as the
// developer PC and the tests run it.
func devConfig() Config {
	c := DefaultConfig()
	c.VendorHookSecret = bytes.Repeat([]byte("s"), MinHookSecretBytes)
	c.PGHookSecret = bytes.Repeat([]byte("g"), MinHookSecretBytes)
	c.DemoPassword = "demo"
	return c
}

// prodConfig is a production configuration that is right in every respect
// except that the real adapters do not exist yet.
func prodConfig() Config {
	c := DefaultConfig()
	c.Env = Production
	c.Adapters = AllAdapters(Real)
	c.PGSecretKey = "live_" + "fake-key-for-tests" // not a real key; split so it is not key-shaped
	c.SecureCookies = true
	c.VendorHookSecret = bytes.Repeat([]byte("p"), MinHookSecretBytes)
	c.PGHookSecret = bytes.Repeat([]byte("g"), MinHookSecretBytes)
	c.AdminAllowCIDRs = []netip.Prefix{netip.MustParsePrefix("10.8.0.0/24"), netip.MustParsePrefix("192.0.2.10/32")}
	c.TrustedProxies = []netip.Addr{netip.MustParseAddr("127.0.0.1")}
	c.LegalDocumentsFile = "legal-documents.json" // Check does not read it; Build does
	c.AdminSecretKey = randomKey(32)
	return c
}

// randomKey is a fresh ADMIN_SECRET_KEY of n bytes; nothing key-shaped is written down.
func randomKey(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.StdEncoding.EncodeToString(b)
}

func problems(t *testing.T, err error) []string {
	t.Helper()
	if err == nil {
		return nil
	}
	var ce *ConfigError
	if !errors.As(err, &ce) {
		t.Fatalf("want *ConfigError, got %T: %v", err, err)
	}
	return ce.Problems
}

func hasProblem(ps []string, want string) bool {
	for _, p := range ps {
		if strings.Contains(p, want) {
			return true
		}
	}
	return false
}

func TestCheckPassesDevelopmentWithMocks(t *testing.T) {
	if err := devConfig().Check(); err != nil {
		t.Fatalf("development with mock adapters must start: %v", err)
	}
	// Development does not care about the production-only switches.
	c := devConfig()
	c.AllowDevHeader = true
	c.PGSecretKey = "test_sk_abc"
	c.Rental.Hours.Anytime = true
	if err := c.Check(); err != nil {
		t.Fatalf("development may use the dev header, PG test keys and RESERVE_ANYTIME: %v", err)
	}
}

// Development may leave the admin allow list empty (nobody gets in) or open
// it wide on a developer PC; only production refuses those.
func TestCheckAdminAllowListInDevelopment(t *testing.T) {
	for _, allow := range [][]netip.Prefix{nil, {netip.MustParsePrefix("0.0.0.0/0")}} {
		c := devConfig()
		c.AdminAllowCIDRs = allow
		if err := c.Check(); err != nil {
			t.Errorf("development with %v: %v", allow, err)
		}
	}
}

func TestCheckProductionWithoutRealAdaptersSaysStep10(t *testing.T) {
	ps := problems(t, prodConfig().Check())
	if len(ps) != 3 {
		t.Fatalf("want one step-10 problem per outside system, got %q", ps)
	}
	for _, p := range ps {
		if !strings.Contains(p, "step 10") || strings.Contains(p, "mock") {
			t.Errorf("want only the missing-real-adapter error, got %q", p)
		}
	}
}

func TestCheckRefusals(t *testing.T) {
	tests := []struct {
		name   string
		change func(*Config)
		want   string
	}{
		{"production with mock PG", func(c *Config) { c.Adapters.PG = Mock }, "ADAPTER_PG=mock"},
		{"production with mock manufacturer", func(c *Config) { c.Adapters.Vendor = Mock }, "ADAPTER_VENDOR=mock"},
		{"production with mock school login", func(c *Config) { c.Adapters.SchoolAuth = Mock }, "ADAPTER_SCHOOLAUTH=mock"},
		{"production with mock administrator authenticator", func(c *Config) { c.Adapters.AdminOTP = Mock }, "ADAPTER_ADMINOTP=mock"},
		{"Toss secret test key", func(c *Config) { c.PGSecretKey = "test_sk_example000" }, "PG_SECRET_KEY"},
		{"Toss API-individual test key", func(c *Config) { c.PGSecretKey = "test_gsk_example000" }, "PG_SECRET_KEY"},
		{"demo password set", func(c *Config) { c.DemoPassword = "demo1234" }, "DEMO_PASSWORD"},
		{"dev header allowed", func(c *Config) { c.AllowDevHeader = true }, "X-Dev-User"},
		{"reservations at any hour", func(c *Config) { c.Rental.Hours.Anytime = true }, "RESERVE_ANYTIME"},
		{"no key for the authenticator apps", func(c *Config) { c.AdminSecretKey = "" }, "ADMIN_SECRET_KEY is not set"},
		{"key for the authenticator apps one byte short", func(c *Config) { c.AdminSecretKey = randomKey(31) }, "ADMIN_SECRET_KEY: must be base64 of exactly 32 bytes"},
		{"key for the authenticator apps one byte long", func(c *Config) { c.AdminSecretKey = randomKey(33) }, "ADMIN_SECRET_KEY: must be"},
		{"key for the authenticator apps not base64", func(c *Config) { c.AdminSecretKey = strings.Repeat("*", 44) }, "ADMIN_SECRET_KEY: must be"},
		{"no legal documents", func(c *Config) { c.LegalDocumentsFile = "" }, "LEGAL_DOCUMENTS_FILE"},
		{"public URL not https", func(c *Config) { c.SecureCookies = false }, "PUBLIC_BASE_URL"},
		{"hook secret missing", func(c *Config) { c.VendorHookSecret = nil }, "VENDOR_HOOK_SECRET"},
		{"hook secret too short", func(c *Config) { c.VendorHookSecret = bytes.Repeat([]byte("x"), MinHookSecretBytes-1) }, "VENDOR_HOOK_SECRET"},
		{"PG hook secret missing", func(c *Config) { c.PGHookSecret = nil }, "PG_HOOK_SECRET"},
		{"PG hook secret too short", func(c *Config) { c.PGHookSecret = bytes.Repeat([]byte("x"), MinHookSecretBytes-1) }, "PG_HOOK_SECRET"},
		{"no reconciliation", func(c *Config) { c.ReconcileEvery = 0 }, "reconciling payments"},
		{"reconciliation too late for 5 minutes", func(c *Config) { c.ReconcileEvery = 4*time.Minute + time.Second }, "reconciling payments"},
		{"unknown APP_ENV", func(c *Config) { c.Env = "prod" }, `APP_ENV="prod"`},
		{"unknown adapter kind", func(c *Config) { c.Adapters.Vendor = "fake" }, `ADAPTER_VENDOR="fake"`},
		{"reverse proxy not named", func(c *Config) { c.TrustedProxies = nil }, "TRUSTED_PROXIES is not set"},
		{"admin allow list unset", func(c *Config) { c.AdminAllowCIDRs = nil }, "ADMIN_ALLOW_CIDRS is not set"},
		{"admin allow list empty", func(c *Config) { c.AdminAllowCIDRs = []netip.Prefix{} }, "ADMIN_ALLOW_CIDRS is not set"},
		{"admin allows every IPv4 address", func(c *Config) {
			c.AdminAllowCIDRs = append(c.AdminAllowCIDRs, netip.MustParsePrefix("0.0.0.0/0"))
		}, "ADMIN_ALLOW_CIDRS contains 0.0.0.0/0"},
		{"admin allows every IPv6 address", func(c *Config) {
			c.AdminAllowCIDRs = []netip.Prefix{netip.MustParsePrefix("::/0")}
		}, "ADMIN_ALLOW_CIDRS contains ::/0"},
		{"admin allow list with a zero prefix", func(c *Config) {
			c.AdminAllowCIDRs = []netip.Prefix{{}}
		}, "ADMIN_ALLOW_CIDRS has an invalid prefix"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := prodConfig()
			tt.change(&c)
			ps := problems(t, c.Check())
			if !hasProblem(ps, tt.want) {
				t.Fatalf("want a problem mentioning %q, got %q", tt.want, ps)
			}
		})
	}
}

func TestCheckReportsEveryProblemAtOnce(t *testing.T) {
	c := DefaultConfig() // mock adapters, no secret
	c.Env = Production
	c.PGSecretKey = "test_sk_abc"
	c.DemoPassword = "demo1234"
	c.AllowDevHeader = true
	err := c.Check()
	ps := problems(t, err)
	for _, want := range []string{"ADAPTER_PG", "ADAPTER_VENDOR", "ADAPTER_SCHOOLAUTH", "ADAPTER_ADMINOTP",
		"PG_SECRET_KEY", "DEMO_PASSWORD", "X-Dev-User", "PUBLIC_BASE_URL", "VENDOR_HOOK_SECRET", "PG_HOOK_SECRET", "ADMIN_ALLOW_CIDRS", "LEGAL_DOCUMENTS_FILE", "TRUSTED_PROXIES", "ADMIN_SECRET_KEY"} {
		if !hasProblem(ps, want) {
			t.Errorf("missing problem %q in %q", want, ps)
		}
	}
	if len(ps) != 14 {
		t.Errorf("want 14 problems, got %d: %q", len(ps), ps)
	}
	if !strings.Contains(err.Error(), "DEMO_PASSWORD") || !strings.Contains(err.Error(), "ADAPTER_PG") {
		t.Errorf("one error message must carry all problems: %v", err)
	}
}

// ADMIN_SECRET_KEY is optional in development, but a wrong one is never
// taken for none: the keys of the apps would be stored plain unnoticed.
func TestCheckAdminSecretKeyInDevelopment(t *testing.T) {
	c := devConfig()
	for key, want := range map[string]bool{"": true, randomKey(32): true, randomKey(16): false, "change-me": false} {
		c.AdminSecretKey = key
		ps := problems(t, c.Check())
		if want && len(ps) != 0 || !want && (len(ps) != 1 || !strings.Contains(ps[0], "ADMIN_SECRET_KEY")) {
			t.Errorf("%d characters: problems %q, want accepted %v", len(key), ps, want)
		}
		if key != "" && hasProblem(ps, key) {
			t.Errorf("the problem repeats the key: %q", ps)
		}
	}
}

func TestIsPGTestKey(t *testing.T) {
	tests := []struct {
		key  string
		want bool
	}{
		{"test_sk_example000", true},
		{"test_gsk_example000", true},
		{"test_ck_example000", true},
		{"  test_sk_padded", true},
		{"TEST_SK_UPPER", true},
		{"live_sk_0123456789", false},
		{"live_gsk_0123456789", false},
		{"", false},
	}
	for _, tt := range tests {
		if got := isPGTestKey(tt.key); got != tt.want {
			t.Errorf("isPGTestKey(%q) = %v, want %v", tt.key, got, tt.want)
		}
	}
}

func TestBuildRefusesProductionMockBeforeTouchingTheDatabase(t *testing.T) {
	c := devConfig()
	c.Env = Production
	// A nil pool would panic if Build got as far as the database.
	app, err := Build(context.Background(), nil, testkit.NewClock(), c, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if app != nil {
		t.Fatal("app built despite a refused configuration")
	}
	if ps := problems(t, err); !hasProblem(ps, "ADAPTER_PG=mock") {
		t.Fatalf("want the mock refusal, got %v", err)
	}
}

// The status collection interval cannot be shorter than MinCollectEvery,
// in development as in production.
func TestCheckStatusCollectInterval(t *testing.T) {
	for _, c := range []Config{devConfig(), prodConfig()} {
		c.CollectEvery = MinCollectEvery - time.Nanosecond
		if ps := problems(t, c.Check()); !hasProblem(ps, "STATUS_COLLECT_INTERVAL") {
			t.Errorf("%s: %q, want the interval refused", c.Env, ps)
		}
	}
	c := devConfig()
	c.CollectEvery = MinCollectEvery
	if err := c.Check(); err != nil {
		t.Errorf("exactly %s: %v", MinCollectEvery, err)
	}
	if DefaultConfig().CollectEvery != time.Minute {
		t.Errorf("default %s, want the design's 1 minute", DefaultConfig().CollectEvery)
	}
}

// An outage must pause reservations within 1 minute (AD-A002): two intervals
// and one 10-second time limit at worst, so 25 seconds is the longest interval.
func TestCheckOutageCheckInterval(t *testing.T) {
	const tooShort, tooLong = "must be at least 1s", "AD-A002"
	every := func(d time.Duration) func(*Config) { return func(c *Config) { c.OutageCheckEvery = d } }
	tests := []struct {
		name   string
		change func(*Config)
		want   string // "": accepted
	}{
		{"the default", func(*Config) {}, ""},
		{"1s", every(time.Second), ""},
		{"just below 1s", every(time.Second - time.Nanosecond), tooShort},
		{"999ms", every(999 * time.Millisecond), tooShort},
		{"zero", every(0), tooShort},
		{"negative", every(-time.Minute), tooShort},
		{"25s is exactly 1 minute", every(25 * time.Second), ""},
		{"just above 25s", every(25*time.Second + time.Nanosecond), tooLong},
		{"25.001s", every(25001 * time.Millisecond), tooLong},
		{"too long to double", every(math.MaxInt64), tooLong},
		{"a third failure to wait for", func(c *Config) { c.Rental.OutageAfter = 3 }, tooLong},
		{"time limit 20s", func(c *Config) { c.Rental.PingTimeout = 20 * time.Second }, ""},
		{"time limit above 20s", func(c *Config) { c.Rental.PingTimeout = 20*time.Second + time.Nanosecond }, tooLong},
		{"too short with a long time limit", func(c *Config) {
			c.OutageCheckEvery = 0
			c.Rental.PingTimeout = 2 * time.Minute
		}, tooShort},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := devConfig()
			tt.change(&c)
			ps := problems(t, c.Check())
			if tt.want == "" {
				if len(ps) != 0 {
					t.Fatalf("problems %q, want it accepted", ps)
				}
				return
			}
			if len(ps) != 1 || !strings.Contains(ps[0], "OUTAGE_CHECK_INTERVAL") || !strings.Contains(ps[0], tt.want) {
				t.Fatalf("problems %q, want one naming OUTAGE_CHECK_INTERVAL and %q", ps, tt.want)
			}
			p := prodConfig()
			tt.change(&p)
			if ps := problems(t, p.Check()); !hasProblem(ps, "OUTAGE_CHECK_INTERVAL") {
				t.Errorf("production: %q, want the interval refused", ps)
			}
		})
	}
	if DefaultConfig().OutageCheckEvery != 20*time.Second {
		t.Errorf("default %s, want the design's 20 seconds", DefaultConfig().OutageCheckEvery)
	}
}

// Without a right holiday list the server does not start: it would take
// reservations on holidays and nobody would notice.
func TestBuildRefusesAMissingOrWrongHolidayList(t *testing.T) {
	wrong := filepath.Join(t.TempDir(), "holidays.json")
	if err := os.WriteFile(wrong, []byte(`{"coversUntil": "2027-12-31", "holidays": [{"date": "2027-13-01", "name": "x"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for file, want := range map[string]string{wrong: "2027-13-01", filepath.Join(t.TempDir(), "none.json"): "none.json"} {
		c := devConfig()
		c.HolidaysFile = file
		// A nil pool would panic if Build got as far as the database.
		app, err := Build(context.Background(), nil, testkit.NewClock(), c, slog.New(slog.NewTextHandler(io.Discard, nil)))
		if app != nil {
			t.Fatalf("app built with %s", file)
		}
		if ps := problems(t, err); !hasProblem(ps, "HOLIDAYS_FILE") || !hasProblem(ps, want) {
			t.Errorf("%s: %q, want HOLIDAYS_FILE and %q named", file, ps, want)
		}
	}
}
