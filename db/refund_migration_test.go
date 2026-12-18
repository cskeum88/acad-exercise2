package db_test

// 0011_refund.sql: 결제 취소(상태의 모양, 원장의 취소 한 줄, 새 어긋남 종류)와 사람당 정산하지 않은 건 하나.
// 있던 이용 건과 원장은 그대로이고 취소한 적 없는 건이 된다.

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

func TestRefundMigration(t *testing.T) {
	ctx := context.Background()
	pool := emptySchema(t)
	t0 := testkit.NewClock().Now()
	if err := store.Migrate(ctx, pool, migrationsBefore(t, "migrations/0011_refund.sql"), t0); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec(`INSERT INTO people (id, login_id, name, kind, created_at) VALUES ('p_1', '20260001', '학생', 'student', $1), ('p_2', '20260002', '학생', 'student', $1)`, t0)
	exec(`INSERT INTO bikes (id, name, map_x, map_y, battery_percent) VALUES ('B001', 'a', 0, 0, 90), ('B002', 'b', 0, 0, 90), ('B003', 'c', 0, 0, 90)`)
	insert := `INSERT INTO rentals (id, user_id, bike_id, state, prepay_krw, created_at, payment_deadline, updated_at, fee_rule_version)
		VALUES ($1, $2, $3, $4, 1000, $5, $5, $5, 1)`
	exec(insert, "owed", "p_1", "B001", "due", t0)
	exec(insert, "held", "p_2", "B002", "unlocking", t0)
	exec(`INSERT INTO ledger_entries (rental_id, kind, amount_krw, pg_approval_no, recorded_at)
		VALUES ('owed', 'prepay_approved', 1000, 'A-1', $1), ('held', 'prepay_approved', 1000, 'A-2', $1)`, t0)
	rows := func(newColumns string) string {
		t.Helper()
		var s string
		if err := pool.QueryRow(ctx, `SELECT (SELECT json_agg(l ORDER BY l.id)::text FROM ledger_entries l)
			|| (SELECT jsonb_agg(to_jsonb(r) `+newColumns+` ORDER BY r.id)::text FROM rentals r)`).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	before := rows("")
	if err := store.Migrate(ctx, pool, db.Migrations, t0); err != nil {
		t.Fatal(err)
	}
	if got := rows(`- 'refund_reason' - 'refund_requested_at' - 'refund_attempts' - 'refund_failed_at' - 'refunded_at' - 'unlock_accepted_at' - 'operator_ended_at'`); got != before {
		t.Fatalf("existing rows changed:\nbefore %s\nafter  %s", before, got)
	}
	var touched int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM rentals
		WHERE num_nonnulls(refund_reason, refund_requested_at, refund_failed_at, refunded_at) > 0 OR refund_attempts <> 0`).Scan(&touched); err != nil || touched != 0 {
		t.Fatalf("%d old rentals look refunded (%v)", touched, err)
	}

	mustFail := func(what, constraint, sql string, args ...any) {
		t.Helper()
		_, err := pool.Exec(ctx, sql, args...)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.ConstraintName != constraint {
			t.Fatalf("%s: got %v, want a %s violation", what, err, constraint)
		}
	}
	// 정산하지 않은 건(미수금, 반납 처리 중 포함)은 사람당 하나.
	mustFail("a new rental while a fare is owed", "rentals_one_unsettled_per_user", insert, "r3", "p_1", "B003", "payment_pending", t0)
	mustFail("a second unsettled rental", "rentals_one_unsettled_per_user", insert, "r3", "p_2", "B003", "returning", t0)

	// 결제 취소 상태의 모양.
	mustFail("refunding without a reason", "rentals_refund_shape", `UPDATE rentals SET state = 'refunding' WHERE id = 'held'`)
	mustFail("a reason while unlocking", "rentals_refund_shape",
		`UPDATE rentals SET refund_reason = 'unlock_failed', refund_requested_at = $1 WHERE id = 'held'`, t0)
	mustFail("an unknown reason", "rentals_refund_reason_check",
		`UPDATE rentals SET state = 'refunding', refund_reason = 'changed_mind', refund_requested_at = $1 WHERE id = 'held'`, t0)
	mustFail("refunding without its time", "rentals_refund_shape",
		`UPDATE rentals SET state = 'refunding', refund_reason = 'unlock_failed' WHERE id = 'held'`)
	mustFail("given up on a rental that is not refunded", "rentals_refund_shape", `UPDATE rentals SET refund_failed_at = $1 WHERE id = 'held'`, t0)
	exec(`UPDATE rentals SET state = 'refunding', refund_reason = 'unlock_failed', refund_requested_at = $1 WHERE id = 'held'`, t0)
	mustFail("refunded without its time", "rentals_refund_shape", `UPDATE rentals SET state = 'refunded' WHERE id = 'held'`)
	mustFail("a refund time while refunding", "rentals_refund_shape", `UPDATE rentals SET refunded_at = $1 WHERE id = 'held'`, t0)
	exec(`UPDATE rentals SET state = 'refunded', refunded_at = $1 WHERE id = 'held'`, t0.Add(time.Minute))
	exec(insert, "again", "p_2", "B002", "payment_pending", t0) // 결제 취소된 건은 새 예약을 막지 않는다

	refunded := `INSERT INTO ledger_entries (rental_id, kind, amount_krw, pg_approval_no, recorded_at) VALUES ('held', $1, 1000, 'A-2', $2)`
	exec(refunded, "prepay_refunded", t0)
	mustFail("a second refund of one payment", "ledger_one_prepay_refunded_per_rental", refunded, "prepay_refunded", t0)
	mustFail("an unknown kind", "ledger_entries_kind_check", refunded, "refund", t0)
	found := `INSERT INTO payment_mismatches (order_id, rental_id, kind, detail, first_seen_at, last_seen_at) VALUES ('held', 'held', $1, 'x', $2, $2)`
	exec(found, "pg_not_cancelled", t0)
	mustFail("an unknown mismatch kind", "payment_mismatches_kind_check", found, "other", t0)
}
