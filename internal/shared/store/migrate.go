package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Migrate applies the *.sql files in migrations that are not applied yet,
// in file-name order, each in its own transaction (DB 구조 변경 이력).
//
// It records the SHA-256 of every applied file. An applied file is history:
// it is never edited, and a change to the schema goes in a new file. So when
// an applied file's content differs from its recorded checksum, Migrate
// applies nothing and returns an error naming the file, and the server
// refuses to start. Rows applied before checksums were recorded (checksum
// NULL) take the checksum of the file as it is now.
func Migrate(ctx context.Context, pool *pgxpool.Pool, migrations fs.FS, now time.Time) error {
	if _, err := pool.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version text PRIMARY KEY,
		applied_at timestamptz NOT NULL)`); err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}
	if _, err := pool.Exec(ctx, `ALTER TABLE schema_migrations ADD COLUMN IF NOT EXISTS checksum text`); err != nil {
		return fmt.Errorf("add schema_migrations.checksum: %w", err)
	}

	files, err := fs.Glob(migrations, "migrations/*.sql")
	if err != nil {
		return err
	}
	sort.Strings(files)
	content := make(map[string][]byte, len(files))
	sums := make(map[string]string, len(files))
	for _, f := range files {
		b, err := fs.ReadFile(migrations, f)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(b)
		content[f], sums[f] = b, hex.EncodeToString(sum[:])
	}

	recorded, err := appliedChecksums(ctx, pool)
	if err != nil {
		return err
	}
	var changed []string
	for _, f := range files {
		if sum, ok := recorded[f]; ok && sum != nil && *sum != sums[f] {
			changed = append(changed, f)
		}
	}
	if len(changed) > 0 {
		return fmt.Errorf("applied migration changed: %s (applied files are never edited; put the change in a new migration file)",
			strings.Join(changed, ", "))
	}

	for _, f := range files {
		sum, applied := recorded[f]
		switch {
		case applied && sum == nil:
			if _, err := pool.Exec(ctx,
				`UPDATE schema_migrations SET checksum = $2 WHERE version = $1 AND checksum IS NULL`, f, sums[f]); err != nil {
				return fmt.Errorf("record checksum of %s: %w", f, err)
			}
		case applied:
		default:
			err := InTx(ctx, pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, string(content[f])); err != nil {
					return err
				}
				_, err := tx.Exec(ctx,
					`INSERT INTO schema_migrations (version, applied_at, checksum) VALUES ($1, $2, $3)`, f, now, sums[f])
				return err
			})
			if err != nil {
				return fmt.Errorf("migrate %s: %w", f, err)
			}
		}
	}
	return nil
}

// Unapplied returns the migration files the database does not have yet, and
// changes nothing. For commands that must not migrate a database themselves.
func Unapplied(ctx context.Context, pool *pgxpool.Pool, migrations fs.FS) ([]string, error) {
	files, err := fs.Glob(migrations, "migrations/*.sql")
	if err != nil {
		return nil, err
	}
	var migrated bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('schema_migrations') IS NOT NULL`).Scan(&migrated); err != nil {
		return nil, fmt.Errorf("look for schema_migrations: %w", err)
	}
	if !migrated {
		return files, nil
	}
	rows, err := pool.Query(ctx, `SELECT version FROM schema_migrations`)
	if err != nil {
		return nil, fmt.Errorf("read schema_migrations: %w", err)
	}
	applied, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read schema_migrations: %w", err)
	}
	return slices.DeleteFunc(files, func(f string) bool { return slices.Contains(applied, f) }), nil
}

// appliedChecksums maps each applied version to its checksum (nil when not recorded yet).
func appliedChecksums(ctx context.Context, pool *pgxpool.Pool) (map[string]*string, error) {
	rows, err := pool.Query(ctx, `SELECT version, checksum FROM schema_migrations`)
	if err != nil {
		return nil, fmt.Errorf("read schema_migrations: %w", err)
	}
	out := map[string]*string{}
	for rows.Next() {
		var v string
		var sum *string
		if err := rows.Scan(&v, &sum); err != nil {
			return nil, err
		}
		out[v] = sum
	}
	return out, rows.Err()
}
