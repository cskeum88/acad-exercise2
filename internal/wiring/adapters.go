package wiring

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"campusmobility/internal/adapter/clock"
	"campusmobility/internal/adapter/pg"
	"campusmobility/internal/adapter/schoolauth"
	"campusmobility/internal/adapter/vendor"
	"campusmobility/internal/port"
)

// Constructors of the real adapters. They are nil until step 10 adds them;
// Check refuses "real" for a system whose constructor is still nil. Adding a
// real adapter means assigning its constructor here and nothing else: the
// domain modules see only the ports (AD-M001).
var (
	realPayment func(Config, port.Clock, *slog.Logger) (port.Payment, error)
	realDevice  func(Config, port.Clock, *slog.Logger) (port.Device, error)
	realAuth    func(Config, port.Clock, *slog.Logger) (port.Auth, error)
)

// outside holds the chosen adapters for the three outside systems and the clock.
type outside struct {
	payment port.Payment
	device  port.Device
	auth    port.Auth
	clock   port.Clock // the given clock, or devClock wrapping it

	devClock *clock.Adjustable // nil unless DevClockAdjustable

	mockPG     *pg.Mock     // nil with the real PG
	mockVendor *vendor.Mock // nil with the real manufacturer

	// devRoutes are mock-only stand-ins for the outside world (the school
	// login page, the rider's hand locking a bike, a battery change, a moved
	// bike, a lock that does not open, a manufacturer or PG outage). Never set
	// with real adapters.
	devRoutes map[string]http.Handler
}

// newOutside builds the adapter Config.Adapters picks for each outside system.
// The clock is chosen first, so the mock adapters use the same clock as the modules.
func newOutside(cfg Config, clk port.Clock, log *slog.Logger) (*outside, error) {
	o := &outside{devRoutes: map[string]http.Handler{}}
	clk = o.chooseClock(cfg, clk)
	err := errors.Join(
		o.choosePayment(cfg, clk, log),
		o.chooseDevice(cfg, clk, log),
		o.chooseAuth(cfg, clk, log),
	)
	if err != nil {
		return nil, err
	}
	return o, nil
}

// chooseClock keeps the given clock, or with DEV_CLOCK_ADJUSTABLE (development
// only; Check refuses it in production) wraps it in a clock that the
// development routes move forward and back.
func (o *outside) chooseClock(cfg Config, clk port.Clock) port.Clock {
	o.clock = clk
	if cfg.DevClockAdjustable {
		o.devClock = clock.NewAdjustable(clk)
		o.clock = o.devClock
		o.devRoutes[clock.AdvancePath] = o.devClock.AdvanceHandler()
		o.devRoutes[clock.ResetPath] = o.devClock.ResetHandler()
	}
	return o.clock
}

func (o *outside) choosePayment(cfg Config, clk port.Clock, log *slog.Logger) error {
	switch {
	case cfg.Adapters.PG == Mock:
		o.mockPG = pg.NewMock(clk)
		o.payment = o.mockPG
		o.devRoutes["POST /dev/pg/outage"] = o.mockPG.OutageHandler()
		return nil
	case cfg.Adapters.PG == Real && realPayment != nil:
		var err error
		o.payment, err = realPayment(cfg, clk, log)
		return err
	}
	return noAdapter("PG", cfg.Adapters.PG)
}

func (o *outside) chooseDevice(cfg Config, clk port.Clock, log *slog.Logger) error {
	switch {
	case cfg.Adapters.Vendor == Mock:
		o.mockVendor = vendor.NewMock(vendor.MockConfig{
			Secret:      cfg.VendorHookSecret,
			NotifyURL:   cfg.VendorNotifyURL,
			NotifyDelay: cfg.VendorNotifyDelay,
			Clock:       clk,
			Log:         log,
		}, DevBikeStatuses())
		o.device = o.mockVendor
		o.devRoutes["POST /dev/vendor/bikes/{id}/lock"] = o.mockVendor.LockHandler()
		o.devRoutes["POST /dev/vendor/bikes/{id}/battery"] = o.mockVendor.BatteryHandler()
		o.devRoutes["POST /dev/vendor/bikes/{id}/position"] = o.mockVendor.PositionHandler()
		o.devRoutes["POST /dev/vendor/bikes/{id}/jam"] = o.mockVendor.JamHandler()
		o.devRoutes["POST /dev/vendor/outage"] = o.mockVendor.OutageHandler()
		return nil
	case cfg.Adapters.Vendor == Real && realDevice != nil:
		var err error
		o.device, err = realDevice(cfg, clk, log)
		return err
	}
	return noAdapter("manufacturer", cfg.Adapters.Vendor)
}

func (o *outside) chooseAuth(cfg Config, clk port.Clock, log *slog.Logger) error {
	switch {
	case cfg.Adapters.SchoolAuth == Mock:
		if cfg.DemoPassword == "" {
			return errors.New("mock school login needs a demo password (DEMO_PASSWORD)")
		}
		m := schoolauth.NewMock(schoolauth.DemoUsers(), cfg.DemoPassword, clk)
		o.auth = m
		o.devRoutes[schoolauth.LoginPath] = m.LoginPage()
		return nil
	case cfg.Adapters.SchoolAuth == Real && realAuth != nil:
		var err error
		o.auth, err = realAuth(cfg, clk, log)
		return err
	}
	return noAdapter("school login", cfg.Adapters.SchoolAuth)
}

func noAdapter(system string, k AdapterKind) error {
	return fmt.Errorf("no %q adapter for the %s (real adapters come in step 10)", k, system)
}
