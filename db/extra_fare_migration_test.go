package db_test

// 0008_extra_fare.sql: 원장의 미수금(extra_due)과 추가 요금 결제(extra_paid), 추가 요금 승인 요청 시각.
// 이미 미수금으로 끝난 건은 미수금 한 줄을 적어 금액 식을 맞추고, 원래 있던 원장 줄은 그대로 둔다.

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"campusmobility/db"
	"campusmobility/internal/shared/store"
	"campusmobility/internal/testkit"
)

func TestExtraFareMigration(t *testing.T) {
	ctx := context.Background()
	pool := emptySchema(t)
	t0 := testkit.NewClock().Now()
	if err := store.Migrate(ctx, pool, migrationsBefore(t, "migrations/0008_extra_fare.sql"), t0); err != nil {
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
	returned := `INSERT INTO rentals (id, user_id, bike_id, state, prepay_krw, created_at, payment_deadline, updated_at, fare_krw, extra_krw, ride_minutes, fee_rule_version)
		VALUES ($1, 'p_1', $2, $3, 1000, $4, $4, $5, $6, $7, $8, 1)`
	finished := t0.Add(-time.Hour)
	exec(returned, "owed", "B001", "due", t0.Add(-2*time.Hour), finished, 1600, 600, 47)
	exec(returned, "short", "B002", "settled", t0.Add(-2*time.Hour), finished, 1000, 0, 12)
	exec(`INSERT INTO ledger_entries (rental_id, kind, amount_krw, pg_approval_no, recorded_at) VALUES
		('owed', 'prepay_approved', 1000, 'A-1', $1), ('short', 'prepay_approved', 1000, 'A-2', $1)`, t0.Add(-2*time.Hour))
	ledger := func(where string) string {
		t.Helper()
		var s *string
		if err := pool.QueryRow(ctx, `SELECT json_agg(l ORDER BY l.id)::text FROM ledger_entries l WHERE `+where).Scan(&s); err != nil {
			t.Fatal(err)
		}
		if s == nil {
			return ""
		}
		return *s
	}
	before := ledger("true")

	if err := store.Migrate(ctx, pool, db.Migrations, t0); err != nil {
		t.Fatal(err)
	}
	if got := ledger("kind <> 'extra_due'"); got != before {
		t.Fatalf("existing ledger rows changed:\nbefore %s\nafter  %s", before, got)
	}
	// 미수금 건만 미수금 한 줄을 얻는다. 금액은 추가 요금, 시각은 반납을 마친 시각.
	var rental string
	var amount int64
	var at time.Time
	if err := pool.QueryRow(ctx, `SELECT rental_id, amount_krw, recorded_at FROM ledger_entries WHERE kind = 'extra_due'`).
		Scan(&rental, &amount, &at); err != nil {
		t.Fatal(err)
	}
	if rental != "owed" || amount != 600 || !at.Equal(finished) {
		t.Fatalf("extra_due: %s %d at %s", rental, amount, at)
	}

	mustFail := func(what, constraint, sql string, args ...any) {
		t.Helper()
		_, err := pool.Exec(ctx, sql, args...)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || (constraint != "" && pgErr.ConstraintName != constraint) {
			t.Fatalf("%s: got %v, want a %s violation", what, err, constraint)
		}
	}
	entry := `INSERT INTO ledger_entries (rental_id, kind, amount_krw, recorded_at) VALUES ($1, $2, $3, $4)`
	mustFail("a second receivable", "ledger_one_extra_due_per_rental", entry, "owed", "extra_due", 600, t0)
	exec(entry, "owed", "extra_paid", 600, t0)
	mustFail("a second extra payment", "ledger_one_extra_paid_per_rental", entry, "owed", "extra_paid", 600, t0)
	mustFail("an unknown kind", "ledger_entries_kind_check", entry, "short", "extra_refund", 100, t0)
	mustFail("changing an extra payment", "", `UPDATE ledger_entries SET amount_krw = 1 WHERE kind = 'extra_paid'`)
	// 추가 요금 승인 요청 시각은 미수금일 때만 있다.
	exec(`UPDATE rentals SET extra_approval_requested_at = $1 WHERE id = 'owed'`, t0)
	mustFail("settled while an approval is asked", "rentals_extra_approval_only_due",
		`UPDATE rentals SET state = 'settled' WHERE id = 'owed'`)
	mustFail("an approval asked for a settled rental", "rentals_extra_approval_only_due",
		`UPDATE rentals SET extra_approval_requested_at = $1 WHERE id = 'short'`, t0)
}
