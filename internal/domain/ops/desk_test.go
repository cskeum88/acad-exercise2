package ops_test

// 운영자의 일 (8-4단계, F21·F24·F25·F27): 자전거 현황의 배터리 부족과 고장 신고, 처리할 일의 개수, 이상 상황, 요금 규칙.
// 이용 건의 상태를 바꾸는 일(이용 종료, 신고 처리, 결제 취소)은 test/skeleton 에서 확인한다.

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"campusmobility/internal/domain/account"
	"campusmobility/internal/domain/billing"
	"campusmobility/internal/domain/ops"
	"campusmobility/internal/domain/rental"
	"campusmobility/internal/shared/feerule"
)

// desk connects the modules that need no rental module.
func (f *fixture) desk(rules *feerule.Watcher) *ops.Service {
	f.t.Helper()
	return f.ops.Connect(ops.Modules{
		Billing:  billing.New(f.pool, nil, slog.New(slog.DiscardHandler)),
		Accounts: account.New(nil, f.pool, f.clock, time.Hour),
		FeeRules: rules,
	})
}

func (f *fixture) bike(id string) ops.Bike {
	f.t.Helper()
	bikes, _, err := f.ops.Bikes(f.ctx)
	if err != nil {
		f.t.Fatal(err)
	}
	i := slices.IndexFunc(bikes, func(b ops.Bike) bool { return b.ID == id })
	if i < 0 {
		f.t.Fatalf("no bike %s", id)
	}
	return bikes[i]
}

// fault inserts a report of a rental; resolved: an operator decided it.
func (f *fixture) fault(rentalID, bikeID, kind string, reportedAt time.Time, resolved bool) {
	f.t.Helper()
	f.exec(`INSERT INTO fault_reports (rental_id, bike_id, kind, note, reported_at) VALUES ($1, $2, $3, 'x', $4)`, rentalID, bikeID, kind, reportedAt)
	if resolved {
		f.exec(`UPDATE fault_reports SET resolved_at = reported_at, resolved_by = 'kim', refund_accepted = false, resolution_note = '확인'
			WHERE rental_id = $1 AND kind = $2`, rentalID, kind)
	}
}

// 배터리 부족은 20% 이하. 표시만 하고 이용할 수 있는 상태는 그대로다.
func TestBatteryLow(t *testing.T) {
	f := newFixture(t)
	for percent, low := range map[int]bool{0: true, 19: true, 20: true, 21: false, 100: false} {
		id := fmt.Sprintf("B%d", percent)
		f.exec(`INSERT INTO bikes (id, name, map_x, map_y, battery_percent) VALUES ($1, $1, 0, 0, $2)`, id, percent)
		if b := f.bike(id); b.BatteryLow != low || b.BatteryPercent != percent || b.Status != ops.StatusAvailable {
			t.Errorf("%d%%: low %v status %s, want low %v and available", percent, b.BatteryLow, b.Status, low)
		}
	}
	if rental.LowBatteryPercent != 20 {
		t.Errorf("the alert starts at %d%%, want 20%%", rental.LowBatteryPercent)
	}
}

// 자전거마다 처리하지 않은 신고의 종류를 먼저 신고된 것부터. 여러 이용 건의 같은 종류는 한 번만, 처리한 신고는 뺀다.
func TestOpenFaultsOfABike(t *testing.T) {
	f := newFixture(t)
	f.exec(`INSERT INTO bikes (id, name, map_x, map_y, battery_percent) VALUES ('B1', 'a', 0, 0, 90), ('B2', 'b', 0, 0, 90)`)
	for _, id := range []string{"R1", "R2", "R3"} {
		f.insertRental(id, "B1", "settled")
	}
	f.insertRental("R4", "B2", "settled")
	want := func(when, bike string, kinds ...string) {
		t.Helper()
		if b := f.bike(bike); !slices.Equal(b.OpenFaults, kinds) || b.Suspended || b.Status != ops.StatusAvailable {
			t.Errorf("%s: %s faults %v suspended %v, want %v", when, bike, b.OpenFaults, b.Suspended, kinds)
		}
	}
	want("no report", "B1")
	t0 := f.clock.Now()
	f.fault("R1", "B1", "tire", t0, false)
	f.fault("R1", "B1", "brake", t0, true)
	f.fault("R2", "B1", "lock", t0, false)
	f.fault("R2", "B1", "chain", t0, true)
	f.fault("R3", "B1", "tire", t0, false) // again, by the next rider
	f.fault("R3", "B1", "chain", t0, false)
	f.fault("R4", "B2", "other", t0, false) // another bike
	want("three kinds", "B1", "tire", "lock", "chain")
	want("another bike", "B2", "other")

	// 한 사람의 신고를 처리해도 같은 종류의 다른 신고가 남아 있으면 남는다.
	resolve := `UPDATE fault_reports SET resolved_at = reported_at, resolved_by = 'kim', refund_accepted = true, resolution_note = '확인' WHERE rental_id = $1`
	f.exec(resolve, "R1")
	want("the first tire report resolved", "B1", "lock", "tire", "chain")
	if b, err := f.ops.Suspend(f.ctx, "kim", "B1", "수리"); err != nil || !slices.Equal(b.OpenFaults, []string{"lock", "tire", "chain"}) {
		t.Errorf("the answer to a suspension: %v %v", b.OpenFaults, err)
	}
	if b, err := f.ops.Resume(f.ctx, "B1", "수리 끝"); err != nil || len(b.OpenFaults) != 3 { // resuming decides no report
		t.Errorf("the answer to a resumption: %v %v", b.OpenFaults, err)
	}
	f.exec(resolve, "R2")
	f.exec(resolve, "R3")
	want("every report resolved", "B1")
	want("another bike", "B2", "other")
}

