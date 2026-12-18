// Package wiring is 조립: it picks mock or real adapters by configuration and
// connects modules. Domain modules never import this package (architecture.md 5.3 R1).
//
// adapters.go picks mock or real per outside system (F37); config.go holds
// Check, which makes the production server refuse mock adapters, PG test keys
// and test-only switches (AD-CON005). Real adapters come in step 10.
package wiring

import (
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/netip"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"campusmobility/internal/adapter/clock"
	"campusmobility/internal/adapter/pg"
	"campusmobility/internal/adapter/schoolauth"
	"campusmobility/internal/adapter/vendor"
	"campusmobility/internal/domain/account"
	"campusmobility/internal/domain/billing"
	"campusmobility/internal/domain/discovery"
	"campusmobility/internal/domain/ops"
	"campusmobility/internal/domain/rental"
	"campusmobility/internal/entry/admin"
	"campusmobility/internal/entry/hooks"
	"campusmobility/internal/entry/jobs"
	"campusmobility/internal/entry/public"
	"campusmobility/internal/port"
	"campusmobility/internal/shared/audit"
	"campusmobility/internal/shared/feerule"
	"campusmobility/internal/shared/store"
)

// Config selects adapters and timing.
type Config struct {
	Env               Env           // development or production (config.go)
	Adapters          Adapters      // mock or real per outside system (adapters.go)
	PGSecretKey       string        // PG secret key for the real PG adapter (step 10); never in the repo
	PGHookSecret      []byte        // shared secret for PG notifications (PG_HOOK_SECRET)
	VendorHookSecret  []byte        // shared secret for manufacturer notifications
	VendorNotifyURL   string        // where the mock manufacturer posts notices
	VendorNotifyDelay time.Duration // mock manufacturer delay before notifying
	SignatureSkew     time.Duration // accepted timestamp difference for signatures
	Rental            rental.Config // Rental.Hours.Anytime is RESERVE_ANYTIME (development only)
	DueEvery          time.Duration
	SyncEvery         time.Duration
	CollectEvery      time.Duration // bike status from the manufacturer (F33): STATUS_COLLECT_INTERVAL, at least MinCollectEvery
	ReconcileEvery    time.Duration // PG transaction list against the ledger (F35)
	OutageCheckEvery  time.Duration // does the manufacturer and the PG answer (F43): OUTAGE_CHECK_INTERVAL, at least MinOutageCheckEvery
	Reconcile         billing.ReconcileConfig
	WebFiles          fs.FS          // embedded screen; nil serves no screen
	DemoPassword      string         // mock school login password for the demo accounts
	SessionTTL        time.Duration  // login session lifetime
	SecureCookies     bool           // set when served over https
	AllowDevHeader    bool           // tests only: trust the X-Dev-User header
	AdminAllowCIDRs   []netip.Prefix // operator PCs and VPN allowed on the admin listener; empty allows nobody
	TrustedProxies    []netip.Addr   // TRUSTED_PROXIES: the reverse proxy whose word about the client address counts (proxy.go)
	AdminFiles        fs.FS          // embedded admin screen; nil serves no screen
	CampusMap         []byte         // campus map description (web.CampusMap): its boundary tells which bikes stand outside; nil: no boundary
	Ops               ops.Config     // administrator login and session values
	AdminSecretKey    string         // ADMIN_SECRET_KEY, base64 of 32 bytes: encrypts the stored keys of the authenticator apps; empty: stored plain (production refuses it)
	HolidaysFile      string         // 공휴일 목록 (HOLIDAYS_FILE), read at start; empty: no holidays (tests)
	FeeRulesFile      string         // 요금 규칙 파일 (FEE_RULES_FILE); empty: no file is read and the stored versions stay
	FeeRulesEvery     time.Duration  // how often the fee rule file is read (2s: live within 10s, AD-M003)
	// LegalDocumentsFile is the 약관·개인정보 문서 people agree to before
	// reserving (LEGAL_DOCUMENTS_FILE), read at start; empty: no documents and
	// no consent needed (tests; production refuses it).
	LegalDocumentsFile string
	// DevClockAdjustable is DEV_CLOCK_ADJUSTABLE (development only): the app
	// clock becomes the given clock plus an offset that POST /dev/clock/advance
	// moves forward, so browser tests can show a 47-minute ride.
	DevClockAdjustable bool
}

// DefaultConfig returns the Stage 4 values with mock adapters.
func DefaultConfig() Config {
	return Config{
		Env:               Development,
		Adapters:          AllAdapters(Mock),
		VendorNotifyDelay: 300 * time.Millisecond,
		SignatureSkew:     5 * time.Minute,
		Rental:            rental.DefaultConfig(),
		DueEvery:          time.Second,
		SyncEvery:         time.Second,
		CollectEvery:      time.Minute,
		ReconcileEvery:    3 * time.Minute,
		OutageCheckEvery:  20 * time.Second,
		Reconcile:         billing.DefaultReconcileConfig(),
		SessionTTL:        12 * time.Hour,
		Ops:               ops.DefaultConfig(),
		FeeRulesEvery:     feerule.PollEvery,
	}
}

