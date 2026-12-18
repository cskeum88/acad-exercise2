package wiring

import (
	"fmt"
	"strings"
	"time"

	"campusmobility/internal/domain/billing"
	"campusmobility/internal/domain/rental"
	"campusmobility/internal/shared/totp"
)

// Env says what kind of server is running.
type Env string

const (
	Development Env = "development" // developer PC and tests: mock adapters allowed
	Production  Env = "production"  // the 운영 서버: mock adapters and test keys refused (AD-CON005)
)

// AdapterKind picks the mock or the real adapter for one outside system.
type AdapterKind string

const (
	Mock AdapterKind = "mock"
	Real AdapterKind = "real"
)

// Adapters picks an adapter for each outside system (F37). Only this package
// reads it, so switching between mock and real never touches the domain
// modules (AD-M001).
type Adapters struct {
	PG         AdapterKind // 결제 (PG)
	Vendor     AdapterKind // 기기 제조사
	SchoolAuth AdapterKind // 학교 인증
	AdminOTP   AdapterKind // 관리자 휴대폰 인증 앱 (모의: 개발 중 비밀번호만 확인)
}

// AllAdapters uses the same kind for every outside system.
func AllAdapters(k AdapterKind) Adapters {
	return Adapters{PG: k, Vendor: k, SchoolAuth: k, AdminOTP: k}
}

// String describes the choice for logs and the audit log, e.g. "pg=mock vendor=mock schoolauth=mock".
func (a Adapters) String() string {
	return fmt.Sprintf("pg=%s vendor=%s schoolauth=%s adminotp=%s", a.PG, a.Vendor, a.SchoolAuth, a.AdminOTP)
}

// MinHookSecretBytes is the shortest accepted notification signing secret.
const MinHookSecretBytes = 32

// MinCollectEvery is the shortest bike status collection interval
// (STATUS_COLLECT_INTERVAL). The design value is 1 minute; shorter is for
// demos and browser tests.
const MinCollectEvery = time.Second

// MinOutageCheckEvery is the shortest interval of asking whether the
// manufacturer and the PG answer (OUTAGE_CHECK_INTERVAL). The design value is
// 20 seconds; shorter is for demos and browser tests.
const MinOutageCheckEvery = time.Second

// pgTestKeyPrefixes are how PG test keys start. Korean PGs mark test keys
// with a "test_" prefix (Toss Payments: test_sk_…, test_gsk_…, test_ck_…),
// so the bare prefix catches them all; live keys start with "live_".
// Add a PG's own test-key format here when it differs.
var pgTestKeyPrefixes = []string{"test_"}

// isPGTestKey reports whether key looks like a PG test key.
func isPGTestKey(key string) bool {
	k := strings.ToLower(strings.TrimSpace(key))
	for _, p := range pgTestKeyPrefixes {
		if strings.HasPrefix(k, p) {
			return true
		}
	}
	return false
}

// ConfigError lists every reason a configuration is refused, so an operator
// fixes them in one go instead of one restart at a time.
type ConfigError struct {
	Problems []string
}

func (e *ConfigError) Error() string {
	return "refusing to start: " + strings.Join(e.Problems, "; ")
}

// outsideSystem is one outside system as configured.
type outsideSystem struct {
	name    string      // for messages
	envVar  string      // the setting that picks its adapter
	kind    AdapterKind // chosen adapter
	hasReal bool        // the real adapter exists (step 10)
}

func (a Adapters) systems() []outsideSystem {
	return []outsideSystem{
		{"PG", "ADAPTER_PG", a.PG, realPayment != nil},
		{"manufacturer", "ADAPTER_VENDOR", a.Vendor, realDevice != nil},
		{"school login", "ADAPTER_SCHOOLAUTH", a.SchoolAuth, realAuth != nil},
		{"administrator authenticator", "ADAPTER_ADMINOTP", a.AdminOTP, true}, // 실제(RFC 6238)는 6단계에 있다
	}
}

// adminSealer returns what encrypts the administrators' authenticator keys,
// nil without ADMIN_SECRET_KEY. The error never repeats the key.
func (c Config) adminSealer() (*totp.Sealer, error) {
	if c.AdminSecretKey == "" {
		return nil, nil
	}
	return totp.NewSealer(c.AdminSecretKey)
}