// 메뉴의 개수: 처리하지 않은 신고, 지금 있는 이상 상황, 아무도 확인하지 않은 결제 불일치, 미수금, 요금 규칙 파일의 문제.
func TestAttention(t *testing.T) {
	f := newFixture(t)
	path := filepath.Join(t.TempDir(), "fee-rules.json")
	rules := feerule.NewWatcher(f.pool, f.clock, slog.New(slog.DiscardHandler), path, 0)
	desk := f.desk(rules)
	want := func(when string, n ops.Attention) {
		t.Helper()
		if got, err := desk.Attention(f.ctx); err != nil || got != n {
			t.Fatalf("%s: %+v %v, want %+v", when, got, err, n)
		}
	}
	want("nothing to do", ops.Attention{})

	t0 := f.clock.Now()
	f.exec(`INSERT INTO bikes (id, name, map_x, map_y, battery_percent) VALUES ('B1', 'a', 0, 0, 90)`)
	for id, state := range map[string]string{"R1": "due", "R2": "due", "R3": "due", "R4": "due", "R5": "settled"} {
		f.insertRental(id, "B1", state)
	}
	f.fault("R1", "B1", "tire", t0, false)
	f.fault("R1", "B1", "chain", t0, false)
	f.fault("R2", "B1", "tire", t0, false)
	f.fault("R2", "B1", "lock", t0, true)
	alert := `INSERT INTO alerts (kind, bike_id, detail, detected_at, resolved_at) VALUES ($1, $2, 'x', $3, $4)`
	f.exec(alert, "low_battery", "B1", t0, nil)
	f.exec(alert, "pg_down", nil, t0, nil)
	f.exec(alert, "vendor_down", nil, t0, t0)
	mismatch := `INSERT INTO payment_mismatches (order_id, kind, detail, first_seen_at, last_seen_at, resolved_at) VALUES ($1, 'pg_only', 'x', $2, $2, $3)`
	f.exec(mismatch, "new", t0, nil)
	f.exec(mismatch, "checked", t0, nil)
	f.exec(mismatch, "resolved", t0, t0)
	want("one of each kind and more", ops.Attention{OpenFaults: 3, OpenAlerts: 2, UncheckedMismatches: 2, UnpaidRentals: 4})

	// 확인한 불일치는 열려 있어도 세지 않는다.
	open, _, err := desk.Mismatches(f.ctx)
	if err != nil || len(open) != 2 || open[1].OrderID != "checked" {
		t.Fatalf("open mismatches %+v %v", open, err)
	}
	if _, err := desk.CheckMismatch(f.ctx, "kim", open[1].ID, "PG에 문의함"); err != nil {
		t.Fatal(err)
	}
	want("one mismatch checked", ops.Attention{OpenFaults: 3, OpenAlerts: 2, UncheckedMismatches: 1, UnpaidRentals: 4})

	if _, err := rules.Poll(f.ctx); err != nil { // there is no file
		t.Fatal(err)
	}
	want("no fee rule file", ops.Attention{OpenFaults: 3, OpenAlerts: 2, UncheckedMismatches: 1, UnpaidRentals: 4, FeeRuleProblem: true})
	f.desk(nil)
	want("no file configured", ops.Attention{OpenFaults: 3, OpenAlerts: 2, UncheckedMismatches: 1, UnpaidRentals: 4})
}