// App is the assembled application. Handler is the public listener and
// AdminHandler the admin listener; they are served on different ports and
// the admin paths exist only on AdminHandler (architecture.md 4장 조정 1).
type App struct {
	Handler      http.Handler
	AdminHandler http.Handler
	Jobs         *jobs.Runner
	Rentals      *rental.Service
	Discovery    *discovery.Service
	MockPG       *pg.Mock     // nil with the real PG
	MockVendor   *vendor.Mock // nil with the real manufacturer
	Audit        *audit.Recorder
	Ops          *ops.Service
	FeeRules     *feerule.Watcher // nil without a fee rule file; the server runs it next to Jobs
	Billing      *billing.Service
	Reconciler   *billing.Reconciler // run by Jobs every ReconcileEvery
	Health       *Health             // can it serve people (GET /healthz), would a restart help (the watchdog)
	Clock        port.Clock          // the clock every module uses
	DevClock     *clock.Adjustable   // nil unless DevClockAdjustable
}

// holidayNotice is how long before its end the holiday list is warned about.
const holidayNotice = 60 * 24 * time.Hour

// readHolidays reads the holiday file. Without a right one the server does
// not start: it would take reservations on holidays without anyone noticing.
func readHolidays(file string) (rental.Holidays, error) {
	raw, err := os.ReadFile(file)
	if err != nil {
		return rental.Holidays{}, &ConfigError{Problems: []string{fmt.Sprintf("HOLIDAYS_FILE: %v", err)}}
	}
	h, err := rental.ParseHolidays(raw)
	if err != nil {
		return rental.Holidays{}, &ConfigError{Problems: []string{fmt.Sprintf("HOLIDAYS_FILE %s: %v", file, err)}}
	}
	return h, nil
}

// readLegalDocuments reads the document file. Without a right one the server
// does not start: it would take reservations without the consent it must be
// able to prove. Drafts are for development only.
func readLegalDocuments(file string, env Env) ([]account.Document, error) {
	raw, err := os.ReadFile(file)
	if err != nil {
		return nil, &ConfigError{Problems: []string{fmt.Sprintf("LEGAL_DOCUMENTS_FILE: %v", err)}}
	}
	docs, err := account.ParseDocuments(raw)
	if err != nil {
		return nil, &ConfigError{Problems: []string{fmt.Sprintf("LEGAL_DOCUMENTS_FILE %s: %v", file, err)}}
	}
	if env != Production {
		return docs, nil
	}
	var p []string
	for _, d := range docs {
		if d.Draft {
			p = append(p, fmt.Sprintf("LEGAL_DOCUMENTS_FILE %s: %s version %q is a draft: the production server publishes only reviewed documents",
				file, d.Kind, d.Version))
		}
	}
	if len(p) > 0 {
		return nil, &ConfigError{Problems: p}
	}
	return docs, nil
}

