package store_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5/pgxpool"

	"campusmobility/internal/shared/store"
	"campusmobility/internal/testkit"
)

const (
	fileA = "migrations/9001_test_a.sql"
	fileB = "migrations/9002_test_b.sql"
	sqlA  = "CREATE TABLE mig_a (id int);"
)

func sum(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func files(kv ...string) fstest.MapFS {
	m := fstest.MapFS{}
	for i := 0; i < len(kv); i += 2 {
		m[kv[i]] = &fstest.MapFile{Data: []byte(kv[i+1])}
	}
	return m
}

func recordedSum(t *testing.T, pool *pgxpool.Pool, version string) *string {
	t.Helper()
	var s *string
	if err := pool.QueryRow(context.Background(),
		`SELECT checksum FROM schema_migrations WHERE version = $1`, version).Scan(&s); err != nil {
		t.Fatalf("read checksum of %s: %v", version, err)
	}
	return s
}

func tableExists(t *testing.T, pool *pgxpool.Pool, name string) bool {
	t.Helper()
	var ok bool
	if err := pool.QueryRow(context.Background(), `SELECT to_regclass($1) IS NOT NULL`, name).Scan(&ok); err != nil {
		t.Fatal(err)
	}
	return ok
}

func TestMigrateRecordsChecksumAndSkipsUnchangedFiles(t *testing.T) {
	ctx := context.Background()
	pool := testkit.DB(t)
	now := testkit.NewClock().Now()

	if err := store.Migrate(ctx, pool, files(fileA, sqlA), now); err != nil {
		t.Fatalf("first run: %v", err)
	}
	if got := recordedSum(t, pool, fileA); got == nil || *got != sum(sqlA) {
		t.Fatalf("checksum %v, want %s", got, sum(sqlA))
	}
	// Unchanged: nothing runs again (CREATE TABLE would fail if it did).
	if err := store.Migrate(ctx, pool, files(fileA, sqlA), now); err != nil {
		t.Fatalf("second run with the same file: %v", err)
	}
}

func TestMigrateRefusesChangedAppliedFile(t *testing.T) {
	ctx := context.Background()
	pool := testkit.DB(t)
	now := testkit.NewClock().Now()
	if err := store.Migrate(ctx, pool, files(fileA, sqlA), now); err != nil {
		t.Fatal(err)
	}

	edited := "CREATE TABLE mig_a (id int); CREATE TABLE mig_sneaky (id int);"
	err := store.Migrate(ctx, pool, files(fileA, edited, fileB, "CREATE TABLE mig_b (id int);"), now)
	if err == nil || !strings.Contains(err.Error(), fileA) {
		t.Fatalf("want an error naming %s, got %v", fileA, err)
	}
	if strings.Contains(err.Error(), fileB) {
		t.Errorf("only the changed file is named: %v", err)
	}
	// Nothing was applied: not the edit, not the new file after it.
	if tableExists(t, pool, "mig_sneaky") || tableExists(t, pool, "mig_b") {
		t.Fatal("migrations ran although an applied file changed")
	}
	if got := recordedSum(t, pool, fileA); got == nil || *got != sum(sqlA) {
		t.Fatalf("recorded checksum changed to %v", got)
	}
}

func TestMigrateBackfillsMissingChecksums(t *testing.T) {
	ctx := context.Background()
	pool := testkit.DB(t)
	now := testkit.NewClock().Now()
	if err := store.Migrate(ctx, pool, files(fileA, sqlA), now); err != nil {
		t.Fatal(err)
	}
	// A database migrated before checksums existed: no column, so every row
	// comes back with a NULL checksum.
	if _, err := pool.Exec(ctx, `ALTER TABLE schema_migrations DROP COLUMN checksum`); err != nil {
		t.Fatal(err)
	}

	if err := store.Migrate(ctx, pool, files(fileA, sqlA), now); err != nil {
		t.Fatalf("upgrade run: %v", err)
	}
	if got := recordedSum(t, pool, fileA); got == nil || *got != sum(sqlA) {
		t.Fatalf("checksum not backfilled: %v", got)
	}
	// From now on an edit is caught.
	if err := store.Migrate(ctx, pool, files(fileA, "SELECT 1;"), now); err == nil {
		t.Fatal("edit after the backfill not caught")
	}
}

func TestProjectMigrationsHaveChecksums(t *testing.T) {
	// testkit.DB applied db/migrations through Migrate.
	pool := testkit.DB(t)
	var missing int
	if err := pool.QueryRow(context.Background(),
		`SELECT count(*) FROM schema_migrations WHERE checksum IS NULL OR length(checksum) <> 64`).Scan(&missing); err != nil {
		t.Fatal(err)
	}
	if missing != 0 {
		t.Fatalf("%d applied migrations without a SHA-256 checksum", missing)
	}
}

// The commands on the server ask this instead of migrating themselves.
func TestUnapplied(t *testing.T) {
	ctx := context.Background()
	pool := testkit.DB(t)
	all := files(fileA, sqlA, fileB, "CREATE TABLE mig_b (id int);")
	check := func(when string, want ...string) {
		t.Helper()
		got, err := store.Unapplied(ctx, pool, all)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("%s: %q %v, want %q", when, got, err, want)
		}
	}
	check("nothing of these applied", fileA, fileB)
	if err := store.Migrate(ctx, pool, files(fileA, sqlA), testkit.NewClock().Now()); err != nil {
		t.Fatal(err)
	}
	check("the first applied", fileB)
	if tableExists(t, pool, "mig_b") {
		t.Error("asking applied the migration")
	}
	if err := store.Migrate(ctx, pool, all, testkit.NewClock().Now()); err != nil {
		t.Fatal(err)
	}
	check("all applied")

	// An empty database stays empty.
	if _, err := pool.Exec(ctx, `DROP TABLE schema_migrations`); err != nil {
		t.Fatal(err)
	}
	check("never migrated", fileA, fileB)
	if tableExists(t, pool, "schema_migrations") {
		t.Error("asking created schema_migrations")
	}
}
