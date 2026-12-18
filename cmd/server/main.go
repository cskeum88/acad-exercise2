// Command server runs the whole application as one executable: user API,
// notification boundary, periodic jobs and the embedded screen (ADR-011), and
// on a second port the admin listener (architecture.md 4장 조정 1).
package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"campusmobility/db"
	"campusmobility/internal/adapter/clock"
	"campusmobility/internal/shared/store"
	"campusmobility/internal/wiring"
	"campusmobility/web"
)

func main() {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	if args := os.Args[1:]; len(args) > 0 { // `admin ...` (admin.go); without a command this is the server
		code := command(ctx, args, os.Getenv, systemConsole())
		stop()
		os.Exit(code)
	}
	err := run(ctx, log, os.Getenv)
	stop()
	if err != nil {
		log.Error("server stopped", "err", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, log *slog.Logger, getenv func(string) string) error {
	// Settings are checked before anything else, so a production server with
	// mock adapters or test keys stops here even when no database is reachable.
	s, err := loadSettings(getenv)
	if err != nil {
		return err
	}
	sd, err := readSystemd(getenv)
	if err != nil {
		return err
	}
	clk := clock.System{}

	pool, err := pgxpool.New(ctx, s.dbURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := pool.Ping(ctx); err != nil {
		return errors.Join(errors.New("database not reachable (make db-up)"), err)
	}
	// Refuses to start when an applied migration file was edited.
	if err := store.Migrate(ctx, pool, db.Migrations, clk.Now()); err != nil {
		return err
	}
	if s.seedDevBikes {
		if err := wiring.SeedDevBikes(ctx, pool); err != nil {
			return err
		}
	}

	cfg := s.cfg
	// Development only (it checks): the demo administrator with DEMO_PASSWORD.
	if created, err := wiring.SeedDevAdmin(ctx, pool, clk, cfg); err != nil {
		return err
	} else if created {
		how := "register the authenticator app at its first login"
		if cfg.Adapters.AdminOTP == wiring.Mock {
			how = "mock authenticator app: the password alone logs in"
		}
		log.Info("demo administrator created; "+how, "admin", wiring.DevAdminID)
	}
	cfg.WebFiles = web.Files()
	cfg.AdminFiles = web.AdminFiles()
	cfg.CampusMap = web.CampusMap()
	app, err := wiring.Build(ctx, pool, clk, cfg, log)
	if err != nil {
		return err
	}

	// Both ports are taken before anything is served, so a busy port stops
	// the start instead of leaving half a server.
	publicLn, err := net.Listen("tcp", s.addr)
	if err != nil {
		return err
	}
	adminLn, err := net.Listen("tcp", s.adminAddr)
	if err != nil {
		_ = publicLn.Close()
		return err
	}
	adminHandler, selfCheckSecret := app.AdminHandler, ""
	if sd.watchdog > 0 {
		selfCheckSecret = newSelfCheckSecret()
		adminHandler = answerSelfCheck(selfCheckSecret, adminHandler)
	}
	servers := []*http.Server{newHTTPServer(app.Handler), newHTTPServer(adminHandler)}
	errCh := make(chan error, len(servers))
	for i, ln := range []net.Listener{publicLn, adminLn} {
		go func() { errCh <- servers[i].Serve(ln) }()
	}
	go app.Jobs.Run(ctx)
	if app.FeeRules != nil {
		go app.FeeRules.Run(ctx) // 요금 규칙 파일: 2초마다 읽어 검사를 통과한 규칙만 반영
	}
	log.Info("server started", "version", version, "addr", "http://"+s.addr, "admin", "http://"+s.adminAddr, "env", cfg.Env,
		"pg", cfg.Adapters.PG, "vendor", cfg.Adapters.Vendor, "schoolauth", cfg.Adapters.SchoolAuth, "adminotp", cfg.Adapters.AdminOTP)
	if app.DevClock != nil {
		log.Warn("development clock (DEV_CLOCK_ADJUSTABLE): POST /dev/clock/advance moves it forward, POST /dev/clock/reset back")
	}
	watchCtx, stopWatchdog := context.WithCancel(ctx)
	defer stopWatchdog()
	if err := sd.notify("READY=1"); err != nil {
		log.Error("systemd does not know that the server started", "err", err)
	}
	if sd.watchdog > 0 {
		go newWatchdog(sd, publicLn.Addr(), adminLn.Addr(), selfCheckSecret, app.Health.Hung, log).run(watchCtx)
	}

	// One listener failing stops both.
	var serveErr error
	select {
	case serveErr = <-errCh:
	case <-ctx.Done():
	}
	stopWatchdog()
	if err := sd.notify("STOPPING=1"); err != nil {
		log.Error("systemd does not know that the server is stopping", "err", err)
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var shutdownErrs []error
	for _, srv := range servers {
		shutdownErrs = append(shutdownErrs, srv.Shutdown(shutdownCtx))
	}
	if app.MockVendor != nil {
		app.MockVendor.Wait()
	}
	return errors.Join(serveErr, errors.Join(shutdownErrs...))
}

// newHTTPServer has the same timeouts for both listeners.
func newHTTPServer(h http.Handler) *http.Server {
	return &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
}
