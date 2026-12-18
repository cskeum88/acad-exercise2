package db_test

// 0013_user_screens.sql: 제조사가 받은 해제 요청의 시각, 게시한 문서와 동의 기록(추가만), 고장 신고.
// 있던 이용 건은 그대로이고, 해제 요청이 제조사에 닿았는지 모르는 건이 된다.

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

func TestUserScreensMigration(t *testing.T) {
	ctx := context.Background()
	pool := emptySchema(t)
	t0 := testkit.NewClock().Now()
	if err := store.Migrate(ctx, pool, migrationsBefore(t, "migrations/0013_user_screens.sql"), t0); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	text := func(sql string) string {
		t.Helper()
		var s string
		if err := pool.QueryRow(ctx, sql).Scan(&s); err != nil {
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
	notNull := func(what, column, sql string, args ...any) {
		t.Helper()
		_, err := pool.Exec(ctx, sql, args...)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23502" || pgErr.ColumnName != column {
			t.Fatalf("%s: got %v, want %s refused as NULL", what, err, column)
		}
	}

	exec(`INSERT INTO people (id, login_id, name, kind, created_at) VALUES ('p_1', '20260001', '학생', 'student', $1), ('p_2', '20260002', '학생', 'student', $1)`, t0)
	exec(`INSERT INTO bikes (id, name, map_x, map_y, battery_percent) VALUES ('B001', 'a', 0, 0, 90), ('B002', 'b', 0, 0, 90)`)
	exec(`INSERT INTO rentals (id, user_id, bike_id, state, prepay_krw, created_at, payment_deadline, updated_at, fee_rule_version, unlock_requested_at, started_at)
		VALUES ('riding', 'p_1', 'B001', 'in_use', 1000, $1, $1, $1, 1, $1, $1), ('held', 'p_2', 'B002', 'reserved', 1000, $1, $1, $1, 1, NULL, NULL)`, t0)
	before := text(`SELECT jsonb_agg(to_jsonb(r) ORDER BY r.id)::text FROM rentals r`)
	if err := store.Migrate(ctx, pool, db.Migrations, t0); err != nil {
		t.Fatal(err)
	}

	// 있던 이용 건은 새 열(모름) 말고는 그대로다.
	if got := text(`SELECT jsonb_agg(to_jsonb(r) - 'unlock_accepted_at' - 'operator_ended_at' ORDER BY r.id)::text FROM rentals r`); got != before {
		t.Fatalf("existing rentals changed:\nbefore %s\nafter  %s", before, got)
	}
	if got := text(`SELECT count(*)::text FROM rentals WHERE unlock_accepted_at IS NULL`); got != "2" {
		t.Fatalf("%s of 2 old rentals have no accepted unlock request", got)
	}
	// 요청하지 않은 해제를 제조사가 받았을 수는 없다.
	mustFail("accepted without a request", "rentals_unlock_accepted", `UPDATE rentals SET unlock_accepted_at = $1 WHERE id = 'held'`, t0)
	exec(`UPDATE rentals SET unlock_accepted_at = $1 WHERE id = 'riding'`, t0)
	mustFail("the request taken back", "rentals_unlock_accepted", `UPDATE rentals SET unlock_requested_at = NULL WHERE id = 'riding'`)
	if got := text(`SELECT indexdef FROM pg_indexes WHERE schemaname = current_schema() AND indexname = 'rentals_by_user'`); !strings.Contains(got, "(user_id, created_at DESC, id DESC)") {
		t.Errorf("rentals_by_user: %s", got)
	}

	// ---- 게시한 문서 ----
	document := `INSERT INTO legal_documents (kind, version, title, body, consent_required, draft, published_at) VALUES ($1, $2, $3, $4, $5, $6, $7)`
	for _, kind := range []string{"terms", "privacy_consent", "privacy_policy", "business"} {
		exec(document, kind, "v1", "제목", "본문", true, false, t0)
	}
	exec(document, "terms", "v2", "제목", "본문", true, false, t0)
	mustFail("an unknown kind", "legal_documents_kind_check", document, "marketing", "v1", "제목", "본문", true, false, t0)
	mustFail("an empty version", "legal_documents_version_check", document, "terms", "", "제목", "본문", true, false, t0)
	mustFail("an empty title", "legal_documents_title_check", document, "terms", "v3", "", "본문", true, false, t0)
	mustFail("an empty body", "legal_documents_body_check", document, "terms", "v3", "제목", "", true, false, t0)
	mustFail("a version twice", "legal_documents_pkey", document, "terms", "v1", "다른 제목", "본문", true, false, t0)
	notNull("consent_required not known", "consent_required", document, "terms", "v3", "제목", "본문", nil, false, t0)
	notNull("draft not known", "draft", document, "terms", "v3", "제목", "본문", true, nil, t0)
	notNull("published at no time", "published_at", document, "terms", "v3", "제목", "본문", true, false, nil)

	// ---- 동의 ----
	consent := `INSERT INTO consents (person_id, kind, version, agreed_at) VALUES ($1, $2, $3, $4)`
	exec(consent, "p_1", "terms", "v1", t0)
	exec(consent, "p_1", "terms", "v2", t0)           // a newer version of the same document
	exec(consent, "p_2", "terms", "v1", t0)           // another person
	exec(consent, "p_1", "privacy_consent", "v1", t0) // another document
	mustFail("a consent twice", "consents_pkey", consent, "p_1", "terms", "v1", t0.Add(time.Hour))
	mustFail("a consent of nobody", "consents_person_id_fkey", consent, "p_9", "terms", "v1", t0)
	mustFail("a consent to a version nobody published", "consents_kind_version_fkey", consent, "p_2", "privacy_consent", "v2", t0)
	notNull("a consent without its time", "agreed_at", consent, "p_2", "terms", "v2", nil)
	// 동의한 사람의 행은 지울 수 없다. 개인정보 파기는 학번·이름만 비운다.
	exec(`INSERT INTO people (id, login_id, name, kind, created_at) VALUES ('p_3', '20260003', '학생', 'student', $1)`, t0)
	exec(consent, "p_3", "terms", "v1", t0)
	mustFail("a person who agreed is deleted", "consents_person_id_fkey", `DELETE FROM people WHERE id = 'p_3'`)
	exec(`UPDATE people SET login_id = NULL, name = NULL, erased_at = $1 WHERE id = 'p_3'`, t0)

	// 추가만 한다: 한 줄이라도 고치거나 지울 수 없다.
	records := `SELECT (SELECT json_agg(d ORDER BY kind, version)::text FROM legal_documents d) || (SELECT json_agg(c ORDER BY person_id, kind, version)::text FROM consents c)`
	stored := text(records)
	for table, changes := range map[string][]string{
		"legal_documents": {
			`UPDATE legal_documents SET body = '다른 본문' WHERE kind = 'terms' AND version = 'v1'`,
			`UPDATE legal_documents SET draft = true WHERE kind = 'business'`,
			`DELETE FROM legal_documents WHERE kind = 'business'`, // nobody refers to it
			`TRUNCATE legal_documents, consents`,                  // consents refer to it, so never alone
		},
		"consents": {
			`UPDATE consents SET agreed_at = agreed_at - interval '1 day' WHERE person_id = 'p_1'`,
			`UPDATE consents SET person_id = 'p_2' WHERE version = 'v2'`,
			`DELETE FROM consents WHERE person_id = 'p_1'`,
			`TRUNCATE consents`,
		},
	} {
		for _, sql := range changes {
			_, err := pool.Exec(ctx, sql)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Message != table+" is append-only" {
				t.Errorf("%s: got %v, want it refused as append-only", sql, err)
			}
		}
	}
	if got := text(records); got != stored {
		t.Fatalf("append-only records changed:\nbefore %s\nafter  %s", stored, got)
	}

	// ---- 고장 신고 ----
	report := `INSERT INTO fault_reports (rental_id, bike_id, kind, note, reported_at) VALUES ($1, $2, $3, $4, $5)`
	for _, kind := range []string{"tire", "brake", "chain", "lock"} {
		exec(report, "riding", "B001", kind, nil, t0)
	}
	mustFail("the same kind twice", "fault_reports_once", report, "riding", "B001", "tire", "또", t0)
	exec(report, "held", "B002", "tire", strings.Repeat("가", 200), t0) // 200 characters, not bytes
	mustFail("a note of 201 characters", "fault_reports_note_check", report, "held", "B002", "brake", strings.Repeat("가", 201), t0)
	mustFail("an empty note", "fault_reports_note_check", report, "held", "B002", "brake", "", t0)
	mustFail("another fault without a note", "fault_reports_other_has_note", report, "riding", "B001", "other", nil, t0)
	exec(report, "riding", "B001", "other", "소리가 나요", t0)
	mustFail("an unknown kind", "fault_reports_kind_check", report, "held", "B002", "rain", nil, t0)
	mustFail("an unknown rental", "fault_reports_rental_id_fkey", report, "nobody", "B001", "tire", nil, t0)
	mustFail("an unknown bike", "fault_reports_bike_id_fkey", report, "held", "B999", "chain", nil, t0)
	notNull("a report without its time", "reported_at", report, "held", "B002", "chain", nil, nil)
	// 누가 어떻게 처리했는지는 0014부터 함께 적는다.
	handled := `UPDATE fault_reports SET resolved_at = $1, resolved_by = 'kim', refund_accepted = false, resolution_note = '확인' WHERE rental_id = 'held'`
	mustFail("handled before it was reported", "fault_reports_times", handled, t0.Add(-time.Second))
	exec(handled, t0) // a report may be handled, unlike a consent
	if got := text(`SELECT indexdef FROM pg_indexes WHERE schemaname = current_schema() AND indexname = 'fault_reports_open'`); !strings.Contains(got, "(reported_at) WHERE (resolved_at IS NULL)") {
		t.Errorf("fault_reports_open: %s", got)
	}
}
