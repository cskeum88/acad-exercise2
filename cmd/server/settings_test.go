package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"campusmobility/internal/wiring"
)

// envOf turns a map into a getenv function.
func envOf(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func problemsOf(t *testing.T, err error) []string {
	t.Helper()
	var ce *wiring.ConfigError
	if !errors.As(err, &ce) {
		t.Fatalf("want *wiring.ConfigError, got %T: %v", err, err)
	}
	return ce.Problems
}

func mentions(ps []string, want string) bool {
	for _, p := range ps {
		if strings.Contains(p, want) {
			return true
		}
	}
	return false
}

func TestLoadSettingsDevelopmentDefaults(t *testing.T) {
	s, err := loadSettings(envOf(nil))
	if err != nil {
		t.Fatalf("an empty environment is a development server with mocks: %v", err)
	}
	c := s.cfg
	if c.Env != wiring.Development || c.Adapters != wiring.AllAdapters(wiring.Mock) {
		t.Errorf("env %q adapters %+v, want development with mocks", c.Env, c.Adapters)
	}
	if s.addr != "127.0.0.1:8080" || s.dbURL != devDatabaseURL {
		t.Errorf("addr %q db %q", s.addr, s.dbURL)
	}
	if c.DemoPassword != "demo1234" {
		t.Errorf("demo password %q, want the development default", c.DemoPassword)
	}
	if len(c.VendorHookSecret) != wiring.MinHookSecretBytes {
		t.Errorf("random hook secret has %d bytes", len(c.VendorHookSecret))
	}
	if len(c.PGHookSecret) != wiring.MinHookSecretBytes || string(c.PGHookSecret) == string(c.VendorHookSecret) {
		t.Errorf("random PG hook secret has %d bytes (it must not be the manufacturer's)", len(c.PGHookSecret))
	}
	if !s.seedDevBikes {
		t.Error("development with the mock manufacturer seeds the development bikes")
	}
	if c.VendorNotifyURL != "http://127.0.0.1:8080/hooks/vendor" || c.SecureCookies {
		t.Errorf("notify URL %q secure %v", c.VendorNotifyURL, c.SecureCookies)
	}
	if c.AllowDevHeader {
		t.Error("the server never trusts the test header")
	}
	if s.adminAddr != "127.0.0.1:8081" {
		t.Errorf("admin addr %q", s.adminAddr)
	}
	want := []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32"), netip.MustParsePrefix("::1/128")}
	if !slices.Equal(c.AdminAllowCIDRs, want) {
		t.Errorf("admin allow list %v, want this computer only %v", c.AdminAllowCIDRs, want)
	}
}

// randomKey is a fresh ADMIN_SECRET_KEY of n bytes; nothing key-shaped is written down.
func randomKey(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.StdEncoding.EncodeToString(b)
}

// ADMIN_SECRET_KEY is optional in development; a line break that came with it is dropped.
func TestLoadSettingsAdminSecretKey(t *testing.T) {
	key := randomKey(32)
	for env, want := range map[string]string{"": "", key: key, key + "\n": key} {
		s, err := loadSettings(envOf(map[string]string{"ADMIN_SECRET_KEY": env}))
		if err != nil || s.cfg.AdminSecretKey != want {
			t.Errorf("%d characters: taken as %d characters, %v", len(env), len(s.cfg.AdminSecretKey), err)
		}
	}
}

// TRUSTED_PROXIES names single addresses: a range would let others speak for clients.
func TestLoadSettingsTrustedProxies(t *testing.T) {
	addrs := func(list ...string) (out []netip.Addr) {
		for _, a := range list {
			out = append(out, netip.MustParseAddr(a))
		}
		return out
	}
	for env, want := range map[string][]netip.Addr{
		"": nil, " , ": nil, "127.0.0.1": addrs("127.0.0.1"),
		"127.0.0.1, ::1,": addrs("127.0.0.1", "::1"), "::ffff:127.0.0.1": addrs("127.0.0.1"),
	} {
		s, err := loadSettings(envOf(map[string]string{"TRUSTED_PROXIES": env}))
		if err != nil || !slices.Equal(s.cfg.TrustedProxies, want) {
			t.Errorf("%q: %v %v, want %v", env, s.cfg.TrustedProxies, err, want)
		}
	}
	for _, env := range []string{"127.0.0.0/8", "0.0.0.0", "::", "caddy", "127.0.0.1:8080", "fe80::1%en0"} {
		_, err := loadSettings(envOf(map[string]string{"TRUSTED_PROXIES": "127.0.0.1," + env}))
		if err == nil || !strings.Contains(err.Error(), "TRUSTED_PROXIES: "+strconv.Quote(env)) {
			t.Errorf("%q: %v, want it refused by name", env, err)
		}
	}
}

func TestLoadSettingsAdminListener(t *testing.T) {
	s, err := loadSettings(envOf(map[string]string{
		"ADMIN_LISTEN_ADDR": "127.0.0.1:18081",
		"ADMIN_ALLOW_CIDRS": " 10.8.0.0/24, 192.0.2.10 ,2001:db8::/32,10.9.1.7/16,",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if s.adminAddr != "127.0.0.1:18081" {
		t.Errorf("admin addr %q", s.adminAddr)
	}
	want := []netip.Prefix{
		netip.MustParsePrefix("10.8.0.0/24"),
		netip.MustParsePrefix("192.0.2.10/32"), // a single address is that address only
		netip.MustParsePrefix("2001:db8::/32"),
		netip.MustParsePrefix("10.9.0.0/16"), // host bits dropped
	}
	if !slices.Equal(s.cfg.AdminAllowCIDRs, want) {
		t.Errorf("admin allow list %v, want %v", s.cfg.AdminAllowCIDRs, want)
	}

	// Port 0 picks a free port for each listener, so the same ":0" is fine.
	if _, err := loadSettings(envOf(map[string]string{"LISTEN_ADDR": "127.0.0.1:0", "ADMIN_LISTEN_ADDR": "127.0.0.1:0"})); err != nil {
		t.Errorf("both on port 0: %v", err)
	}

	// Unreadable entries and a shared port are refused together, with
	// Check's problems, in development too.
	_, err = loadSettings(envOf(map[string]string{
		"ADMIN_ALLOW_CIDRS": "10.8.0.0/24,campus-vpn,10.0.0.0/33",
		"LISTEN_ADDR":       "127.0.0.1:9000",
		"ADMIN_LISTEN_ADDR": "127.0.0.1:9000",
		"APP_ENV":           "prod",
	}))
	ps := problemsOf(t, err)
	for _, w := range []string{`"campus-vpn"`, `"10.0.0.0/33"`, "ADMIN_LISTEN_ADDR", `APP_ENV="prod"`} {
		if !mentions(ps, w) {
			t.Errorf("missing %q in %q", w, ps)
		}
	}
}

func TestLoadSettingsKeepsExistingEnvNames(t *testing.T) {
	s, err := loadSettings(envOf(map[string]string{
		"LISTEN_ADDR":        "127.0.0.1:18080",
		"DATABASE_URL":       "postgres://x@db/y",
		"PUBLIC_BASE_URL":    "https://bike.example.ac.kr/",
		"ADAPTERS":           "mock",
		"VENDOR_HOOK_SECRET": strings.Repeat("v", 40),
		"DEMO_PASSWORD":      "browser-test-pw",
	}))
	if err != nil {
		t.Fatal(err)
	}
	c := s.cfg
	if s.addr != "127.0.0.1:18080" || s.dbURL != "postgres://x@db/y" {
		t.Errorf("addr %q db %q", s.addr, s.dbURL)
	}
	if c.VendorNotifyURL != "https://bike.example.ac.kr/hooks/vendor" || !c.SecureCookies {
		t.Errorf("notify URL %q secure %v", c.VendorNotifyURL, c.SecureCookies)
	}
	if string(c.VendorHookSecret) != strings.Repeat("v", 40) || c.DemoPassword != "browser-test-pw" {
		t.Error("VENDOR_HOOK_SECRET and DEMO_PASSWORD must be used as given")
	}
}

func TestLoadSettingsPicksAdaptersPerSystem(t *testing.T) {
	// Each system's own setting wins over ADAPTERS.
	s, err := loadSettings(envOf(map[string]string{
		"ADAPTERS": "real", "ADAPTER_PG": "mock", "ADAPTER_VENDOR": "mock", "ADAPTER_SCHOOLAUTH": "mock",
		"ADAPTER_ADMINOTP": "mock",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if s.cfg.Adapters != wiring.AllAdapters(wiring.Mock) {
		t.Errorf("adapters %+v, want all mock", s.cfg.Adapters)
	}

	// The real authenticator app check exists (step 6), so choosing it is fine.
	s, err = loadSettings(envOf(map[string]string{"ADAPTER_ADMINOTP": "real"}))
	if err != nil || s.cfg.Adapters.AdminOTP != wiring.Real || s.cfg.Adapters.PG != wiring.Mock {
		t.Errorf("ADAPTER_ADMINOTP=real: %v %+v", err, s.cfg.Adapters)
	}

	// Choosing a real adapter is refused until step 10 adds it, by name.
	_, err = loadSettings(envOf(map[string]string{"ADAPTER_PG": "real", "PG_HOOK_SECRET": strings.Repeat("g", 40)}))
	ps := problemsOf(t, err)
	if len(ps) != 1 || !strings.Contains(ps[0], "ADAPTER_PG=real") || !strings.Contains(ps[0], "step 10") {
		t.Errorf("got %q, want only the missing real PG", ps)
	}
}

func TestLoadSettingsRefusals(t *testing.T) {
	longSecret := strings.Repeat("k", 48)
	// prod is a production environment that is right except for the
	// missing real adapters.
	prod := func(extra map[string]string) map[string]string {
		m := map[string]string{
			"APP_ENV":            "production",
			"ADAPTERS":           "real",
			"PG_SECRET_KEY":      "live_sk_0000",
			"PUBLIC_BASE_URL":    "https://bike.example.ac.kr",
			"VENDOR_HOOK_SECRET": longSecret,
			"PG_HOOK_SECRET":     longSecret,
			"ADMIN_ALLOW_CIDRS":  "10.8.0.0/24",
			"TRUSTED_PROXIES":    "127.0.0.1",
			"ADMIN_SECRET_KEY":   randomKey(32),
		}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}
	tests := []struct {
		name string
		env  map[string]string
		want []string // every one must be reported
		not  []string // none may be reported
	}{
		{"production right but no real adapters yet", prod(nil),
			[]string{"ADAPTER_PG=real", "ADAPTER_VENDOR=real", "ADAPTER_SCHOOLAUTH=real", "step 10"},
			[]string{"mock", "PG_SECRET_KEY", "PUBLIC_BASE_URL", "VENDOR_HOOK_SECRET", "PG_HOOK_SECRET", "DEMO_PASSWORD", "ADMIN_ALLOW_CIDRS", "TRUSTED_PROXIES", "ADMIN_SECRET_KEY"}},
		{"production with nothing set", map[string]string{"APP_ENV": "production"},
			[]string{"ADAPTER_PG=mock", "ADAPTER_VENDOR=mock", "ADAPTER_SCHOOLAUTH=mock", "PUBLIC_BASE_URL", "VENDOR_HOOK_SECRET", "PG_HOOK_SECRET",
				"ADMIN_ALLOW_CIDRS is not set", "TRUSTED_PROXIES is not set", "ADMIN_SECRET_KEY is not set"},
			[]string{"DEMO_PASSWORD"}}, // no development defaults in production
		{"production allowing every address", prod(map[string]string{"ADMIN_ALLOW_CIDRS": "10.8.0.0/24,0.0.0.0/0"}),
			[]string{"ADMIN_ALLOW_CIDRS contains 0.0.0.0/0"}, nil},
		{"production allowing every IPv6 address", prod(map[string]string{"ADMIN_ALLOW_CIDRS": "::/0"}),
			[]string{"ADMIN_ALLOW_CIDRS contains ::/0"}, nil},
		{"production with an unreadable allow list", prod(map[string]string{"ADMIN_ALLOW_CIDRS": "vpn"}),
			[]string{`ADMIN_ALLOW_CIDRS: "vpn"`, "ADMIN_ALLOW_CIDRS is not set"}, nil},
		{"production with one mock", prod(map[string]string{"ADAPTER_VENDOR": "mock"}),
			[]string{"ADAPTER_VENDOR=mock"}, nil},
		{"production with a PG test key", prod(map[string]string{"PG_SECRET_KEY": "test_sk_example000"}),
			[]string{"PG_SECRET_KEY"}, nil},
		{"production with DEMO_PASSWORD", prod(map[string]string{"DEMO_PASSWORD": "demo1234"}),
			[]string{"DEMO_PASSWORD"}, nil},
		{"production taking reservations at any hour", prod(map[string]string{"RESERVE_ANYTIME": "true"}),
			[]string{"RESERVE_ANYTIME is set"}, nil},
		{"RESERVE_ANYTIME typo", map[string]string{"RESERVE_ANYTIME": "yes"},
			[]string{`RESERVE_ANYTIME="yes"`}, nil},
		{"production over http", prod(map[string]string{"PUBLIC_BASE_URL": "http://bike.example.ac.kr"}),
			[]string{"PUBLIC_BASE_URL"}, nil},
		{"production with a short hook secret", prod(map[string]string{"VENDOR_HOOK_SECRET": "short"}),
			[]string{"VENDOR_HOOK_SECRET"}, nil},
		{"production with a short PG hook secret", prod(map[string]string{"PG_HOOK_SECRET": "short"}),
			[]string{"PG_HOOK_SECRET"}, nil},
		{"production with a short key for the authenticator apps", prod(map[string]string{"ADMIN_SECRET_KEY": randomKey(31)}),
			[]string{"ADMIN_SECRET_KEY: must be base64 of exactly 32 bytes"}, nil},
		{"development with a wrong key for the authenticator apps", map[string]string{"ADMIN_SECRET_KEY": "change-me"},
			[]string{"ADMIN_SECRET_KEY: must be"}, []string{"change-me"}},
		{"APP_ENV typo", map[string]string{"APP_ENV": "prod"},
			[]string{`APP_ENV="prod"`}, nil},
		{"adapter typo", map[string]string{"ADAPTERS": "mocks"},
			[]string{`ADAPTER_PG="mocks"`}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := loadSettings(envOf(tt.env))
			ps := problemsOf(t, err)
			for _, w := range tt.want {
				if !mentions(ps, w) {
					t.Errorf("missing %q in %q", w, ps)
				}
			}
			for _, n := range tt.not {
				if mentions(ps, n) {
					t.Errorf("unexpected %q in %q", n, ps)
				}
			}
		})
	}
}

// RESERVE_ANYTIME=true 이면 개발 서버가 평일 08~22시 밖에도 예약을 받는다 (화면 시험용).
// 기본은 운영 시간만 받는다.
func TestLoadSettingsReserveAnytime(t *testing.T) {
	for env, want := range map[string]bool{"": false, "false": false, "true": true} {
		s, err := loadSettings(envOf(map[string]string{"RESERVE_ANYTIME": env}))
		if err != nil {
			t.Fatalf("RESERVE_ANYTIME=%q: %v", env, err)
		}
		if got := s.cfg.Rental.Hours.Anytime; got != want {
			t.Errorf("RESERVE_ANYTIME=%q: anytime %v, want %v", env, got, want)
		}
		if h := s.cfg.Rental.Hours; h.Open != 8*time.Hour || h.Close != 22*time.Hour {
			t.Errorf("hours %+v, want 08-22", h)
		}
	}
}

func TestDevelopmentConveniencesNeedMocksInDevelopment(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
	}{
		{"production", map[string]string{"APP_ENV": "production"}},
		{"real manufacturer and school login", map[string]string{"ADAPTER_VENDOR": "real", "ADAPTER_SCHOOLAUTH": "real"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := readSettings(envOf(tt.env))
			if s.seedDevBikes {
				t.Error("development bikes seeded")
			}
			if s.cfg.Env == wiring.Production && len(s.cfg.PGHookSecret) != 0 {
				t.Error("random PG hook secret made up in production")
			}
			if len(s.cfg.VendorHookSecret) != 0 {
				t.Error("random hook secret made up")
			}
			if s.cfg.DemoPassword != "" {
				t.Errorf("demo password defaulted to %q", s.cfg.DemoPassword)
			}
		})
	}
	// The refusal then names the missing secret instead of starting.
	_, err := loadSettings(envOf(map[string]string{"ADAPTER_VENDOR": "real"}))
	if ps := problemsOf(t, err); !mentions(ps, "VENDOR_HOOK_SECRET") {
		t.Errorf("real manufacturer without a secret must be refused, got %q", ps)
	}
}

func TestRunRefusesProductionMockWithoutTouchingTheDatabase(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := run(ctx, slog.New(slog.NewTextHandler(io.Discard, nil)), envOf(map[string]string{
		"APP_ENV": "production",
		// Nothing listens here; reaching the database step would fail differently.
		"DATABASE_URL": "postgres://nobody:none@127.0.0.1:1/none?sslmode=disable&connect_timeout=1",
		"LISTEN_ADDR":  "127.0.0.1:0",
	}))
	ps := problemsOf(t, err)
	if !mentions(ps, "ADAPTER_PG=mock") {
		t.Fatalf("want the mock refusal, got %q", ps)
	}
	if strings.Contains(err.Error(), "database") {
		t.Fatalf("refusal must come before the database: %v", err)
	}
}

// The fee rule file is config/fee-rules.json unless FEE_RULES_FILE names
// another. It is never a reason to refuse the start, even in production.
func TestLoadSettingsFeeRulesFile(t *testing.T) {
	s, err := loadSettings(envOf(nil))
	if err != nil || s.cfg.FeeRulesFile != "config/fee-rules.json" || s.cfg.FeeRulesEvery != 2*time.Second {
		t.Fatalf("default: %q every %s (%v)", s.cfg.FeeRulesFile, s.cfg.FeeRulesEvery, err)
	}
	s, err = loadSettings(envOf(map[string]string{"FEE_RULES_FILE": "/etc/campus/fee-rules.json"}))
	if err != nil || s.cfg.FeeRulesFile != "/etc/campus/fee-rules.json" {
		t.Fatalf("FEE_RULES_FILE: %q (%v)", s.cfg.FeeRulesFile, err)
	}
	_, err = loadSettings(envOf(map[string]string{"APP_ENV": "production", "FEE_RULES_FILE": "/nowhere/fee-rules.json"}))
	if mentions(problemsOf(t, err), "FEE_RULES_FILE") {
		t.Fatalf("a fee rule file is not a start condition: %v", err)
	}
}

// The holiday list is config/holidays.json unless HOLIDAYS_FILE names another.
func TestLoadSettingsHolidaysFile(t *testing.T) {
	for env, want := range map[string]string{"": "config/holidays.json", "/etc/campus/holidays.json": "/etc/campus/holidays.json"} {
		s, err := loadSettings(envOf(map[string]string{"HOLIDAYS_FILE": env}))
		if err != nil || s.cfg.HolidaysFile != want {
			t.Errorf("HOLIDAYS_FILE=%q: %q (%v), want %q", env, s.cfg.HolidaysFile, err, want)
		}
	}
}

// The terms and privacy documents are config/legal-documents.json unless LEGAL_DOCUMENTS_FILE names another.
func TestLoadSettingsLegalDocumentsFile(t *testing.T) {
	for env, want := range map[string]string{"": "config/legal-documents.json", "/etc/campus/legal-documents.json": "/etc/campus/legal-documents.json"} {
		s, err := loadSettings(envOf(map[string]string{"LEGAL_DOCUMENTS_FILE": env}))
		if err != nil || s.cfg.LegalDocumentsFile != want {
			t.Errorf("LEGAL_DOCUMENTS_FILE=%q: %q (%v), want %q", env, s.cfg.LegalDocumentsFile, err, want)
		}
	}
}

// STATUS_COLLECT_INTERVAL: how often bike status is collected (F33). A Go
// duration, 1m by default, at least 1s; anything else stops the start.
func TestLoadSettingsStatusCollectInterval(t *testing.T) {
	for env, want := range map[string]time.Duration{"": time.Minute, "2s": 2 * time.Second, "1s": time.Second, "5m": 5 * time.Minute} {
		s, err := loadSettings(envOf(map[string]string{"STATUS_COLLECT_INTERVAL": env}))
		if err != nil {
			t.Fatalf("STATUS_COLLECT_INTERVAL=%q: %v", env, err)
		}
		if got := s.cfg.CollectEvery; got != want {
			t.Errorf("STATUS_COLLECT_INTERVAL=%q: %s, want %s", env, got, want)
		}
	}
	for env, want := range map[string]string{
		"1 minute": `STATUS_COLLECT_INTERVAL="1 minute": must be a duration`,
		"60":       `STATUS_COLLECT_INTERVAL="60": must be a duration`, // no unit
		"999ms":    "STATUS_COLLECT_INTERVAL=999ms: must be at least 1s",
		"0s":       "STATUS_COLLECT_INTERVAL=0s: must be at least 1s",
		"-1m":      "STATUS_COLLECT_INTERVAL=-1m0s: must be at least 1s",
	} {
		_, err := loadSettings(envOf(map[string]string{"STATUS_COLLECT_INTERVAL": env}))
		if ps := problemsOf(t, err); !mentions(ps, want) || len(ps) != 1 {
			t.Errorf("STATUS_COLLECT_INTERVAL=%q: problems %q, want one with %q", env, ps, want)
		}
	}
}

// OUTAGE_CHECK_INTERVAL: how often the server checks that the manufacturer
// and the PG answer (F43). A Go duration, 20s by default, 1s to 25s; anything
// else stops the start.
func TestLoadSettingsOutageCheckInterval(t *testing.T) {
	for env, want := range map[string]time.Duration{"": 20 * time.Second, "1s": time.Second, "5s": 5 * time.Second, "25s": 25 * time.Second} {
		s, err := loadSettings(envOf(map[string]string{"OUTAGE_CHECK_INTERVAL": env}))
		if err != nil {
			t.Fatalf("OUTAGE_CHECK_INTERVAL=%q: %v", env, err)
		}
		if got := s.cfg.OutageCheckEvery; got != want {
			t.Errorf("OUTAGE_CHECK_INTERVAL=%q: %s, want %s", env, got, want)
		}
	}
	for env, want := range map[string]string{
		"20 seconds": `OUTAGE_CHECK_INTERVAL="20 seconds": must be a duration`,
		"20":         `OUTAGE_CHECK_INTERVAL="20": must be a duration`, // no unit
		"999ms":      "OUTAGE_CHECK_INTERVAL=999ms: must be at least 1s",
		"0s":         "OUTAGE_CHECK_INTERVAL=0s: must be at least 1s",
		"-20s":       "OUTAGE_CHECK_INTERVAL=-20s: must be at least 1s",
		"25.001s":    "OUTAGE_CHECK_INTERVAL=25.001s: too long",
		"2000000h":   "OUTAGE_CHECK_INTERVAL=2000000h0m0s: too long",
	} {
		_, err := loadSettings(envOf(map[string]string{"OUTAGE_CHECK_INTERVAL": env}))
		if ps := problemsOf(t, err); !mentions(ps, want) || len(ps) != 1 {
			t.Errorf("OUTAGE_CHECK_INTERVAL=%q: problems %q, want one with %q", env, ps, want)
		}
	}
}
