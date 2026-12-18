package feerule

import (
	"context"
	"fmt"
	"sync"
	"time"

	"campusmobility/internal/shared/store"
)

// Book reads the stored fee rule versions (fee_rule_versions). A stored
// version never changes, so each is read from the database once and kept;
// the current version is read every time, so a version applied by the
// Watcher is used by the next reservation at once.
type Book struct {
	q *store.Queries

	mu    sync.Mutex
	cache map[int64]Version
}

// NewBook reads versions through db (a pool or a transaction's connection).
func NewBook(db store.DBTX) *Book {
	return &Book{q: store.New(db), cache: map[int64]Version{}}
}

// Current returns the latest applied version: the one a rental created now
// is pinned to. Version 1 always exists (db/migrations/0007_fee_rules.sql).
func (b *Book) Current(ctx context.Context) (Version, error) {
	row, err := b.q.LatestFeeRuleVersion(ctx)
	if err != nil {
		return Version{}, fmt.Errorf("latest fee rule version: %w", err)
	}
	return b.keep(row)
}

// Get returns version n, e.g. the one a rental was pinned to.
func (b *Book) Get(ctx context.Context, n int64) (Version, error) {
	return b.get(ctx, b.q, n)
}

// GetIn is Get reading through db, a transaction the caller holds, so a
// caller inside a transaction does not wait for a second connection.
func (b *Book) GetIn(ctx context.Context, db store.DBTX, n int64) (Version, error) {
	return b.get(ctx, store.New(db), n)
}

func (b *Book) get(ctx context.Context, q *store.Queries, n int64) (Version, error) {
	b.mu.Lock()
	v, ok := b.cache[n]
	b.mu.Unlock()
	if ok {
		return v, nil
	}
	row, err := q.GetFeeRuleVersion(ctx, n)
	if err != nil {
		return Version{}, fmt.Errorf("fee rule version %d: %w", n, err)
	}
	return b.keep(row)
}

func (b *Book) keep(row store.FeeRuleVersion) (Version, error) {
	set, err := decodeStored(row.Rule)
	if err != nil {
		return Version{}, fmt.Errorf("fee rule version %d: %w", row.Version, err)
	}
	v := Version{Number: row.Version, Set: set, AppliedAt: row.AppliedAt}
	b.mu.Lock()
	b.cache[v.Number] = v
	b.mu.Unlock()
	return v, nil
}

// Versions returns the latest versions, the newest first, at most limit (F25).
func (b *Book) Versions(ctx context.Context, limit int) ([]Version, error) {
	rows, err := b.q.ListFeeRuleVersions(ctx, int32(limit))
	if err != nil {
		return nil, fmt.Errorf("fee rule versions: %w", err)
	}
	out := make([]Version, 0, len(rows))
	for _, row := range rows {
		v, err := b.keep(row)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

// FileError is a problem with the fee rule file that kept it from being
// applied. The same content is recorded once, when it was first seen.
type FileError struct {
	At      time.Time
	Message string
}

// FileErrors returns the recorded problems, the newest first, at most limit (F25).
func (b *Book) FileErrors(ctx context.Context, limit int) ([]FileError, error) {
	rows, err := b.q.ListFeeRuleErrors(ctx, int32(limit))
	if err != nil {
		return nil, fmt.Errorf("fee rule errors: %w", err)
	}
	out := make([]FileError, 0, len(rows))
	for _, row := range rows {
		out = append(out, FileError{At: row.At, Message: row.Message})
	}
	return out, nil
}
