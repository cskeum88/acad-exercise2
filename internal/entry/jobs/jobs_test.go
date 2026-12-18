package jobs_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"campusmobility/internal/entry/jobs"
)

type rentals struct {
	due, resumed, settled, pings, records atomic.Int32

	check func(ctx context.Context, n int32) // decides each CheckDue; nil: answers at once
	ping  func(ctx context.Context, n int32) // decides each CheckConnections; nil: answers at once

	resume func(ctx context.Context) // decides ResumeAfterRestart; nil: answers at once
}

func (r *rentals) CheckDue(ctx context.Context) error {
	if n := r.due.Add(1); r.check != nil {
		r.check(ctx, n)
	}
	return nil
}
func (r *rentals) CheckConnections(ctx context.Context) {
	if n := r.pings.Add(1); r.ping != nil {
		r.ping(ctx, n)
	}
}
func (r *rentals) ResumeAfterRestart(ctx context.Context) error {
	if r.resumed.Add(1); r.resume != nil {
		r.resume(ctx)
	}
	return nil
}
func (r *rentals) RecordAlerts(context.Context) error     { r.records.Add(1); return errRecord }
func (r *rentals) SettleMismatches(context.Context) error { r.settled.Add(1); return errSettle }

// errSettle is what settling the mismatches answers: it must not stop the loop.
var errSettle = errors.New("pg down while settling")

// errRecord is what recording the abnormal situations answers: logged, and tried again.
var errRecord = errors.New("database busy while recording")

// payments counts calls; reconcile decides each Reconcile answer.
type payments struct {
	runs      atomic.Int32
	reconcile func(ctx context.Context, n int32) error
}

func (p *payments) Reconcile(ctx context.Context) error {
	n := p.runs.Add(1)
	if p.reconcile == nil {
		return nil
	}
	return p.reconcile(ctx, n)
}

// discovery counts calls; collect decides each CollectStatus answer.
type discovery struct {
	syncs, collects atomic.Int32
	collect         func(ctx context.Context, n int32) error
	sync            func(ctx context.Context) error // decides each Sync; nil: answers at once
}

func (d *discovery) Sync(ctx context.Context) error {
	if d.syncs.Add(1); d.sync != nil {
		return d.sync(ctx)
	}
	return nil
}
func (d *discovery) CollectStatus(ctx context.Context) error {
	n := d.collects.Add(1)
	if d.collect == nil {
		return nil
	}
	return d.collect(ctx, n)
}

// logBuffer is a log destination safe for the runner's goroutines.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