// 확인 내용은 1~200자이고 앞뒤 빈칸은 뺀다. 시각은 시계에서 얻는다.
func TestCheckMismatchNote(t *testing.T) {
	f := newFixture(t)
	desk := f.desk(nil)
	f.exec(`INSERT INTO payment_mismatches (id, order_id, kind, detail, first_seen_at, last_seen_at) VALUES (7, 'o', 'pg_only', 'x', $1, $1)`, f.clock.Now())
	for _, note := range []string{"", " \n", strings.Repeat("가", 201)} {
		if _, err := desk.CheckMismatch(f.ctx, "kim", 7, note); !errors.Is(err, ops.ErrReasonRequired) {
			t.Errorf("a note of %d characters: %v", len([]rune(note)), err)
		}
	}
	if _, err := desk.CheckMismatch(f.ctx, "kim", 8, "확인"); !errors.Is(err, ops.ErrMismatchNotFound) {
		t.Errorf("unknown mismatch: %v", err)
	}
	f.clock.Advance(time.Minute)
	m, err := desk.CheckMismatch(f.ctx, "kim", 7, "  "+strings.Repeat("가", 200)+"  ")
	if err != nil || m.CheckNote != strings.Repeat("가", 200) || m.CheckedBy != "kim" || !m.CheckedAt.Equal(f.clock.Now()) || m.ResolvedAt != nil {
		t.Errorf("checked: %+v %v", m, err)
	}
}

// 사유가 없으면 이용 건을 보기 전에 거절한다 (여기에는 대여 모듈이 없다).
func TestDeskNeedsAReason(t *testing.T) {
	f := newFixture(t)
	desk := f.desk(nil)
	for _, reason := range []string{"", "   ", strings.Repeat("가", 201)} {
		if _, err := desk.EndRide(f.ctx, "kim", "R1", reason, nil); !errors.Is(err, ops.ErrReasonRequired) {
			t.Errorf("end a ride with %d characters: %v", len([]rune(reason)), err)
		}
		if _, err := desk.ResolveFault(f.ctx, "kim", 1, true, reason); !errors.Is(err, ops.ErrReasonRequired) {
			t.Errorf("resolve a fault with %d characters: %v", len([]rune(reason)), err)
		}
	}
}

