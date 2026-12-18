package db_test

// 0012_alerts.sql: 이상 상황 표(종류마다 정해진 대상, 끝나지 않은 같은 상황은 하나)와 자전거의 제조사 잠금 상태.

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

func TestAlertsMigration(t *testing.T) {
	ctx := context.Background()
	pool := emptySchema(t)
	t0 := testkit.NewClock().Now()
	if err := store.Migrate(ctx, pool, migrationsBefore(t, "migrations/0012_alerts.sql"), t0); err != nil {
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
		VALUES ('r_1', 'p_1', 'B001', 'in_use', 1000, $1, $1, $1, 1)`, t0)
	if err := store.Migrate(ctx, pool, db.Migrations, t0); err != nil {
		t.Fatal(err)
	}

	// 있던 자전거는 잠긴 것으로 본다: 제조사가 알려 주기 전에는 이상 상황이 아니다.
	var locked bool
	if err := pool.QueryRow(ctx, `SELECT reported_locked FROM bikes WHERE id = 'B001'`).Scan(&locked); err != nil || !locked {
		t.Fatalf("an old bike counts as open (%v)", err)
	}

	insert := `INSERT INTO alerts (kind, rental_id, bike_id, detail, detected_at) VALUES ($1, $2, $3, 'x', $4)`
	mustFail := func(what, constraint, sql string, args ...any) {
		t.Helper()
		_, err := pool.Exec(ctx, sql, args...)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.ConstraintName != constraint {
			t.Fatalf("%s: got %v, want a %s violation", what, err, constraint)
		}
	}
	mustFail("an unknown kind", "alerts_kind_check", insert, "rain", nil, nil, t0)
	// 종류마다 대상이 정해져 있다: 연동 장애는 없음, 열린 자전거는 자전거만, 나머지는 이용 건과 자전거.
	for _, kind := range []string{"vendor_down", "pg_down"} {
		mustFail(kind+" of a bike", "alerts_subject", insert, kind, nil, "B001", t0)
		mustFail(kind+" of a rental", "alerts_subject", insert, kind, "r_1", "B001", t0)
		exec(insert, kind, nil, nil, t0)
		mustFail("a second open "+kind, "alerts_open", insert, kind, nil, nil, t0)
	}
	mustFail("an open bike without its number", "alerts_subject", insert, "open_without_ride", nil, nil, t0)
	mustFail("an open bike with a rental", "alerts_subject", insert, "open_without_ride", "r_1", "B001", t0)
	exec(insert, "open_without_ride", nil, "B001", t0)
	for _, kind := range []string{"long_ride", "unlock_unknown", "refund_failed"} {
		mustFail(kind+" without its rental", "alerts_subject", insert, kind, nil, "B001", t0)
		mustFail(kind+" without its bike", "alerts_subject", insert, kind, "r_1", nil, t0)
		exec(insert, kind, "r_1", "B001", t0) // different situations of one rental may be open together
		mustFail("a second open "+kind, "alerts_open", insert, kind, "r_1", "B001", t0)
	}
	mustFail("an unknown rental", "alerts_rental_id_fkey", insert, "long_ride", "r_9", "B001", t0)

	mustFail("over before it was found", "alerts_times", `UPDATE alerts SET resolved_at = $1 WHERE kind = 'pg_down'`, t0.Add(-time.Second))
	exec(`UPDATE alerts SET resolved_at = $1 WHERE kind = 'pg_down'`, t0)
	exec(insert, "pg_down", nil, nil, t0.Add(time.Hour)) // it may happen again
}
