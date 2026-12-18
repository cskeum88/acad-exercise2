package db_test

// 0010_payment_reconcile.sql: 결제 대조가 찾은 어긋남과 어디까지 대조했는지.
// 있던 원장과 이용 건은 그대로이고, 열린 같은 어긋남은 한 줄뿐이다.

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"campusmobility/internal/shared/store"
	"campusmobility/internal/testkit"
)

func TestPaymentReconcileMigration(t *testing.T) {
	ctx := context.Background()
	pool := emptySchema(t)
	t0 := testkit.NewClock().Now()
	if err := store.Migrate(ctx, pool, migrationsBefore(t, "migrations/0010_payment_reconcile.sql"), t0); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec(`INSERT INTO people (id, login_id, name, kind, created_at) VALUES ('p_1', '20260001', '학생', 'student', $1)`, t0)
	exec(`INSERT INTO bikes (id, name, map_x, map_y, battery_percent) VALUES ('B001', 'a', 0, 0, 90)`)
	exec(`INSERT INTO rentals (id, user_id, bike_id, state, prepay_krw, created_at, payment_deadline, updated_at, fee_rule_version)
		VALUES ('R1', 'p_1', 'B001', 'reserved', 1000, $1, $1, $1, 1)`, t0)
	exec(`INSERT INTO ledger_entries (rental_id, kind, amount_krw, pg_approval_no, recorded_at) VALUES ('R1', 'prepay_approved', 1000, 'A-1', $1)`, t0)
	rows := func() string {
		t.Helper()
		var s string
		if err := pool.QueryRow(ctx, `SELECT (SELECT json_agg(l)::text FROM ledger_entries l) || (SELECT json_agg(r)::text FROM rentals r)`).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	before := rows()
	if err := store.Migrate(ctx, pool, migrationsBefore(t, "migrations/0011_refund.sql"), t0); err != nil {
		t.Fatal(err)
	}
	if got := rows(); got != before {
		t.Fatalf("existing rows changed:\nbefore %s\nafter  %s", before, got)
	}

	mustFail := func(what, constraint, sql string, args ...any) {
		t.Helper()
		_, err := pool.Exec(ctx, sql, args...)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.ConstraintName != constraint {
			t.Fatalf("%s: got %v, want a %s violation", what, err, constraint)
		}
	}
	found := `INSERT INTO payment_mismatches (order_id, rental_id, kind, detail, first_seen_at, last_seen_at) VALUES ($1, $2, $3, 'x', $4, $4)`
	exec(found, "R1", "R1", "amount", t0)
	exec(found, "R1", "R1", "fare", t0)
	exec(found, "not-ours", nil, "pg_only", t0)
	mustFail("the same open mismatch twice", "payment_mismatches_open", found, "R1", "R1", "amount", t0)
	mustFail("unknown kind", "payment_mismatches_kind_check", found, "R1", "R1", "other", t0)
	mustFail("unknown rental", "payment_mismatches_rental_id_fkey", found, "R9", "R9", "amount", t0)
	mustFail("resolved before it was found", "payment_mismatches_times",
		`UPDATE payment_mismatches SET resolved_at = $1 WHERE kind = 'amount'`, t0.Add(-time.Second))
	exec(`UPDATE payment_mismatches SET resolved_at = $1 WHERE kind = 'amount'`, t0)
	exec(found, "R1", "R1", "amount", t0.Add(time.Hour)) // 해결된 뒤 다시 어긋나면 새 줄

	exec(`INSERT INTO payment_reconcile_state (covered_until) VALUES ($1)`, t0)
	mustFail("a second state row", "payment_reconcile_state_pkey", `INSERT INTO payment_reconcile_state (covered_until) VALUES ($1)`, t0)
	mustFail("a state row under another key", "payment_reconcile_state_only_row_check",
		`INSERT INTO payment_reconcile_state (only_row, covered_until) VALUES (false, $1)`, t0)
}
