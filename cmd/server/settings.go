package main

import (
	"crypto/rand"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"campusmobility/internal/wiring"
)

// devDatabaseURL is the database of docker-compose.yml on a developer PC.
const devDatabaseURL = "postgres://campus:campus-dev-only@127.0.0.1:55432/campus?sslmode=disable"

// devAdminAllowCIDRs are the addresses the admin listener allows on a
// developer PC: this computer only. Production has no default.
const devAdminAllowCIDRs = "127.0.0.1/32,::1/128"

// defaultFeeRulesFile is the fee rule file, relative to the working directory
// (the repository root on a developer PC, the same place on the server).
const defaultFeeRulesFile = "config/fee-rules.json"

// defaultHolidaysFile is the public holiday list, next to the fee rule file.
const defaultHolidaysFile = "config/holidays.json"

// defaultLegalDocumentsFile is the published documents, next to the fee rule file.
const defaultLegalDocumentsFile = "config/legal-documents.json"

// devDemoPassword is the default password of the mock school login's demo
// accounts. Mock and development only; production refuses DEMO_PASSWORD.
const devDemoPassword = "demo1234"

// settings is everything the server reads from its environment.
type settings struct {
	addr         string
	adminAddr    string // the admin listener (architecture.md 4장 조정 1)
	dbURL        string
	cfg          wiring.Config // WebFiles, AdminFiles and CampusMap are added by run
	seedDevBikes bool          // fill an empty bikes table with the development bikes
	problems     []string      // settings that could not be read, reported with Check's
}

// loadSettings reads the environment and checks it with wiring.Config.Check.
// It touches no database, so a refused configuration stops the server before
// it connects to anything. Every problem is reported at once.
func loadSettings(getenv func(string) string) (settings, error) {
	s := readSettings(getenv)
	ps := s.problems
	if s.addr == s.adminAddr && !strings.HasSuffix(s.addr, ":0") { // ":0" picks a free port for each
		ps = append(ps, fmt.Sprintf("LISTEN_ADDR and ADMIN_LISTEN_ADDR are both %s: the admin listener needs its own port", s.addr))
	}
	if err := s.cfg.Check(); err != nil {
		var ce *wiring.ConfigError
		if !errors.As(err, &ce) {
			return settings{}, err
		}
		ps = append(ps, ce.Problems...)
	}
	if len(ps) > 0 {
		return settings{}, &wiring.ConfigError{Problems: ps}
	}
	return s, nil
}

