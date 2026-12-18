package db_test

// 0004_people.sql: 개인정보(people)와 거래 기록(rentals, ledger_entries)을 나누고,
// 학번이 user_id에 들어 있던 기존 개발 데이터를 사람 id로 바꾼다.

import (
	"context"
	"errors"
	"io/fs"
	"regexp"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"campusmobility/db"
	"campusmobility/internal/shared/store"
	"campusmobility/internal/testkit"
)

const peopleMigration = "migrations/0004_people.sql"

// emptySchema returns a pool on a new schema with no migrations applied,
// next to the per-test schema testkit made (and drops it afterwards).
func emptySchema(t *testing.T) *pgxpool.Pool {
	t.Helper()
	ctx := context.Background()
	base := testkit.DB(t)
	var schema string
	if err := base.QueryRow(ctx, `SELECT current_schema()`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	legacy := schema + "_legacy"
	if _, err := base.Exec(ctx, `CREATE SCHEMA `+legacy); err != nil {
		t.Fatal(err)
	}
	cfg := base.Config()
	cfg.ConnConfig.RuntimeParams["search_path"] = legacy
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Close()
		_, _ = base.Exec(context.Background(), `DROP SCHEMA `+legacy+` CASCADE`)
	})
	return pool
}

// migrationsBefore holds the migrations that come before name.
func migrationsBefore(t *testing.T, name string) fs.FS {
	t.Helper()
	files, err := fs.Glob(db.Migrations, "migrations/*.sql")
	if err != nil {
		t.Fatal(err)
	}
	out := fstest.MapFS{}
	for _, f := range files {
		if f >= name {
			continue
		}
		b, err := fs.ReadFile(db.Migrations, f)
		if err != nil {
			t.Fatal(err)
		}
		out[f] = &fstest.MapFile{Data: b}
	}
	return out
}