// Check refuses configurations the server must not start with. It needs no
// database, so the server runs it before connecting. In production it
// refuses mock adapters, PG test keys and every test-only switch (including RESERVE_ANYTIME and DEV_CLOCK_ADJUSTABLE)
// (architecture.md 3장 ③ 모의 연동 차단, AD-CON005). The messages name the
// environment variables of cmd/server, since that is where operators fix them.
func (c Config) Check() error {
	var p []string
	switch c.Env {
	case Development, Production:
	default:
		p = append(p, fmt.Sprintf("APP_ENV=%q: must be %q or %q", c.Env, Development, Production))
	}
	for _, s := range c.Adapters.systems() {
		switch s.kind {
		case Mock:
			if c.Env == Production {
				p = append(p, fmt.Sprintf("%s=mock: the production server must not use the mock %s adapter", s.envVar, s.name))
			}
		case Real:
			if !s.hasReal {
				p = append(p, fmt.Sprintf("%s=real: the real %s adapter does not exist yet (it comes in step 10)", s.envVar, s.name))
			}
		default:
			p = append(p, fmt.Sprintf("%s=%q: must be %q or %q", s.envVar, s.kind, Mock, Real))
		}
	}
	if c.CollectEvery < MinCollectEvery {
		p = append(p, fmt.Sprintf("STATUS_COLLECT_INTERVAL=%s: must be at least %s", c.CollectEvery, MinCollectEvery))
	}
	// At worst a system stops answering right after a good check. The failing
	// check that pauses reservations then starts OutageAfter intervals later
	// and takes up to PingTimeout. An interval above the limit is refused
	// first, so the sum cannot overflow.
	switch after, timeout := c.Rental.OutageAfter, c.Rental.PingTimeout; {
	case c.OutageCheckEvery < MinOutageCheckEvery:
		p = append(p, fmt.Sprintf("OUTAGE_CHECK_INTERVAL=%s: must be at least %s", c.OutageCheckEvery, MinOutageCheckEvery))
	case c.OutageCheckEvery > rental.OutageWithin || time.Duration(after)*c.OutageCheckEvery+timeout > rental.OutageWithin:
		p = append(p, fmt.Sprintf("OUTAGE_CHECK_INTERVAL=%s: too long, an outage must pause reservations within %s (%d failed checks in a row, each up to %s) (AD-A002)",
			c.OutageCheckEvery, rental.OutageWithin, after, timeout))
	}
	if c.ReconcileEvery <= 0 || c.ReconcileEvery+c.Reconcile.Grace > billing.DetectWithin {
		p = append(p, fmt.Sprintf("reconciling payments every %s (grace %s): mismatches must be found within %s (AD-I002)",
			c.ReconcileEvery, c.Reconcile.Grace, billing.DetectWithin))
	}
	if len(c.PGHookSecret) < MinHookSecretBytes {
		p = append(p, fmt.Sprintf("PG_HOOK_SECRET is missing or shorter than %d bytes", MinHookSecretBytes))
	}
	if len(c.VendorHookSecret) < MinHookSecretBytes {
		p = append(p, fmt.Sprintf("VENDOR_HOOK_SECRET is missing or shorter than %d bytes", MinHookSecretBytes))
	}
	if c.Env == Production {
		if isPGTestKey(c.PGSecretKey) {
			p = append(p, "PG_SECRET_KEY is a PG test key: the production server needs a live key")
		}
		if c.DemoPassword != "" {
			p = append(p, "DEMO_PASSWORD is set: demo accounts exist only with the mock school login")
		}
		if c.AllowDevHeader {
			p = append(p, "the X-Dev-User test header is allowed: it is for automated tests only")
		}
		if c.Rental.Hours.Anytime {
			p = append(p, "RESERVE_ANYTIME is set: reservations are taken only on weekdays 08:00-22:00; taking them at any hour is for development tests only")
		}
		if c.DevClockAdjustable {
			p = append(p, "DEV_CLOCK_ADJUSTABLE is set: the production server uses the real clock; moving the clock is for development tests only")
		}
		if c.LegalDocumentsFile == "" {
			p = append(p, "LEGAL_DOCUMENTS_FILE is not set: the production server needs the documents people agree to before reserving")
		}
		if !c.SecureCookies {
			p = append(p, "PUBLIC_BASE_URL is not https: session cookies must be Secure")
		}
		if len(c.AdminAllowCIDRs) == 0 {
			p = append(p, "ADMIN_ALLOW_CIDRS is not set: the admin listener needs the operator PCs and VPN it allows")
		}
		if len(c.TrustedProxies) == 0 {
			p = append(p, "TRUSTED_PROXIES is not set: behind the reverse proxy every request seems to come from the proxy, so the server must know its address (127.0.0.1 when it runs on this computer)")
		}
		if c.AdminSecretKey == "" {
			p = append(p, "ADMIN_SECRET_KEY is not set: the keys of the administrators' authenticator apps are stored encrypted (make one with: openssl rand -base64 32)")
		}
	}
	// A wrong key is refused in development too: without it the keys would be stored plain.
	if _, err := c.adminSealer(); err != nil {
		p = append(p, fmt.Sprintf("ADMIN_SECRET_KEY: %v (make one with: openssl rand -base64 32)", err))
	}
	for _, pre := range c.AdminAllowCIDRs {
		switch {
		case !pre.IsValid():
			p = append(p, fmt.Sprintf("ADMIN_ALLOW_CIDRS has an invalid prefix %q", pre))
		case pre.Bits() == 0 && c.Env == Production:
			p = append(p, fmt.Sprintf("ADMIN_ALLOW_CIDRS contains %s: that allows every address, list the operator PCs and VPN", pre))
		}
	}
	if len(p) > 0 {
		return &ConfigError{Problems: p}
	}
	return nil
}
