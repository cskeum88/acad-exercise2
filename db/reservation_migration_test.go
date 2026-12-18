package db_test

// 0006_reservation_rules.sql: 취소·만료 이유와 시각, 적립금(원장의 적립·적립금 사용), 선결제 나눔.
// 이미 있는 이용 건과 원장은 그대로 두고 새 열만 채운다.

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

func TestReservationRulesMigration(t *testing.T) {
	ctx := context.Background()
	pool := emptySchema(t)
	t0 := testkit.NewClock().Now()
	if err := store.Migrate(ctx, pool, migrationsBefore(t, "migrations/0006_reservation_rules.sql"), t0); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec(`INSERT INTO people (id, login_id, name, kind, created_at) VALUES ('p_1', '20260001', '학생', 'student', $1)`, t0)
	exec(`INSERT INTO bikes (id, name, map_x, map_y, battery_percent) VALUES ('B001', 'a', 0, 0, 90), ('B002', 'b', 0, 0, 90), ('B003', 'c', 0, 0, 90)`)
	insert := `INSERT INTO rentals (id, user_id, bike_id, state, prepay_krw, created_at, payment_deadline, updated_at)
		VALUES ($1, 'p_1', $2, $3, 1000, $4, $4, $5)`
	exec(insert, "settled", "B001", "settled", t0.Add(-2*time.Hour), t0.Add(-2*time.Hour))
	exec(insert, "expired", "B002", "cancelled", t0.Add(-time.Hour), t0.Add(-57*time.Minute))
	exec(insert, "held", "B003", "reserved", t0.Add(-time.Minute), t0.Add(-time.Minute))
	exec(`INSERT INTO ledger_entries (rental_id, kind, amount_krw, pg_approval_no, recorded_at) VALUES
		('settled', 'prepay_approved', 1000, 'A-1', $1), ('held', 'prepay_approved', 1000, 'A-2', $1)`, t0)
	ledger := func() string {
		var s string
		if err := pool.QueryRow(ctx, `SELECT json_agg(l ORDER BY l.id)::text FROM ledger_entries l`).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	before := ledger()

	if err := store.Migrate(ctx, pool, db.Migrations, t0); err != nil {
		t.Fatal(err)
	}
	if got := ledger(); got != before {
		t.Fatalf("ledger changed:\nbefore %s\nafter  %s", before, got)
	}
	type row struct {
		creditUsed, card int64
		endedAt          *time.Time
		endReason        *string
	}
	get := func(id string) row {
		t.Helper()
		var r row
		if err := pool.QueryRow(ctx, `SELECT credit_used_krw, card_krw, ended_at, end_reason FROM rentals WHERE id = $1`, id).
			Scan(&r.creditUsed, &r.card, &r.endedAt, &r.endReason); err != nil {
			t.Fatal(err)
		}
		return r
	}
	for _, id := range []string{"settled", "expired", "held"} {
		if r := get(id); r.creditUsed != 0 || r.card != 1000 {
			t.Fatalf("%s: credit %d card %d, want 0 and the whole prepayment", id, r.creditUsed, r.card)
		}
	}
	// 2단계 전의 취소·만료는 결제 없이 3분이 지난 것뿐이었다.
	if r := get("expired"); r.endedAt == nil || !r.endedAt.Equal(t0.Add(-57*time.Minute)) || r.endReason == nil || *r.endReason != "payment_timeout" {
		t.Fatalf("expired: %+v", r)
	}
	if r := get("held"); r.endedAt != nil || r.endReason != nil {
		t.Fatalf("held: %+v", r)
	}

	// 카드 금액은 DB가 계산한다: 적립금 사용을 적으면 따라 바뀐다.
	exec(`UPDATE rentals SET credit_used_krw = 400 WHERE id = 'held'`)
	if r := get("held"); r.card != 600 {
		t.Fatalf("card after credit 400: %d", r.card)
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
	exec(entry, "held", "credit_used", 400, t0)
	mustFail("a second credit use on one rental", "ledger_one_credit_used_per_rental", entry, "held", "credit_used", 100, t0)
	exec(entry, "expired", "credit_earned", 1000, t0)
	mustFail("a second credit on one rental", "ledger_one_credit_earned_per_rental", entry, "expired", "credit_earned", 1000, t0)
	mustFail("an amount of 0", "ledger_entries_amount_positive", entry, "settled", "credit_earned", 0, t0)
	mustFail("an unknown kind", "ledger_entries_kind_check", entry, "settled", "bonus", 100, t0)
	mustFail("credit over the prepayment", "rentals_credit_used_range", `UPDATE rentals SET credit_used_krw = 1001 WHERE id = 'settled'`)
	mustFail("writing the card amount", "", `UPDATE rentals SET card_krw = 0 WHERE id = 'settled'`)
	mustFail("an end without a reason", "rentals_end_shape", `UPDATE rentals SET ended_at = $1 WHERE id = 'settled'`, t0)
	mustFail("an unknown end reason", "rentals_end_reason_check",
		`UPDATE rentals SET ended_at = $1, end_reason = 'stolen' WHERE id = 'settled'`, t0)
	mustFail("changing a credit", "", `UPDATE ledger_entries SET amount_krw = 1 WHERE kind = 'credit_earned'`)
}
