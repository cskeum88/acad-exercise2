package db_test

// 0007_fee_rules.sql: 요금 규칙 버전(변경 이력)과 오류, 이용 건마다 고정한 버전.
// 이미 있는 이용 건은 버전 1(지금까지의 기본값)로 고정하고, 새 이용 건은 버전을 꼭 적어야 한다.

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"campusmobility/db"
	"campusmobility/internal/shared/feerule"
	"campusmobility/internal/shared/store"
	"campusmobility/internal/testkit"
)

func TestFeeRulesMigration(t *testing.T) {
	ctx := context.Background()
	pool := emptySchema(t)
	t0 := testkit.NewClock().Now()
	if err := store.Migrate(ctx, pool, migrationsBefore(t, "migrations/0007_fee_rules.sql"), t0); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec(`INSERT INTO people (id, login_id, name, kind, created_at) VALUES ('p_1', '20260001', '학생', 'student', $1)`, t0)
	exec(`INSERT INTO bikes (id, name, map_x, map_y, battery_percent) VALUES ('B001', 'a', 0, 0, 90), ('B002', 'b', 0, 0, 90)`)
	exec(`INSERT INTO rentals (id, user_id, bike_id, state, prepay_krw, created_at, payment_deadline, updated_at)
		VALUES ('old', 'p_1', 'B001', 'settled', 1000, $1, $1, $1)`, t0)

	// The day after the database was set up, the change is applied.
	if err := store.Migrate(ctx, pool, db.Migrations, t0.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	var pinned int64
	if err := pool.QueryRow(ctx, `SELECT fee_rule_version FROM rentals WHERE id = 'old'`).Scan(&pinned); err != nil || pinned != 1 {
		t.Fatalf("existing rental pinned to %d (%v), want 1", pinned, err)
	}
	// Version 1 is today's rule, in effect since the database was set up, and came from no file.
	v1, err := feerule.NewBook(pool).Get(ctx, 1)
	if err != nil || v1.Bike != feerule.Default() || !v1.AppliedAt.Equal(t0) {
		t.Fatalf("version 1: %+v, %v; want %+v applied at %s", v1, err, feerule.Default(), t0)
	}
	var sum *string
	if err := pool.QueryRow(ctx, `SELECT content_sha256 FROM fee_rule_versions WHERE version = 1`).Scan(&sum); err != nil || sum != nil {
		t.Fatalf("version 1 checksum %v (%v), want none", sum, err)
	}

	mustFail := func(what, code, sql string, args ...any) {
		t.Helper()
		_, err := pool.Exec(ctx, sql, args...)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || (code != "" && pgErr.Code != code) {
			t.Fatalf("%s: got %v, want SQLSTATE %s", what, err, code)
		}
	}
	insert := `INSERT INTO rentals (id, user_id, bike_id, state, prepay_krw, created_at, payment_deadline, updated_at)
		VALUES ('new', 'p_1', 'B002', 'payment_pending', 1000, $1, $1, $1)`
	mustFail("a new rental without a fee rule version", "23502", insert, t0) // not_null_violation
	mustFail("a rental pinned to a version that does not exist", "23503",    // foreign_key_violation
		`UPDATE rentals SET fee_rule_version = 9 WHERE id = 'old'`)
	mustFail("changing a version", "", `UPDATE fee_rule_versions SET rule = '{}' WHERE version = 1`)
	mustFail("deleting a version", "", `DELETE FROM fee_rule_versions WHERE version = 1`)
	mustFail("emptying the history", "", `TRUNCATE fee_rule_versions CASCADE`)
	mustFail("version 0", "23514", `INSERT INTO fee_rule_versions (version, rule, applied_at) VALUES (0, '{}', $1)`, t0)

	// One row per distinct problem, also for a file that could not be read (no checksum).
	errInsert := `INSERT INTO fee_rule_errors (at, content_sha256, message) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`
	for range 2 {
		exec(errInsert, t0, nil, "요금 규칙 파일이 없습니다 (config/fee-rules.json)")
		exec(errInsert, t0, "abc", "bike.baseKrw: 정수여야 합니다 (지금 1.5)")
	}
	exec(errInsert, t0, "def", "bike.baseKrw: 정수여야 합니다 (지금 1.5)")
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM fee_rule_errors`).Scan(&n); err != nil || n != 3 {
		t.Fatalf("%d error rows (%v), want 3", n, err)
	}
}
