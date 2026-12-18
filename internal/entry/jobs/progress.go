package jobs

import (
	"fmt"
	"sync"
	"time"
)

// The periodic jobs, as Stuck names them in the log.
const (
	jobSync      = "bike list match"
	jobDue       = "due checks"
	jobWatch     = "connection check"
	jobCollect   = "bike status collection"
	jobReconcile = "payment reconciliation"
)

// How long one round may take before its job counts as stuck. A restart
// repeats whatever made a round long, so each limit is above the longest
// round that is still normal.
const (
	// The list match is one small query on our own database, done in
	// milliseconds. It shows within seconds that the jobs are alive.
	ownLimit = 15 * time.Second
	// The others wait for the manufacturer or the PG, each call with its own
	// time limit. The longest is a round of due checks after a restart during
	// an outage: 100 rentals, 20 at a time, 36 seconds each for a refund of
	// two cards = 3 minutes.
	outsideLimit = 5 * time.Minute
	// The reconciliation asks about the orders in doubt one after another, up
	// to 28 seconds each, and has no fixed number of them: 60 fit.
	reconcileLimit = 30 * time.Minute
)

// progress remembers when each job last came round.
type progress struct {
	mu   sync.Mutex
	last map[string]time.Time // nil: Run has not started
}

// started notes that every job begins now.
func (r *Runner) started() {
	now := r.Now()
	r.progress.mu.Lock()
	defer r.progress.mu.Unlock()
	r.progress.last = map[string]time.Time{jobSync: now, jobDue: now, jobWatch: now, jobCollect: now, jobReconcile: now}
}

// noted returns the round so that its end is noted. A round that failed has
// come round too: a database or a PG that refuses is not a stuck job.
func (r *Runner) noted(job string, round func()) func() {
	return func() {
		round()
		now := r.Now()
		r.progress.mu.Lock()
		defer r.progress.mu.Unlock()
		r.progress.last[job] = now
	}
}

// Stuck names the first job that has not come round within its interval and
// the limit of one round, or returns "" while all jobs run.
func (r *Runner) Stuck() string {
	now := r.Now()
	r.progress.mu.Lock()
	defer r.progress.mu.Unlock()
	if r.progress.last == nil {
		return "the periodic jobs have not started"
	}
	for _, j := range []struct {
		name         string
		every, limit time.Duration
	}{
		{jobSync, r.SyncEvery, ownLimit},
		{jobDue, r.DueEvery, outsideLimit},
		{jobWatch, r.WatchEvery, outsideLimit},
		{jobCollect, r.CollectEvery, outsideLimit},
		{jobReconcile, r.ReconcileEvery, reconcileLimit},
	} {
		if since := now.Sub(r.progress.last[j.name]); since > j.every+j.limit {
			return fmt.Sprintf("periodic job %q has not come round for %s", j.name, since.Round(time.Second))
		}
	}
	return ""
}
