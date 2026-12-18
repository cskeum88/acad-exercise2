package db_test

// 0014_admin_screens.sql: 고장 신고의 처리(누가, 결제를 취소하는지, 무엇을 했는지), 운영자가 끝낸 이용, 추가 요금의 취소와 면제,
// 확인한 결제 불일치, 배터리 부족. 있던 줄은 모두 그대로이고 새 열은 비어 있다.

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"campusmobility/db"
	"campusmobility/internal/shared/store"
	"campusmobility/internal/testkit"
)

func TestAdminScreensMigration(t *testing.T) {
	ctx := context.Background()
	pool := emptySchema(t)
	t0 := testkit.NewClock().Now()
	if err := store.Migrate(ctx, pool, migrationsBefore(t, "migrations/0014_admin_screens.sql"), t0); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	text := func(sql string, args ...any) string {
		t.Helper()
		var s string
		if err := pool.QueryRow(ctx, sql, args...).Scan(&s); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return s
	}
	mustFail := func(what, constraint, sql string, args ...any) {
		t.Helper()
		_, err := pool.Exec(ctx, sql, args...)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.ConstraintName != constraint {
			t.Fatalf("%s: got %v, want a %s violation", what, err, constraint)
		}
	}

	exec(`INSERT INTO people (id, login_id, name, kind, created_at) VALUES
		('p_1', '20260001', '학생', 'student', $1), ('p_2', '20260002', '학생', 'student', $1), ('p_3', '20260003', '학생', 'student', $1)`, t0)
	exec(`INSERT INTO bikes (id, name, map_x, map_y, battery_percent) VALUES ('B001', 'a', 0, 0, 90), ('B002', 'b', 0, 0, 15)`)
	insert := `INSERT INTO rentals (id, user_id, bike_id, state, prepay_krw, created_at, payment_deadline, updated_at, fee_rule_version,
			unlock_requested_at, started_at, locked_at, fare_krw, extra_krw, refund_reason, refund_requested_at, refunded_at)
		VALUES ($1, $2, $3, $4, 1000, $5, $5, $5, 1, $5, $6, $7, $8, $9, $10, $11, $12)`
	exec(insert, "riding", "p_1", "B001", "in_use", t0, t0, nil, nil, nil, nil, nil, nil)
	exec(insert, "owed", "p_2", "B002", "due", t0, t0, t0.Add(47*time.Minute), 1600, 600, nil, nil, nil)
	exec(insert, "paid", "p_3", "B002", "settled", t0, t0, t0.Add(47*time.Minute), 1600, 600, nil, nil, nil)
	exec(insert, "late", "p_3", "B002", "refunded", t0, nil, nil, nil, nil, "late_approval", t0, t0)
	entry := `INSERT INTO ledger_entries (rental_id, kind, amount_krw, pg_approval_no, recorded_at) VALUES ($1, $2, $3, 'A-1', $4)`
	for _, id := range []string{"riding", "owed", "paid", "late"} {
		exec(entry, id, "prepay_approved", 1000, t0)
	}
	exec(entry, "owed", "extra_due", 600, t0)
	exec(entry, "paid", "extra_due", 600, t0)
	exec(entry, "paid", "extra_paid", 600, t0)
	exec(entry, "late", "prepay_refunded", 1000, t0)
	exec(`INSERT INTO fault_reports (rental_id, bike_id, kind, note, reported_at) VALUES
		('riding', 'B001', 'lock', '잠기지 않아요', $1), ('owed', 'B002', 'tire', NULL, $1), ('paid', 'B002', 'chain', NULL, $1)`, t0)
	exec(`INSERT INTO payment_mismatches (order_id, rental_id, kind, detail, first_seen_at, last_seen_at, resolved_at) VALUES
		('paid', 'paid', 'amount', 'x', $1, $1, NULL), ('late', 'late', 'pg_not_cancelled', 'x', $1, $1, $1)`, t0)
	alert := `INSERT INTO alerts (kind, rental_id, bike_id, detail, detected_at, resolved_at) VALUES ($1, $2, $3, 'x', $4, $5)`
	exec(alert, "vendor_down", nil, nil, t0, t0)
	exec(alert, "open_without_ride", nil, "B002", t0, nil)
	exec(alert, "long_ride", "riding", "B001", t0, nil)
	exec(`INSERT INTO audit_log (at, actor, action, result) VALUES ($1, 'kim', 'admin.viewed', 'ok')`, t0)

	// 새 열을 뺀 모든 줄
	rows := func(rental, fault, mismatch string) string {
		t.Helper()
		return text(`SELECT concat_ws(E'\n',
			(SELECT jsonb_agg(to_jsonb(r) ` + rental + ` ORDER BY id) FROM rentals r),
			(SELECT jsonb_agg(to_jsonb(f) ` + fault + ` ORDER BY id) FROM fault_reports f),
			(SELECT jsonb_agg(to_jsonb(m) ` + mismatch + ` ORDER BY id) FROM payment_mismatches m),
			(SELECT jsonb_agg(to_jsonb(l) ORDER BY id) FROM ledger_entries l),
			(SELECT jsonb_agg(to_jsonb(a) ORDER BY id) FROM alerts a),
			(SELECT jsonb_agg(to_jsonb(a) ORDER BY id) FROM audit_log a))`)
	}
	before := rows("", "", "")
	if err := store.Migrate(ctx, pool, db.Migrations, t0); err != nil {
		t.Fatal(err)
	}
	if got := rows(`- 'operator_ended_at'`, `- 'resolved_by' - 'refund_accepted' - 'resolution_note'`, `- 'checked_at' - 'checked_by' - 'check_note'`); got != before {
		t.Fatalf("existing rows changed:\nbefore %s\nafter  %s", before, got)
	}
	if got := text(`SELECT ((SELECT count(*) FROM rentals WHERE operator_ended_at IS NOT NULL)
		+ (SELECT count(*) FROM fault_reports WHERE num_nonnulls(resolved_at, resolved_by, refund_accepted, resolution_note) > 0)
		+ (SELECT count(*) FROM payment_mismatches WHERE num_nonnulls(checked_at, checked_by, check_note) > 0))::text`); got != "0" {
		t.Fatalf("%s old rows look handled by an operator", got)
	}

	// ---- 고장 신고의 처리: 네 가지를 함께 적거나 모두 비운다 ----
	resolve := `UPDATE fault_reports SET resolved_at = $2, resolved_by = $3, refund_accepted = $4, resolution_note = $5 WHERE rental_id = $1`
	for what, v := range map[string][4]any{
		"a decision without its time":     {nil, "kim", true, "확인"},
		"a decision of nobody":            {t0, nil, true, "확인"},
		"a decision without its answer":   {t0, "kim", nil, "확인"},
		"a decision without a note":       {t0, "kim", true, nil},
		"a time alone":                    {t0, nil, nil, nil},
		"an administrator alone":          {nil, "kim", nil, nil},
		"an answer alone, although false": {nil, nil, false, nil},
		"a note alone":                    {nil, nil, nil, "확인"},
	} {
		mustFail(what, "fault_reports_resolution", resolve, "owed", v[0], v[1], v[2], v[3])
	}
	mustFail("decided before it was reported", "fault_reports_times", resolve, "owed", t0.Add(-time.Second), "kim", false, "확인")
	mustFail("an empty note", "fault_reports_resolution_note_check", resolve, "owed", t0, "kim", false, "")
	mustFail("a note of 201 characters", "fault_reports_resolution_note_check", resolve, "owed", t0, "kim", false, strings.Repeat("가", 201))
	exec(resolve, "owed", t0, "kim", false, strings.Repeat("가", 200)) // 200 characters, not bytes
	exec(resolve, "paid", t0, "kim", true, "체")                       // one character is enough
	if got := text(`SELECT count(*)::text FROM fault_reports WHERE resolved_at IS NULL`); got != "1" {
		t.Fatalf("%s open reports, want the one nobody decided", got)
	}

	// ---- 운영자가 끝낸 이용: 요금을 센 마지막 시각(locked_at)이 있어야 한다 ----
	mustFail("ended by an operator without the end of the fare", "rentals_operator_ended",
		`UPDATE rentals SET operator_ended_at = $1 WHERE id = 'riding'`, t0)
	exec(`UPDATE rentals SET state = 'returning', operator_ended_at = $1, locked_at = $1 WHERE id = 'riding'`, t0)
	mustFail("the end of the fare taken back", "rentals_operator_ended", `UPDATE rentals SET locked_at = NULL WHERE id = 'riding'`)

	// ---- 탄 뒤의 결제 취소 ----
	refund := `UPDATE rentals SET state = 'refunding', refund_reason = $2, refund_requested_at = $3 WHERE id = $1`
	mustFail("an unknown reason", "rentals_refund_reason_check", refund, "paid", "fault", t0)
	for _, reason := range []string{"unlock_failed", "late_approval", "fault_accepted"} {
		exec(refund, "paid", reason, t0)
	}
	mustFail("fault_accepted on a rental that is not refunded", "rentals_refund_shape",
		`UPDATE rentals SET refund_reason = 'fault_accepted', refund_requested_at = $1 WHERE id = 'owed'`, t0)

	// ---- 원장: 이용 건마다 추가 요금의 취소 한 줄, 면제 한 줄 ----
	exec(entry, "paid", "extra_refunded", 600, t0)
	mustFail("the extra fare cancelled twice", "ledger_one_extra_refunded_per_rental", entry, "paid", "extra_refunded", 600, t0)
	exec(entry, "owed", "extra_waived", 600, t0)
	mustFail("the extra fare waived twice", "ledger_one_extra_waived_per_rental", entry, "owed", "extra_waived", 600, t0)
	exec(entry, "paid", "extra_waived", 600, t0) // another rental, beside its cancel
	exec(entry, "owed", "extra_refunded", 600, t0)
	mustFail("an unknown kind", "ledger_entries_kind_check", entry, "owed", "extra_forgiven", 600, t0)
	for _, kind := range []string{"credit_used", "credit_earned", "extra_paid", "prepay_refunded"} { // the kinds from before still fit
		exec(entry, "owed", kind, 100, t0)
	}

	// ---- 확인한 결제 불일치: 시각, 관리자, 내용을 함께 적는다 ----
	check := `UPDATE payment_mismatches SET checked_at = $2, checked_by = $3, check_note = $4 WHERE order_id = $1`
	for what, v := range map[string][3]any{
		"a check without its time": {nil, "kim", "PG에 물어봄"},
		"a check by nobody":        {t0, nil, "PG에 물어봄"},
		"a check without a note":   {t0, "kim", nil},
		"a time alone":             {t0, nil, nil},
		"an administrator alone":   {nil, "kim", nil},
		"a note alone":             {nil, nil, "PG에 물어봄"},
	} {
		mustFail(what, "payment_mismatches_checked", check, "paid", v[0], v[1], v[2])
	}
	mustFail("an empty note", "payment_mismatches_check_note_check", check, "paid", t0, "kim", "")
	mustFail("a note of 201 characters", "payment_mismatches_check_note_check", check, "paid", t0, "kim", strings.Repeat("가", 201))
	exec(check, "paid", t0, "kim", strings.Repeat("가", 200)) // still open
	exec(check, "late", t0, "kim", "확")                      // resolved already

	// ---- 배터리 부족: 자전거만, 끝나지 않은 것은 하나 ----
	mustFail("a low battery of no bike", "alerts_subject", alert, "low_battery", nil, nil, t0, nil)
	mustFail("a low battery of a rental", "alerts_subject", alert, "low_battery", "owed", "B002", t0, nil)
	exec(alert, "low_battery", nil, "B002", t0, nil)
	mustFail("the same low battery twice", "alerts_open", alert, "low_battery", nil, "B002", t0, nil)
	exec(alert, "low_battery", nil, "B001", t0, nil) // another bike
	exec(`UPDATE alerts SET resolved_at = $1 WHERE kind = 'low_battery' AND bike_id = 'B002'`, t0)
	exec(alert, "low_battery", nil, "B002", t0, nil) // low again after a new battery
	mustFail("an unknown kind", "alerts_kind_check", alert, "flat_tire", nil, "B001", t0, nil)

	// 관리자 화면과 대조가 쓰는 인덱스
	for index, want := range map[string]string{
		"rentals_by_created":           "(created_at DESC, id DESC)",
		"rentals_by_bike":              "(bike_id, created_at DESC, id DESC)",
		"rentals_due":                  "(locked_at) WHERE (state = 'due'",
		"fault_reports_by_bike":        "(bike_id) WHERE (resolved_at IS NULL)",
		"fault_reports_resolved":       "(resolved_at) WHERE (resolved_at IS NOT NULL)",
		"payment_mismatches_resolved":  "(resolved_at) WHERE (resolved_at IS NOT NULL)",
		"alerts_resolved":              "(resolved_at) WHERE (resolved_at IS NOT NULL)",
		"ledger_entries_card_recorded": "'extra_refunded'",
		"audit_log_actor":              "(actor, id)",
	} {
		if got := text(`SELECT coalesce(max(indexdef), 'no index') FROM pg_indexes WHERE schemaname = current_schema() AND indexname = $1`, index); !strings.Contains(got, want) {
			t.Errorf("%s: %s, want %s", index, got, want)
		}
	}
}