// Build connects the modules.
func Build(ctx context.Context, pool *pgxpool.Pool, clk port.Clock, cfg Config, log *slog.Logger) (*App, error) {
	if err := cfg.Check(); err != nil {
		return nil, err
	}
	if cfg.HolidaysFile != "" {
		h, err := readHolidays(cfg.HolidaysFile)
		if err != nil {
			return nil, err
		}
		cfg.Rental.Hours.Holidays = h
	}
	var docs []account.Document
	if cfg.LegalDocumentsFile != "" {
		var err error
		if docs, err = readLegalDocuments(cfg.LegalDocumentsFile, cfg.Env); err != nil {
			return nil, err
		}
	}
	if cfg.CampusMap != nil {
		c, err := ops.ParseCampus(cfg.CampusMap)
		if err != nil {
			return nil, &ConfigError{Problems: []string{fmt.Sprintf("campus map (web/src/campus/campus-map.json): %v", err)}}
		}
		cfg.Ops.Campus = c
	}
	ext, err := newOutside(cfg, clk, log)
	if err != nil {
		return nil, err
	}
	elapsed := clk.Now // how long things take: never the adjustable clock, which jumps
	clk = ext.clock    // with DEV_CLOCK_ADJUSTABLE, the adjustable clock the mock adapters also use
	auth := ext.auth
	if h := cfg.Rental.Hours.Holidays; cfg.HolidaysFile != "" && h.EndsWithin(clk.Now(), holidayNotice) {
		log.Warn("the holiday list ends soon: add the next year's holidays, or reservations are taken on them",
			"file", cfg.HolidaysFile, "covers_until", h.CoversUntil)
	}

	accts := account.New(auth, pool, clk, cfg.SessionTTL)
	if len(docs) > 0 {
		if err := accts.Publish(ctx, docs); err != nil {
			return nil, &ConfigError{Problems: []string{fmt.Sprintf("LEGAL_DOCUMENTS_FILE %s: %v", cfg.LegalDocumentsFile, err)}}
		}
	}
	disc := discovery.New(pool, ext.device, clk)
	if err := disc.Sync(ctx); err != nil {
		return nil, err
	}
	feeRules := startFeeRules(ctx, pool, clk, cfg, log)
	bill := billing.New(pool, ext.payment, log)
	rent := rental.New(rental.Deps{
		Pool:      pool,
		Billing:   bill,
		Discovery: disc,
		Accounts:  accts, // 대여 → 계정: 예약 가능 여부 (동의, 미수금, 재예약 제한)
		Device:    ext.device,
		Clock:     clk,
		Log:       log,
	}, cfg.Rental)
	rec := audit.New(pool, clk)
	opsCfg := cfg.Ops
	opsCfg.MockAuthenticator = cfg.Adapters.AdminOTP == Mock // 개발 전용. 운영 설정은 Check 가 거부한다
	opsCfg.Log = log
	if opsCfg.Sealer, err = cfg.adminSealer(); err != nil {
		return nil, err // Check has refused it already
	}
	if opsCfg.Sealer == nil && !opsCfg.MockAuthenticator {
		log.Warn("ADMIN_SECRET_KEY is not set: the keys of the administrators' authenticator apps are stored unencrypted")
	}
	operations := ops.New(pool, clk, opsCfg).Connect(ops.Modules{
		Rentals: rent, Billing: bill, Accounts: accts, FeeRules: feeRules,
	})
	if err := operations.SealStoredKeys(ctx); err != nil {
		return nil, err
	}

	api := &public.Server{
		Rentals: rent, Discovery: disc, Accounts: accts, Billing: bill, Audit: rec, Log: log,
		AllowDevHeader: cfg.AllowDevHeader, SecureCookies: cfg.SecureCookies, SessionTTL: cfg.SessionTTL,
		MockDevice: cfg.Adapters.Vendor == Mock,
	}
	// The school login adapter applies the account module's login-attempt
	// limit through the public listener, which audits the refusals.
	if a, ok := auth.(interface {
		LimitAttempts(schoolauth.Attempts, *slog.Logger)
	}); ok {
		a.LimitAttempts(api.LoginAttempts(), log)
	}
	vendorHook := &hooks.Vendor{
		Secret:    cfg.VendorHookSecret,
		Tolerance: cfg.SignatureSkew,
		Now:       clk.Now,
		Rentals:   rent,
		Audit:     rec,
		Log:       log,
	}

	pgHook := &hooks.PG{
		Secret:    cfg.PGHookSecret,
		Tolerance: cfg.SignatureSkew,
		Now:       clk.Now,
		Rentals:   rent,
		Audit:     rec,
		Log:       log,
	}
	reconcileCfg := cfg.Reconcile
	if ext.mockPG != nil {
		reconcileCfg.PGSince = clk.Now() // the mock PG forgets its orders at a restart
	}
	reconciler := billing.NewReconciler(bill, clk, reconcileCfg)
	runner := &jobs.Runner{
		Rentals: rent, Discovery: disc, Payments: reconciler, Log: log, Now: elapsed,
		DueEvery: cfg.DueEvery, SyncEvery: cfg.SyncEvery, CollectEvery: cfg.CollectEvery, ReconcileEvery: cfg.ReconcileEvery,
		WatchEvery: cfg.OutageCheckEvery,
	}
	health := newHealth(pool, runner.Stuck, elapsed, log)
	api.Healthy = health.OK

	mux := http.NewServeMux()
	apiHandler := api.Handler()
	mux.Handle("/api/", apiHandler)
	mux.Handle("/auth/", apiHandler)
	mux.Handle("/healthz", apiHandler)
	mux.Handle("POST /hooks/vendor", vendorHook)
	mux.Handle("POST /hooks/pg", pgHook)
	// Mock-only stand-ins for the outside world: the school login page, the
	// rider's hand locking a bike, a battery change and a moved bike. Never
	// registered with real adapters. The address is kept for audit rows (login refusals).
	for pattern, h := range ext.devRoutes {
		mux.Handle(pattern, audit.RemoteAddrMiddleware(h))
	}
	// The admin paths exist only on the admin listener. Here they are a plain
	// 404, never the user screen's fallback page.
	mux.Handle("/admin/", http.NotFoundHandler())
	mux.Handle("/admin", http.NotFoundHandler())
	if cfg.WebFiles != nil {
		mux.Handle("/", public.StaticHandler(cfg.WebFiles))
	}

	adminAPI := &admin.Server{
		Ops: operations, Audit: rec, Log: log,
		Allow: cfg.AdminAllowCIDRs, SecureCookies: cfg.SecureCookies, Files: cfg.AdminFiles,
	}

	if err := rec.Record(ctx, audit.Entry{
		Actor: audit.ActorSystem, Action: audit.ActionServerStarted, Result: audit.ResultOK,
		Detail: "env=" + string(cfg.Env) + " " + cfg.Adapters.String(),
	}); err != nil {
		log.Error("audit record failed", "action", audit.ActionServerStarted, "err", err)
	}

	return &App{
		Handler:      clientAddrs(cfg.TrustedProxies, mux),
		AdminHandler: refuseUnnamedProxy(cfg.TrustedProxies, clientAddrs(cfg.TrustedProxies, adminAPI.Handler())),
		Jobs:         runner,
		Health:       health,
		Rentals:      rent,
		Discovery:    disc,
		MockPG:       ext.mockPG,
		MockVendor:   ext.mockVendor,
		Audit:        rec,
		Ops:          operations,
		FeeRules:     feeRules,
		Billing:      bill,
		Reconciler:   reconciler,
		Clock:        clk,
		DevClock:     ext.devClock,
	}, nil
}

