package feerule

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"campusmobility/internal/port"
	"campusmobility/internal/shared/store"
)

// PollEvery is how often the Watcher reads the file. A saved change is live
// within one interval plus a write, well inside the 10 seconds of AD-M003.
const PollEvery = 2 * time.Second

// Outcome says what one Poll did.
type Outcome int

const (
	// Unchanged: the same content (or the same read error) as last time. Nothing was done.
	Unchanged Outcome = iota
	// Applied: the rule passed the checks and differs from the latest version, so it was stored as a new version.
	Applied
	// Same: the rule passed the checks and has the latest version's values. No new version.
	Same
	// Rejected: the file could not be read or failed the checks. The latest version stays and the problem is recorded.
	Rejected
)

// Result is what one Poll did.
type Result struct {
	Outcome Outcome
	Version int64  // the current version after the poll (0 when Unchanged)
	Problem string // Rejected: what is wrong, as recorded in fee_rule_errors
}

// Watcher applies the fee rule file (AD-M003): every PollEvery it reads the
// file and, when the content changed, checks it. A rule that passes and
// differs from the latest version becomes a new version in
// fee_rule_versions, which new rentals are pinned to from then on. A file
// that is missing, unreadable or fails the checks is not applied: the latest
// version stays, the problem goes to fee_rule_errors once per distinct
// content, and a warning is logged. Timestamps come from the clock port.
//
// The content's SHA-256 says whether the file changed. The file is read on
// every poll instead of trusting the modification time: it is a few hundred
// bytes, and a modification time can miss two saves within its resolution.
type Watcher struct {
	path  string
	every time.Duration
	pool  *pgxpool.Pool
	clock port.Clock
	log   *slog.Logger
	book  *Book

	mu   sync.Mutex
	seen string // what the last handled poll saw: the content's SHA-256, or the read error
	bad  string // what is wrong with the file as last seen; empty when it passed
}

// NewWatcher watches the file at path. every ≤ 0 means PollEvery.
func NewWatcher(pool *pgxpool.Pool, clk port.Clock, log *slog.Logger, path string, every time.Duration) *Watcher {
	if every <= 0 {
		every = PollEvery
	}
	return &Watcher{path: path, every: every, pool: pool, clock: clk, log: log, book: NewBook(pool)}
}

// Run polls until ctx ends. The server also polls once at start (wiring.Build).
func (w *Watcher) Run(ctx context.Context) {
	t := time.NewTicker(w.every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if _, err := w.Poll(ctx); err != nil && ctx.Err() == nil {
				w.log.Error("fee rule file poll failed", "file", w.path, "err", err)
			}
		}
	}
}

// Poll reads the file once and applies it if it changed since the last
// poll. A problem with the file is a Rejected result, not an error; the
// error is for the database. After an error the same content is tried
// again at the next poll.
func (w *Watcher) Poll(ctx context.Context) (Result, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	content, readErr := w.read()
	var seen string
	var sum *string
	if readErr != nil {
		seen = "unreadable: " + readErr.Error()
	} else {
		h := sha256.Sum256(content)
		s := hex.EncodeToString(h[:])
		seen, sum = s, &s
	}
	if seen == w.seen {
		return Result{Outcome: Unchanged}, nil
	}

	var res Result
	var err error
	if readErr != nil {
		res, err = w.reject(ctx, nil, readErr.Error())
	} else if set, bad := Parse(content); bad != nil {
		res, err = w.reject(ctx, sum, bad.Error())
	} else {
		res, err = w.apply(ctx, set, *sum)
	}
	if err != nil {
		return Result{}, err
	}
	w.seen, w.bad = seen, res.Problem
	return res, nil
}

// Problem says what is wrong with the file now, or "" when the file passed
// the checks. With a problem the latest version stays in use (F25).
func (w *Watcher) Problem() string {
	if w == nil { // no fee rule file configured
		return ""
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.bad
}

// read reads the file, or describes for the operator why it cannot.
func (w *Watcher) read() ([]byte, error) {
	f, err := os.Open(w.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("요금 규칙 파일이 없습니다 (%s)", w.path)
	}
	if err != nil {
		return nil, fmt.Errorf("요금 규칙 파일을 열 수 없습니다: %w", err)
	}
	defer f.Close()
	// One byte over the limit is enough for Parse to say the file is too large.
	b, err := io.ReadAll(io.LimitReader(f, MaxFileBytes+1))
	if err != nil {
		return nil, fmt.Errorf("요금 규칙 파일을 읽을 수 없습니다 (%s): %w", w.path, err)
	}
	return b, nil
}

// apply stores set as a new version unless it equals the latest one. The
// advisory lock makes two servers applying at once take turns, so version
// numbers have no gaps and the same rule is not stored twice.
func (w *Watcher) apply(ctx context.Context, set Set, sum string) (Result, error) {
	var res Result
	err := store.InTx(ctx, w.pool, func(tx pgx.Tx) error {
		q := store.New(tx)
		if err := q.LockFeeRuleVersions(ctx); err != nil {
			return fmt.Errorf("lock fee rule versions: %w", err)
		}
		latest, err := q.LatestFeeRuleVersion(ctx)
		if err != nil {
			return fmt.Errorf("latest fee rule version: %w", err)
		}
		if cur, err := decodeStored(latest.Rule); err == nil && cur == set {
			res = Result{Outcome: Same, Version: latest.Version}
			return nil
		}
		rule, err := json.Marshal(set)
		if err != nil {
			return fmt.Errorf("encode fee rule: %w", err)
		}
		next := latest.Version + 1
		if err := q.InsertFeeRuleVersion(ctx, store.InsertFeeRuleVersionParams{
			Version: next, Rule: rule, ContentSha256: &sum, AppliedAt: w.clock.Now(),
		}); err != nil {
			return fmt.Errorf("insert fee rule version: %w", err)
		}
		res = Result{Outcome: Applied, Version: next}
		return nil
	})
	if err != nil {
		return Result{}, err
	}
	switch res.Outcome {
	case Applied:
		w.log.Info("fee rule applied: new rentals use this version", "version", res.Version, "file", w.path, "sha256", sum)
	default:
		w.log.Info("fee rule file has the current version's values", "version", res.Version, "file", w.path)
	}
	return res, nil
}

// reject records a file that is not applied, once per distinct content and
// problem, and keeps the latest version.
func (w *Watcher) reject(ctx context.Context, sum *string, problem string) (Result, error) {
	n, err := store.New(w.pool).InsertFeeRuleError(ctx, store.InsertFeeRuleErrorParams{
		At: w.clock.Now(), ContentSha256: sum, Message: problem,
	})
	if err != nil {
		return Result{}, fmt.Errorf("record fee rule error: %w", err)
	}
	cur, err := w.book.Current(ctx)
	if err != nil {
		return Result{}, err
	}
	w.log.Warn("fee rule file not applied; the current version stays", "version", cur.Number, "file", w.path,
		"problem", problem, "recorded", n == 1)
	return Result{Outcome: Rejected, Version: cur.Number, Problem: problem}, nil
}