// 지금 있는 이상 상황은 오래된 것부터 모두, 끝난 것은 최근에 끝난 것부터 50건.
func TestAlertsSplit(t *testing.T) {
	f := newFixture(t)
	desk := f.desk(nil)
	if open, resolved, err := desk.Alerts(f.ctx); err != nil || len(open)+len(resolved) != 0 {
		t.Fatalf("no alerts yet: %v %v %v", open, resolved, err)
	}
	t0 := f.clock.Now()
	f.exec(`INSERT INTO bikes (id, name, map_x, map_y, battery_percent) VALUES ('B1', 'a', 0, 0, 15)`)
	f.insertRental("R1", "B1", "in_use")
	insert := `INSERT INTO alerts (kind, rental_id, bike_id, detail, detected_at, resolved_at) VALUES ($1, $2, $3, $4, $5, $6)`
	f.exec(insert, "vendor_down", nil, nil, "제조사", t0, t0.Add(2*time.Hour))
	f.exec(insert, "low_battery", nil, "B1", "배터리", t0.Add(time.Minute), nil)
	f.exec(insert, "pg_down", nil, nil, "PG", t0.Add(2*time.Minute), t0.Add(3*time.Hour))
	f.exec(insert, "long_ride", "R1", "B1", "미반납", t0.Add(3*time.Minute), nil)
	f.exec(insert, "vendor_down", nil, nil, "제조사 다시", t0.Add(4*time.Minute), nil)

	open, resolved, err := desk.Alerts(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	line := func(a ops.Alert) string {
		s := fmt.Sprintf("%s rental=%s bike=%s %s +%s", a.Kind, a.RentalID, a.BikeID, a.Detail, a.DetectedAt.Sub(t0))
		if a.ResolvedAt != nil {
			s += " ended +" + a.ResolvedAt.Sub(t0).String()
		}
		return s
	}
	lines := func(alerts []ops.Alert) (out []string) {
		for _, a := range alerts {
			out = append(out, line(a))
		}
		return out
	}
	if got, want := lines(open), []string{
		"low_battery rental= bike=B1 배터리 +1m0s",
		"long_ride rental=R1 bike=B1 미반납 +3m0s",
		"vendor_down rental= bike= 제조사 다시 +4m0s",
	}; !slices.Equal(got, want) {
		t.Errorf("open:\ngot  %q\nwant %q", got, want)
	}
	if got, want := lines(resolved), []string{
		"pg_down rental= bike= PG +2m0s ended +3h0m0s",
		"vendor_down rental= bike= 제조사 +0s ended +2h0m0s",
	}; !slices.Equal(got, want) {
		t.Errorf("resolved:\ngot  %q\nwant %q", got, want)
	}

	f.exec(`INSERT INTO alerts (kind, detail, detected_at, resolved_at)
		SELECT 'pg_down', 'n' || n, $1, $1::timestamptz + n * interval '1 day' FROM generate_series(1, 60) n`, t0)
	_, resolved, err = desk.Alerts(f.ctx)
	if err != nil || len(resolved) != 50 || resolved[0].Detail != "n60" || resolved[49].Detail != "n11" {
		t.Fatalf("%d ended alerts (%v), want the latest 50", len(resolved), err)
	}
}

// 요금 규칙 화면: 지금 쓰는 규칙, 파일의 문제, 이력과 오류. 파일을 쓰지 않으면 문제가 없다.
func TestFeeRulesView(t *testing.T) {
	f := newFixture(t)
	got, err := f.desk(nil).FeeRules(f.ctx)
	if err != nil || got.Current.Number != 1 || got.Current.Bike != feerule.Default() || got.Problem != "" || len(got.Versions) != 1 || len(got.Errors) != 0 {
		t.Fatalf("without a file: %+v %v", got, err)
	}

	path := filepath.Join(t.TempDir(), "fee-rules.json")
	rules := feerule.NewWatcher(f.pool, f.clock, slog.New(slog.DiscardHandler), path, 0)
	desk := f.desk(rules)
	save := func(baseKrw int) {
		t.Helper()
		content := fmt.Sprintf(`{"bike": {"baseMinutes": 30, "baseKrw": %d, "unitMinutes": 10, "unitKrw": 300, "maxKrw": 20000, "holdMinutes": 5}}`, baseKrw)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := rules.Poll(f.ctx); err != nil {
			t.Fatal(err)
		}
	}
	f.clock.Advance(time.Minute)
	save(1200)
	f.clock.Advance(time.Minute)
	save(0)
	got, err = desk.FeeRules(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	const problem = "bike.baseKrw: 100원 이상 50,000원 이하여야 합니다 (지금 0)"
	if got.Current.Number != 2 || got.Current.Bike.BaseKRW != 1200 || got.Problem != problem { // the wrong file is not in use
		t.Errorf("current %+v problem %q", got.Current, got.Problem)
	}
	if len(got.Versions) != 2 || got.Versions[0].Number != 2 || got.Versions[1].Number != 1 {
		t.Errorf("versions %+v", got.Versions)
	}
	if len(got.Errors) != 1 || got.Errors[0].Message != problem || !got.Errors[0].At.Equal(f.clock.Now()) {
		t.Errorf("errors %+v", got.Errors)
	}

	// 오래된 이력은 20건까지만 보인다.
	for i := range 20 {
		save(1300 + 10*i)
	}
	if got, err = desk.FeeRules(f.ctx); err != nil || got.Problem != "" || got.Current.Number != 22 || len(got.Versions) != 20 || got.Versions[19].Number != 3 || len(got.Errors) != 1 {
		t.Errorf("after 20 changes: current %d problem %q, %d versions %v", got.Current.Number, got.Problem, len(got.Versions), err)
	}
}

// 계정 모듈이 모르는 사람은 운영 모듈의 거절이 된다 (관리자 리스너는 한 가지 거절만 안다).
func TestPersonRefusals(t *testing.T) {
	f := newFixture(t)
	desk := f.desk(nil)
	f.exec(`INSERT INTO people (id, login_id, name, kind, created_at) VALUES ('p_1', '20260001', '학생 A', 'student', $1)`, f.clock.Now())
	if id, err := desk.PersonID(f.ctx, "20260001"); err != nil || id != "p_1" {
		t.Errorf("PersonID: %q %v", id, err)
	}
	if u, erased, err := desk.Person(f.ctx, "p_1"); err != nil || erased || u.Name != "학생 A" {
		t.Errorf("Person: %+v %v %v", u, erased, err)
	}
	if _, err := desk.PersonID(f.ctx, "20260002"); err != ops.ErrPersonNotFound {
		t.Errorf("unknown 학번: %v", err)
	}
	if _, _, err := desk.Person(f.ctx, "p_2"); err != ops.ErrPersonNotFound {
		t.Errorf("unknown person: %v", err)
	}
}