func start(t *testing.T, r *jobs.Runner) (stop func()) {
	t.Helper()
	if r.Now == nil {
		r.Now = time.Now
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		r.Run(ctx)
		close(done)
	}()
	return func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("Run did not return after the context ended")
		}
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("not within 5s: %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// The status is collected once at the start and then every CollectEvery,
// next to the due checks and the list match.
func TestRunCollectsBikeStatusAtStartAndEveryInterval(t *testing.T) {
	rent, disc := &rentals{}, &discovery{}
	stop := start(t, &jobs.Runner{
		Rentals: rent, Discovery: disc, Log: slog.New(slog.NewTextHandler(&logBuffer{}, nil)),
		DueEvery: 5 * time.Millisecond, SyncEvery: 5 * time.Millisecond, CollectEvery: 5 * time.Millisecond,
		Payments: &payments{}, ReconcileEvery: time.Hour, WatchEvery: time.Hour,
	})
	waitFor(t, "three collections, due checks and list matches", func() bool {
		return disc.collects.Load() >= 3 && rent.due.Load() >= 1 && disc.syncs.Load() >= 1
	})
	stop()
	if rent.resumed.Load() != 1 {
		t.Fatalf("resume after restart ran %d times, want once", rent.resumed.Load())
	}
	after := disc.collects.Load()
	time.Sleep(30 * time.Millisecond)
	if disc.collects.Load() != after {
		t.Fatal("collection went on after Run returned")
	}
}

func TestRunCollectsAtOnceWithoutWaitingForTheFirstTick(t *testing.T) {
	disc := &discovery{}
	stop := start(t, &jobs.Runner{
		Rentals: &rentals{}, Discovery: disc, Log: slog.New(slog.NewTextHandler(&logBuffer{}, nil)),
		DueEvery: time.Hour, SyncEvery: time.Hour, CollectEvery: time.Hour,
		Payments: &payments{}, ReconcileEvery: time.Hour, WatchEvery: time.Hour,
	})
	defer stop()
	waitFor(t, "the first collection", func() bool { return disc.collects.Load() == 1 })
}

// A failed collection is logged and tried again at the next tick; it does
// not hold up the list match (the manufacturer is called in its own loop).
func TestRunLogsAFailedCollectionAndTriesAgain(t *testing.T) {
	logs := &logBuffer{}
	release := make(chan struct{})
	disc := &discovery{collect: func(ctx context.Context, n int32) error {
		if n == 1 {
			select { // the first call hangs like a slow manufacturer
			case <-release:
			case <-ctx.Done():
			}
		}
		return errors.New("manufacturer down")
	}}
	stop := start(t, &jobs.Runner{
		Rentals: &rentals{}, Discovery: disc, Log: slog.New(slog.NewTextHandler(logs, nil)),
		DueEvery: time.Hour, SyncEvery: 5 * time.Millisecond, CollectEvery: 5 * time.Millisecond,
		Payments: &payments{}, ReconcileEvery: time.Hour, WatchEvery: time.Hour,
	})
	defer stop()
	waitFor(t, "list matches while the manufacturer hangs", func() bool { return disc.syncs.Load() >= 3 })
	close(release)
	waitFor(t, "collections after the failures", func() bool { return disc.collects.Load() >= 3 })
	if got := logs.String(); !strings.Contains(got, "collect bike status") || !strings.Contains(got, "manufacturer down") {
		t.Fatalf("log = %q, want the failure", got)
	}
}

// A collection cut short because the server stops is not a failure to report.
func TestRunDoesNotLogACollectionCutShortByShutdown(t *testing.T) {
	logs := &logBuffer{}
	started := make(chan struct{})
	disc := &discovery{collect: func(ctx context.Context, _ int32) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}}
	stop := start(t, &jobs.Runner{
		Rentals: &rentals{}, Discovery: disc, Log: slog.New(slog.NewTextHandler(logs, nil)),
		DueEvery: time.Hour, SyncEvery: time.Hour, CollectEvery: time.Hour,
		Payments: &payments{}, ReconcileEvery: time.Hour, WatchEvery: time.Hour,
	})
	<-started
	stop()
	if got := logs.String(); strings.Contains(got, "collect bike status") {
		t.Fatalf("log = %q, want no failure for a shutdown", got)
	}
}

// The reconciliation waits one interval, then runs every ReconcileEvery. A
// failure is logged and tried again, and a PG that hangs holds up neither
// the due checks nor the list match.
func TestRunReconcilesInItsOwnLoop(t *testing.T) {
	logs := &logBuffer{}
	release := make(chan struct{})
	rent, disc := &rentals{}, &discovery{}
	pay := &payments{reconcile: func(ctx context.Context, n int32) error {
		if n == 1 {
			select { // the first run hangs like a slow PG
			case <-release:
			case <-ctx.Done():
			}
		}
		return errors.New("pg down")
	}}
	stop := start(t, &jobs.Runner{
		Rentals: rent, Discovery: disc, Payments: pay, Log: slog.New(slog.NewTextHandler(logs, nil)),
		DueEvery: 5 * time.Millisecond, SyncEvery: 5 * time.Millisecond, CollectEvery: time.Hour, ReconcileEvery: 20 * time.Millisecond, WatchEvery: time.Hour,
	})
	defer stop()
	waitFor(t, "the first run", func() bool { return pay.runs.Load() == 1 })
	due, syncs := rent.due.Load(), disc.syncs.Load()
	waitFor(t, "due checks and list matches while the PG hangs", func() bool {
		return rent.due.Load() >= due+3 && disc.syncs.Load() >= syncs+3
	})
	if n := pay.runs.Load(); n != 1 {
		t.Fatalf("%d runs at once, want one at a time", n)
	}
	close(release)
	waitFor(t, "runs after the failures", func() bool { return pay.runs.Load() >= 3 })
	if got := logs.String(); !strings.Contains(got, "reconcile payments") || !strings.Contains(got, "pg down") {
		t.Fatalf("log = %q, want the failure", got)
	}
	// What the reconciliation found is settled after every run, failed ones too.
	waitFor(t, "settling after the runs", func() bool { return rent.settled.Load() >= 3 })
	if got := logs.String(); !strings.Contains(got, "settle payment mismatches") || !strings.Contains(got, errSettle.Error()) {
		t.Fatalf("log = %q, want the settling failure", got)
	}
}

