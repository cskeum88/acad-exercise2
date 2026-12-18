package jobs_test

// 9-1단계 프로세스 감시 (AD-A001): 주기 작업이 멈췄는지. 길어도 정상인 작업은 멈춘 것으로 보지 않는다.

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"campusmobility/internal/entry/jobs"
	"campusmobility/internal/testkit"
)

const tick = 5 * time.Millisecond

// runner has every job come round every 5 ms, on a clock the test moves.
func runner(clk *testkit.Clock, rent *rentals, disc *discovery, pay *payments) *jobs.Runner {
	return &jobs.Runner{
		Rentals: rent, Discovery: disc, Payments: pay, Log: slog.New(slog.DiscardHandler), Now: clk.Now,
		DueEvery: tick, SyncEvery: tick, CollectEvery: tick, ReconcileEvery: tick, WatchEvery: tick,
	}
}

// Each job may take as long as its longest normal round: seconds for the one
// that asks only our own database, minutes for the ones that wait for the
// manufacturer or the PG. One moment longer and it is named.
func TestStuckNamesTheJobThatHangs(t *testing.T) {
	hang := func(ctx context.Context) { <-ctx.Done() }
	for _, c := range []struct {
		job   string
		limit time.Duration
		set   func(*rentals, *discovery, *payments)
	}{
		{"bike list match", 15 * time.Second, func(_ *rentals, d *discovery, _ *payments) {
			d.sync = func(ctx context.Context) error { hang(ctx); return nil }
		}},
		{"due checks", 5 * time.Minute, func(r *rentals, _ *discovery, _ *payments) {
			r.check = func(ctx context.Context, _ int32) { hang(ctx) }
		}},
		{"connection check", 5 * time.Minute, func(r *rentals, _ *discovery, _ *payments) {
			r.ping = func(ctx context.Context, _ int32) { hang(ctx) }
		}},
		{"bike status collection", 5 * time.Minute, func(_ *rentals, d *discovery, _ *payments) {
			d.collect = func(ctx context.Context, _ int32) error { hang(ctx); return nil }
		}},
		{"payment reconciliation", 30 * time.Minute, func(_ *rentals, _ *discovery, p *payments) {
			p.reconcile = func(ctx context.Context, _ int32) error { hang(ctx); return nil }
		}},
	} {
		t.Run(c.job, func(t *testing.T) {
			clk, rent, disc, pay := testkit.NewClock(), &rentals{}, &discovery{}, &payments{}
			c.set(rent, disc, pay)
			r := runner(clk, rent, disc, pay)
			stop := start(t, r)
			defer stop()
			waitFor(t, "every job to begin", func() bool {
				return disc.syncs.Load() > 0 && rent.due.Load() > 0 && rent.pings.Load() > 0 && disc.collects.Load() > 0 && pay.runs.Load() > 0
			})

			clk.Advance(tick + c.limit)
			waitFor(t, "a long round within the limit not to count", func() bool { return r.Stuck() == "" })
			clk.Advance(time.Nanosecond)
			if got := r.Stuck(); !strings.Contains(got, `"`+c.job+`"`) {
				t.Fatalf("one moment over the limit: %q, want the %s named", got, c.job)
			}
		})
	}
}

// A database, a manufacturer and a PG that refuse every call make every round
// fail. The jobs still come round: nothing is stuck.
func TestStuckIsNotAFailedRound(t *testing.T) {
	down := errors.New("down")
	clk, rent := testkit.NewClock(), &rentals{} // its RecordAlerts and SettleMismatches fail
	disc := &discovery{
		sync:    func(context.Context) error { return down },
		collect: func(context.Context, int32) error { return down },
	}
	pay := &payments{reconcile: func(context.Context, int32) error { return down }}
	r := runner(clk, rent, disc, pay)
	defer start(t, r)()
	for range 3 {
		clk.Advance(time.Hour)
		waitFor(t, "every job to come round", func() bool { return r.Stuck() == "" })
	}
}

// A job that comes back after a long time is not stuck any more.
func TestStuckEndsWhenTheJobComesBack(t *testing.T) {
	release := make(chan struct{})
	clk, disc := testkit.NewClock(), &discovery{sync: func(ctx context.Context) error {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return nil
	}}
	r := runner(clk, &rentals{}, disc, &payments{})
	defer start(t, r)()
	waitFor(t, "the list match to begin", func() bool { return disc.syncs.Load() > 0 })
	clk.Advance(time.Minute)
	if r.Stuck() == "" {
		t.Fatal("a list match that takes a minute is not reported")
	}
	close(release)
	waitFor(t, "the list match to come round", func() bool { return r.Stuck() == "" })
}

// The jobs are not running before Run starts, while its first step hangs and
// after it returned.
func TestStuckWithoutRunningJobs(t *testing.T) {
	clk, resumed := testkit.NewClock(), make(chan struct{})
	rent := &rentals{resume: func(ctx context.Context) { close(resumed); <-ctx.Done() }}
	r := runner(clk, rent, &discovery{}, &payments{})
	if r.Stuck() == "" {
		t.Error("jobs that have not started are not reported")
	}

	stop := start(t, r)
	<-resumed
	if got := r.Stuck(); got != "" {
		t.Errorf("right after the start: %q", got)
	}
	clk.Advance(time.Minute)
	if r.Stuck() == "" {
		t.Error("a start that hangs for a minute is not reported")
	}
	stop()

	r = runner(clk, &rentals{}, &discovery{}, &payments{})
	start(t, r)()
	clk.Advance(time.Minute)
	if r.Stuck() == "" {
		t.Error("jobs that ended a minute ago are not reported")
	}
}