// startFeeRules reads the fee rule file once before the app serves, so the
// first reservation already sees a change saved while the server was down.
// The file never stops the start: a missing or wrong file keeps the latest
// stored version (version 1 at least) and is recorded in fee_rule_errors.
func startFeeRules(ctx context.Context, pool *pgxpool.Pool, clk port.Clock, cfg Config, log *slog.Logger) *feerule.Watcher {
	if cfg.FeeRulesFile == "" {
		return nil
	}
	w := feerule.NewWatcher(pool, clk, log, cfg.FeeRulesFile, cfg.FeeRulesEvery)
	if _, err := w.Poll(ctx); err != nil {
		log.Error("fee rule file not read at start; it is read again in a moment", "file", cfg.FeeRulesFile, "err", err)
	}
	return w
}

// Demo administrator of a development server. Mock and development only:
// the production server refuses DEMO_PASSWORD, and real administrators are
// created one per person (AD-S001).
const (
	DevAdminID   = "admin"
	DevAdminName = "데모 관리자"
)

// SeedDevAdmin creates the demo administrator with the demo password when a
// development server has no administrator at all. With the real
// authenticator check the app is registered at its first login; with the
// mock (the development default) the password alone logs in. It does nothing in production or without a
// demo password, and reports whether it created the administrator.
func SeedDevAdmin(ctx context.Context, pool *pgxpool.Pool, clk port.Clock, cfg Config) (bool, error) {
	if cfg.Env != Development || cfg.DemoPassword == "" {
		return false, nil
	}
	return ops.New(pool, clk, cfg.Ops).SeedFirstAdmin(ctx, DevAdminID, DevAdminName, cfg.DemoPassword)
}

type devBike struct {
	id, name   string
	x, y, batt int
}

// devBikes are the development bikes. Positions are pixels on the campus map image.
var devBikes = []devBike{
	{"B001", "정문 1", 120, 420, 92},
	{"B002", "정문 2", 140, 430, 88},
	{"B003", "도서관 1", 330, 210, 75},
	{"B004", "도서관 2", 350, 220, 64},
	{"B005", "학생회관 1", 480, 330, 97},
	{"B006", "학생회관 2", 500, 345, 81},
	{"B007", "공학관 1", 640, 160, 55},
	{"B008", "공학관 2", 660, 175, 43},
	{"B009", "기숙사 1", 700, 470, 99},
	{"B010", "기숙사 2", 720, 485, 70},
}

// DevBikeStatuses returns the development bikes as the manufacturer reports them.
func DevBikeStatuses() []port.BikeStatus {
	out := make([]port.BikeStatus, 0, len(devBikes))
	for _, b := range devBikes {
		out = append(out, port.BikeStatus{BikeID: b.id, Locked: true, MapX: b.x, MapY: b.y, BatteryPercent: b.batt})
	}
	return out
}

// SeedDevBikes inserts the development bikes into an empty bikes table.
func SeedDevBikes(ctx context.Context, pool *pgxpool.Pool) error {
	q := store.New(pool)
	n, err := q.CountBikes(ctx)
	if err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	for _, b := range devBikes {
		if err := q.InsertBike(ctx, store.InsertBikeParams{
			ID: b.id, Name: b.name, MapX: int32(b.x), MapY: int32(b.y), BatteryPercent: int32(b.batt),
		}); err != nil {
			return err
		}
	}
	return nil
}