// Nothing is reconciled at the start: the due checks go first after a restart.
func TestRunDoesNotReconcileAtTheStart(t *testing.T) {
	rent, pay := &rentals{}, &payments{}
	stop := start(t, &jobs.Runner{
		Rentals: rent, Discovery: &discovery{}, Payments: pay, Log: slog.New(slog.NewTextHandler(&logBuffer{}, nil)),
		DueEvery: 5 * time.Millisecond, SyncEvery: time.Hour, CollectEvery: time.Hour, ReconcileEvery: time.Hour, WatchEvery: time.Hour,
	})
	waitFor(t, "due checks", func() bool { return rent.due.Load() >= 3 })
	stop()
	if n := pay.runs.Load(); n != 0 {
		t.Fatalf("reconciled %d times before the first interval", n)
	}
	if n := rent.settled.Load(); n != 0 {
		t.Fatalf("settled %d times before the first reconciliation", n)
	}
}

// The manufacturer and the PG are asked at the start and then every
// WatchEvery, and the abnormal situations are recorded after each time. A
// failed record is logged and tried again.
func TestRunWatchesAtStartAndEveryInterval(t *testing.T) {
	logs, rent := &logBuffer{}, &rentals{}
	runner := func(every time.Duration) *jobs.Runner {
		return &jobs.Runner{
			Rentals: rent, Discovery: &discovery{}, Payments: &payments{}, Log: slog.New(slog.NewTextHandler(logs, nil)),
			DueEvery: time.Hour, SyncEvery: time.Hour, CollectEvery: time.Hour, ReconcileEvery: time.Hour, WatchEvery: every,
		}
	}
	stop := start(t, runner(time.Hour))
	waitFor(t, "the first check, without waiting for the interval", func() bool { return rent.records.Load() == 1 })
	stop()
	if n := rent.pings.Load(); n != 1 {
		t.Fatalf("asked %d times before the first interval, want once", n)
	}
	if got := logs.String(); !strings.Contains(got, "record abnormal situations") || !strings.Contains(got, errRecord.Error()) {
		t.Fatalf("log = %q, want the failure", got)
	}
	stop = start(t, runner(5*time.Millisecond))
	waitFor(t, "more checks", func() bool { return rent.pings.Load() >= 4 && rent.records.Load() >= 4 })
	stop()
}

// A manufacturer that takes a call and never answers holds up one loop only:
// the due checks, the list match and the connection check go on next to it.
func TestRunLoopsDoNotWaitForEachOther(t *testing.T) {
	hang := func(ctx context.Context, _ int32) { <-ctx.Done() }
	run := func(rent *rentals) (*discovery, func()) {
		disc := &discovery{}
		return disc, start(t, &jobs.Runner{
			Rentals: rent, Discovery: disc, Payments: &payments{}, Log: slog.New(slog.NewTextHandler(&logBuffer{}, nil)),
			DueEvery: 5 * time.Millisecond, SyncEvery: 5 * time.Millisecond, CollectEvery: 5 * time.Millisecond,
			ReconcileEvery: 5 * time.Millisecond, WatchEvery: 5 * time.Millisecond,
		})
	}
	rent := &rentals{check: hang}
	disc, stop := run(rent)
	waitFor(t, "the other loops while the due checks hang", func() bool {
		return rent.due.Load() == 1 && disc.syncs.Load() >= 3 && disc.collects.Load() >= 3 && rent.pings.Load() >= 3 && rent.settled.Load() >= 3
	})
	stop()
	rent = &rentals{ping: hang}
	disc, stop = run(rent)
	waitFor(t, "the other loops while the connection check hangs", func() bool {
		return rent.pings.Load() == 1 && rent.due.Load() >= 3 && disc.syncs.Load() >= 3
	})
	stop()
}