// readSettings reads the environment without judging it:
//
//	APP_ENV             development (default) | production
//	ADAPTERS            mock (default) | real: default for the four below
//	ADAPTER_PG          mock | real
//	ADAPTER_VENDOR      mock | real
//	ADAPTER_SCHOOLAUTH  mock | real
//	ADAPTER_ADMINOTP    mock | real: administrator authenticator app (mock checks only the password)
//	LISTEN_ADDR, DATABASE_URL, PUBLIC_BASE_URL
//	ADMIN_LISTEN_ADDR   the admin listener (default 127.0.0.1:8081)
//	ADMIN_ALLOW_CIDRS   comma list of operator PC and VPN prefixes the admin
//	                    listener allows (development default: this computer)
//	TRUSTED_PROXIES     comma list of addresses of the reverse proxy in front of
//	                    this server (127.0.0.1 for one on the same computer).
//	                    Only from there the client address in X-Forwarded-For
//	                    is believed. Production needs it
//	ADMIN_SECRET_KEY    encrypts the stored keys of the administrators'
//	                    authenticator apps: base64 of 32 random bytes
//	                    (openssl rand -base64 32). Production needs it. Keep it
//	                    apart from the database backups: without it every
//	                    administrator registers the app again (admin reset-otp)
//	VENDOR_HOOK_SECRET  manufacturer notification secret, 32 bytes or more
//	PG_HOOK_SECRET      PG notification secret, 32 bytes or more
//	PG_SECRET_KEY       PG secret key (real PG adapter)
//	DEMO_PASSWORD       demo password of the mock school login (development only)
//	RESERVE_ANYTIME     true: take reservations at any hour, not only weekdays
//	                    08-22 Korean time (development only: the browser tests
//	                    run at whatever time it is)
//	FEE_RULES_FILE      the fee rule file (default config/fee-rules.json). It is
//	                    read every 2 seconds; a rule that passes the checks
//	                    applies to new rentals. A missing or wrong file never
//	                    stops the server: the latest applied rule stays
//	HOLIDAYS_FILE       the public holidays without reservations (default
//	                    config/holidays.json), read at start. The server does
//	                    not start with a missing or wrong file
//	LEGAL_DOCUMENTS_FILE  the terms and privacy documents people agree to before
//	                    reserving (default config/legal-documents.json), read at
//	                    start. The server does not start with a missing or wrong
//	                    file, with a text changed under a version that was already
//	                    published, or (in production) with a draft
//	STATUS_COLLECT_INTERVAL  how often bike status (battery, map position) is
//	                    collected from the manufacturer: a Go duration, default
//	                    1m, at least 1s (the browser tests use 2s)
//	OUTAGE_CHECK_INTERVAL  how often the server checks that the manufacturer and
//	                    the PG answer; two failures in a row pause new
//	                    reservations: a Go duration, default 20s, 1s to 25s
//	                    (the browser tests use 1s)
//	DEV_CLOCK_ADJUSTABLE true: the app clock can be moved forward with
//	                    POST /dev/clock/advance {"minutes": n} and back with
//	                    POST /dev/clock/reset (development only: the browser
//	                    tests show a 47-minute ride without waiting)
func readSettings(getenv func(string) string) settings {
	get := func(key, def string) string {
		if v := getenv(key); v != "" {
			return v
		}
		return def
	}

	s := settings{
		addr:      get("LISTEN_ADDR", "127.0.0.1:8080"),
		adminAddr: get("ADMIN_LISTEN_ADDR", "127.0.0.1:8081"),
		dbURL:     get("DATABASE_URL", devDatabaseURL),
	}
	cfg := wiring.DefaultConfig()
	cfg.Env = wiring.Env(get("APP_ENV", string(wiring.Development)))
	all := get("ADAPTERS", string(wiring.Mock))
	cfg.Adapters = wiring.Adapters{
		PG:         wiring.AdapterKind(get("ADAPTER_PG", all)),
		Vendor:     wiring.AdapterKind(get("ADAPTER_VENDOR", all)),
		SchoolAuth: wiring.AdapterKind(get("ADAPTER_SCHOOLAUTH", all)),
		AdminOTP:   wiring.AdapterKind(get("ADAPTER_ADMINOTP", all)),
	}
	base := strings.TrimRight(get("PUBLIC_BASE_URL", "http://"+s.addr), "/")
	cfg.VendorNotifyURL = base + "/hooks/vendor"
	cfg.SecureCookies = isHTTPS(base)
	cfg.VendorHookSecret = []byte(getenv("VENDOR_HOOK_SECRET"))
	cfg.PGHookSecret = []byte(getenv("PG_HOOK_SECRET"))
	cfg.PGSecretKey = getenv("PG_SECRET_KEY")
	cfg.AdminSecretKey = strings.TrimSpace(getenv("ADMIN_SECRET_KEY"))
	cfg.FeeRulesFile = get("FEE_RULES_FILE", defaultFeeRulesFile)
	cfg.HolidaysFile = get("HOLIDAYS_FILE", defaultHolidaysFile)
	cfg.LegalDocumentsFile = get("LEGAL_DOCUMENTS_FILE", defaultLegalDocumentsFile)
	cfg.DemoPassword = getenv("DEMO_PASSWORD")
	allow := getenv("ADMIN_ALLOW_CIDRS")
	if allow == "" && cfg.Env == wiring.Development {
		allow = devAdminAllowCIDRs
	}
	cfg.AdminAllowCIDRs, s.problems = parsePrefixes(allow)
	for _, f := range strings.FieldsFunc(getenv("TRUSTED_PROXIES"), func(r rune) bool { return r == ',' || r == ' ' }) {
		a, err := netip.ParseAddr(f)
		if err != nil || a.Zone() != "" || a.IsUnspecified() {
			s.problems = append(s.problems, fmt.Sprintf("TRUSTED_PROXIES: %q is not an address (a range is not allowed)", f))
			continue
		}
		cfg.TrustedProxies = append(cfg.TrustedProxies, a.Unmap())
	}
	switch v := getenv("RESERVE_ANYTIME"); v {
	case "", "false":
	case "true":
		cfg.Rental.Hours.Anytime = true // Check refuses it in production
	default:
		s.problems = append(s.problems, fmt.Sprintf("RESERVE_ANYTIME=%q: must be true or false", v))
	}
	if v := getenv("STATUS_COLLECT_INTERVAL"); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			cfg.CollectEvery = d // Check refuses less than wiring.MinCollectEvery
		} else {
			s.problems = append(s.problems, fmt.Sprintf("STATUS_COLLECT_INTERVAL=%q: must be a duration such as 1m or 30s", v))
		}
	}
	if v := getenv("OUTAGE_CHECK_INTERVAL"); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			cfg.OutageCheckEvery = d // Check refuses less than wiring.MinOutageCheckEvery and too long for AD-A002
		} else {
			s.problems = append(s.problems, fmt.Sprintf("OUTAGE_CHECK_INTERVAL=%q: must be a duration such as 20s or 5s", v))
		}
	}
	switch v := getenv("DEV_CLOCK_ADJUSTABLE"); v {
	case "", "false":
	case "true":
		cfg.DevClockAdjustable = true // Check refuses it in production
	default:
		s.problems = append(s.problems, fmt.Sprintf("DEV_CLOCK_ADJUSTABLE=%q: must be true or false", v))
	}

	// Conveniences for a developer PC only. They never apply in production,
	// so there Check sees the settings exactly as the operator wrote them.
	if cfg.Env == wiring.Development && cfg.Adapters.SchoolAuth == wiring.Mock && cfg.DemoPassword == "" {
		cfg.DemoPassword = devDemoPassword
	}
	if cfg.Env == wiring.Development && cfg.Adapters.PG == wiring.Mock && len(cfg.PGHookSecret) == 0 {
		cfg.PGHookSecret = randomSecret() // the mock PG sends no notices; nobody else may either
	}
	if cfg.Env == wiring.Development && cfg.Adapters.Vendor == wiring.Mock {
		s.seedDevBikes = true
		if len(cfg.VendorHookSecret) == 0 {
			// The mock manufacturer runs in this process, so a fresh secret per start is enough.
			cfg.VendorHookSecret = randomSecret()
		}
	}
	s.cfg = cfg
	return s
}

// parsePrefixes reads a comma list of CIDR prefixes ("10.8.0.0/24") or single
// addresses ("192.0.2.10", taken as /32 or /128).
func parsePrefixes(list string) ([]netip.Prefix, []string) {
	var out []netip.Prefix
	var bad []string
	for _, f := range strings.Split(list, ",") {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		if p, err := netip.ParsePrefix(f); err == nil {
			out = append(out, p.Masked())
			continue
		}
		if a, err := netip.ParseAddr(f); err == nil && a.Zone() == "" {
			out = append(out, netip.PrefixFrom(a, a.BitLen()))
			continue
		}
		bad = append(bad, fmt.Sprintf("ADMIN_ALLOW_CIDRS: %q is not an address or CIDR prefix", f))
	}
	return out, bad
}

func isHTTPS(base string) bool {
	u, err := url.Parse(base)
	return err == nil && u.Scheme == "https" && u.Host != ""
}

func randomSecret() []byte {
	b := make([]byte, wiring.MinHookSecretBytes)
	_, _ = rand.Read(b)
	return b
}
