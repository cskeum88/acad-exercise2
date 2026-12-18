package wiring

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	// dbAnswerLimit is how long the database may take to answer a check.
	dbAnswerLimit = 2 * time.Second
	// healthReuse is how long one answer of OK serves everybody who asks.
	healthReuse = time.Second
)

// Health answers two different questions about the running server (AD-A001).
//
//   - OK: can it serve people now? The outside monitoring service asks this
//     through GET /healthz and tells the operator.
//   - Hung: would a restart help? The watchdog asks this before it tells
//     systemd that the server is fine.
//
// A database that is down is the difference: nobody can be served, but a
// restart does not repair it. The check reads the database and the periodic
// jobs, so it lives here and is handed to the listeners (architecture.md 5.3 R2).
type Health struct {
	stuck func() string               // why the periodic jobs do not run; "": they do (jobs.Runner.Stuck)
	ping  func(context.Context) error // the database through the pool, as every request uses it
	dial  func(context.Context) error // the database on a new connection, whatever the pool is doing
	now   func() time.Time
	log   *slog.Logger

	mu   sync.Mutex // one check at a time; the others wait for its answer
	at   time.Time  // when the last check ended; zero: none yet
	why  string     // why the last answer was no; "": it was yes
	told bool       // the log says that the answer is no
}

func newHealth(pool *pgxpool.Pool, stuck func() string, now func() time.Time, log *slog.Logger) *Health {
	return &Health{
		stuck: stuck, ping: pool.Ping, now: now, log: log,
		dial: func(ctx context.Context) error {
			conn, err := pgx.ConnectConfig(ctx, pool.Config().ConnConfig)
			if err != nil {
				return err
			}
			defer func() { _ = conn.Close(ctx) }()
			return conn.Ping(ctx)
		},
	}
}

// OK reports whether the app can serve people now: the database answers and
// the periodic jobs run. An answer is reused for a second, so many requests
// cost the database one question a second. The reason of a no goes to the
// log when the answer changes, never to the caller. A PG or manufacturer
// outage is not a no: it only pauses new reservations (F43).
func (h *Health) OK(ctx context.Context) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.at.IsZero() || h.now().Sub(h.at) >= healthReuse {
		h.why = h.check(ctx)
		h.at = h.now()
		switch {
		case h.why != "" && !h.told:
			h.log.Error("the server cannot serve people", "why", h.why)
		case h.why == "" && h.told:
			h.log.Info("the server can serve people again")
		}
		h.told = h.why != ""
	}
	return h.why == ""
}

func (h *Health) check(ctx context.Context) string {
	// The answer is for everybody who waits, so it must not depend on the
	// first caller staying on the line.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dbAnswerLimit)
	defer cancel()
	// The database first: while it is down the jobs wait for it.
	if err := h.ping(ctx); err != nil {
		return fmt.Sprintf("the database does not answer: %v", err)
	}
	return h.stuck()
}

// Hung says why the app should be restarted although it may still answer, or
// returns "": a periodic job is stuck while the database answers. With the
// database down the jobs wait for it, and a restart would only add a server
// that cannot start. The database is asked on a new connection, because a
// pool whose connections are all held looks like a database that is down,
// and that a restart does repair.
func (h *Health) Hung(ctx context.Context) string {
	why := h.stuck()
	if why == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, dbAnswerLimit)
	defer cancel()
	if h.dial(ctx) != nil {
		return ""
	}
	return why
}