func TestPeopleMigrationConvertsLegacyRows(t *testing.T) {
	ctx := context.Background()
	pool := emptySchema(t)
	clk := testkit.NewClock()
	t0 := clk.Now()
	if err := store.Migrate(ctx, pool, migrationsBefore(t, peopleMigration), t0); err != nil {
		t.Fatal(err)
	}

	// Development data from before 0004: rentals and sessions keyed by 학번·교번.
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec(`INSERT INTO bikes (id, name, map_x, map_y, battery_percent) VALUES
		('B001', '정문 1', 1, 1, 90), ('B002', '정문 2', 2, 2, 90), ('B003', '도서관 1', 3, 3, 90)`)
	insertRental := `INSERT INTO rentals (id, user_id, bike_id, state, prepay_krw, created_at, payment_deadline, updated_at)
		VALUES ($1, $2, $3, $4, 1000, $5, $5, $5)`
	exec(insertRental, "r1", "20260001", "B001", "settled", t0.Add(-2*time.Hour))
	exec(insertRental, "r2", "20260001", "B002", "cancelled", t0.Add(-time.Hour))
	exec(insertRental, "r3", "S2026001", "B003", "in_use", t0.Add(-30*time.Minute))
	exec(`INSERT INTO ledger_entries (rental_id, kind, amount_krw, pg_approval_no, recorded_at)
		VALUES ('r1', 'prepay_approved', 1000, 'A-1', $1)`, t0.Add(-2*time.Hour))
	exec(`INSERT INTO sessions (token_hash, user_id, user_name, created_at, expires_at)
		VALUES ('h1', '20260001', '학생 A', $1, $2)`, t0, t0.Add(time.Hour))
	ledger := func() string {
		var s string
		if err := pool.QueryRow(ctx, `SELECT json_agg(l ORDER BY l.id)::text FROM ledger_entries l`).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	ledgerBefore := ledger()

	if err := store.Migrate(ctx, pool, db.Migrations, t0); err != nil {
		t.Fatal(err)
	}

	type person struct {
		id, name, kind string
		created        time.Time
		lastLogin      *time.Time
	}
	people := map[string]person{}
	rows, err := pool.Query(ctx, `SELECT id, login_id, name, kind, created_at, last_login_at FROM people`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var p person
		var loginID string
		if err := rows.Scan(&p.id, &loginID, &p.name, &p.kind, &p.created, &p.lastLogin); err != nil {
			t.Fatal(err)
		}
		people[loginID] = p
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	student, staff := people["20260001"], people["S2026001"]
	if len(people) != 2 || student.id == "" || staff.id == "" {
		t.Fatalf("people = %+v, want one per distinct 학번", people)
	}
	idPattern := regexp.MustCompile(`^p_[0-9a-f]{16}$`)
	if !idPattern.MatchString(student.id) || !idPattern.MatchString(staff.id) || student.id == staff.id {
		t.Fatalf("person ids: %q %q", student.id, staff.id)
	}
	if student.kind != "student" || student.name != "20260001" || !student.created.Equal(t0.Add(-2*time.Hour)) || student.lastLogin != nil {
		t.Fatalf("student: %+v", student)
	}
	if staff.kind != "staff" || staff.name != "S2026001" || !staff.created.Equal(t0.Add(-30*time.Minute)) {
		t.Fatalf("staff: %+v", staff)
	}

	for rental, want := range map[string]string{"r1": student.id, "r2": student.id, "r3": staff.id} {
		var got string
		if err := pool.QueryRow(ctx, `SELECT user_id FROM rentals WHERE id = $1`, rental).Scan(&got); err != nil || got != want {
			t.Fatalf("rental %s user_id = %q (%v), want %q", rental, got, err, want)
		}
	}
	if got := ledger(); got != ledgerBefore {
		t.Fatalf("ledger changed:\nbefore %s\nafter  %s", ledgerBefore, got)
	}

	var sessions, nameColumns int
	if err := pool.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM sessions),
		(SELECT count(*) FROM information_schema.columns
		  WHERE table_schema = current_schema() AND table_name = 'sessions' AND column_name = 'user_name')`).
		Scan(&sessions, &nameColumns); err != nil {
		t.Fatal(err)
	}
	if sessions != 0 || nameColumns != 0 {
		t.Fatalf("sessions left %d, user_name columns %d", sessions, nameColumns)
	}

	// The new rules hold on the converted data.
	mustFail := func(what, constraint, sql string, args ...any) {
		t.Helper()
		_, err := pool.Exec(ctx, sql, args...)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.ConstraintName != constraint {
			t.Fatalf("%s: got %v, want a %s violation", what, err, constraint)
		}
	}
	// Rentals made from now on carry their fee rule version (0007_fee_rules.sql).
	insertPinned := `INSERT INTO rentals (id, user_id, bike_id, state, prepay_krw, fee_rule_version, created_at, payment_deadline, updated_at)
		VALUES ($1, $2, $3, $4, 1000, 1, $5, $5, $5)`
	mustFail("a rental for a 학번 instead of a person id", "rentals_user_id_fkey",
		insertPinned, "r4", "20260002", "B001", "payment_pending", t0)
	mustFail("a second active rental for the person", "rentals_one_unsettled_per_user",
		insertPinned, "r5", staff.id, "B001", "payment_pending", t0)
	mustFail("deleting a person with transaction records", "rentals_user_id_fkey",
		`DELETE FROM people WHERE id = $1`, student.id)
	mustFail("dropping the name without erasing", "people_erased_shape",
		`UPDATE people SET name = NULL WHERE id = $1`, student.id)
	mustFail("erasing but keeping the 학번", "people_erased_shape",
		`UPDATE people SET name = NULL, erased_at = $2 WHERE id = $1`, student.id, t0)
	mustFail("a second person with the same 학번", "people_login_id",
		`INSERT INTO people (id, login_id, name, kind, created_at) VALUES ('p_dup', '20260001', 'x', 'student', $1)`, t0)
	mustFail("an unknown kind", "people_kind_check",
		`INSERT INTO people (id, login_id, name, kind, created_at) VALUES ('p_kind', '20260009', 'x', 'visitor', $1)`, t0)

	// Erasing frees the 학번 for a new person and keeps the records pointing at the old id.
	exec(`UPDATE people SET login_id = NULL, name = NULL, erased_at = $2 WHERE id = $1`, student.id, t0)
	exec(`INSERT INTO people (id, login_id, name, kind, created_at) VALUES ('p_new', '20260001', '학생 A', 'student', $1)`, t0)
	var stillOld int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM rentals WHERE user_id = $1`, student.id).Scan(&stillOld); err != nil || stillOld != 2 {
		t.Fatalf("rentals of the erased person = %d (%v), want 2", stillOld, err)
	}
}
