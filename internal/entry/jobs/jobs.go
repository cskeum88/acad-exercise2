// Package jobs is 주기 작업. In the Walking Skeleton it only re-checks waiting
// rentals and keeps the shared bike list in step with the DB. Step 5 adds the
// bike status collection from the manufacturer (F33), step 4 the payment
// reconciliation with the PG (F35), step 8-2 the check that both answer and
// the record of abnormal situations (F39, F43).
package jobs

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// Rentals is what the job needs from the rental module.
type Rentals interface {
	CheckDue(ctx context.Context) error
	ResumeAfterRestart(ctx context.Context) error
	SettleMismatches(ctx context.Context) error
	CheckConnections(ctx context.Context)
	RecordAlerts(ctx context.Context) error
}

// Discovery is what the job needs from the discovery module.
type Discovery interface {
	Sync(ctx context.Context) error
	CollectStatus(ctx context.Context) error
}

// Payments is what the job needs from the billing module.
type Payments interface {
	Reconcile(ctx context.Context) error
}

// Runner runs the periodic tasks until the context ends.
type Runner struct {
	Rentals        Rentals
	Discovery      Discovery
	Payments       Payments
	DueEvery       time.Duration // how often to look for due checks (1s)
	SyncEvery      time.Duration // list match with DB (1s)
	CollectEvery   time.Duration // bike status from the manufacturer (1m, STATUS_COLLECT_INTERVAL)
	ReconcileEvery time.Duration // PG transaction list against the ledger (3m)
	WatchEvery     time.Duration // do the manufacturer and the PG answer, abnormal situations (20s, OUTAGE_CHECK_INTERVAL)
	Log            *slog.Logger
	Now            func() time.Time // how long a round takes (progress.go): the real clock, not the development clock that jumps

	progress progress
}

// Run blocks until ctx is cancelled.
func (r *Runner) Run(ctx context.Context) {
	r.started()
	if err := r.Rentals.ResumeAfterRestart(ctx); err != nil {
		r.Log.Error("resume after restart", "err", err)
	}
	// All but the list match call the manufacturer or the PG, so each runs in
	// its own loop: a slow answer in one must not hold up the others.
	var wg sync.WaitGroup
	defer wg.Wait()
	wg.Go(func() { r.collect(ctx) })
	wg.Go(func() { r.reconcile(ctx) })
	wg.Go(func() { r.watch(ctx) })
	wg.Go(func() {
		every(ctx, r.DueEvery, r.noted(jobDue, func() {
			if err := r.Rentals.CheckDue(ctx); err != nil {
				r.Log.Error("check due", "err", err)
			}
		}))
	})
	every(ctx, r.SyncEvery, r.noted(jobSync, func() {
		if err := r.Discovery.Sync(ctx); err != nil {
			r.Log.Error("sync bike list", "err", err)
		}
	}))
}

// every calls f once per interval until ctx ends. The first call waits one interval.
func every(ctx context.Context, interval time.Duration, f func()) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			f()
		}
	}
}

// watch checks at once and then every WatchEvery whether the manufacturer and
// the PG answer, and records the abnormal situations that hold then (대여 모듈).
func (r *Runner) watch(ctx context.Context) {
	check := r.noted(jobWatch, func() {
		r.Rentals.CheckConnections(ctx)
		if err := r.Rentals.RecordAlerts(ctx); err != nil && ctx.Err() == nil {
			r.Log.Error("record abnormal situations", "err", err)
		}
	})
	check()
	every(ctx, r.WatchEvery, check)
}

// collect asks the manufacturer for every bike's status at once and then
// every CollectEvery. A failure keeps the previous status (the discovery
// module writes nothing) and the next tick tries again.
func (r *Runner) collect(ctx context.Context) {
	collect := r.noted(jobCollect, func() {
		if err := r.Discovery.CollectStatus(ctx); err != nil && ctx.Err() == nil {
			r.Log.Warn("collect bike status", "err", err)
		}
	})
	collect()
	every(ctx, r.CollectEvery, collect)
}

// reconcile compares the PG transaction list with the ledger every
// ReconcileEvery. The first run waits one interval: after a restart the due
// checks first finish the payments whose answer was lost while the server was
// down. A failed run flags nothing it could not see, and the next run covers
// the same time again (the billing module remembers how far it got). After
// each run the rental module settles what was found: a card approved after its
// reservation ended is refunded (step 8, F40).
func (r *Runner) reconcile(ctx context.Context) {
	every(ctx, r.ReconcileEvery, r.noted(jobReconcile, func() {
		if err := r.Payments.Reconcile(ctx); err != nil && ctx.Err() == nil {
			r.Log.Error("reconcile payments", "err", err)
		}
		if err := r.Rentals.SettleMismatches(ctx); err != nil && ctx.Err() == nil {
			r.Log.Error("settle payment mismatches", "err", err)
		}
	}))
}
