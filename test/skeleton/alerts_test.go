package skeleton_test

// 8-2단계 이상 상황 기록 (docs/implementation-plan.md 2장, F39, S14). 화면은 8-4단계라 표를 직접 읽는다.

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"campusmobility/internal/domain/rental"
	"campusmobility/internal/shared/feerule"
	"campusmobility/internal/wiring"
)

// ---- helpers ----

type alertRow struct {
	kind            rental.AlertKind
	rentalID        string
	bikeID          string
	detail          string
	detected, ended time.Time // ended zero: still open
}

func (e *env) alerts(where string) []alertRow {
	e.t.Helper()
	rows, err := e.pool.Query(context.Background(), `SELECT kind, coalesce(rental_id, ''), coalesce(bike_id, ''), detail, detected_at,
		coalesce(resolved_at, '0001-01-01 00:00:00+00') FROM alerts WHERE `+where+` ORDER BY id`)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var out []alertRow
	for rows.Next() {
		var a alertRow
		if err := rows.Scan(&a.kind, &a.rentalID, &a.bikeID, &a.detail, &a.detected, &a.ended); err != nil {
			e.t.Fatal(err)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		e.t.Fatal(err)
	}
	return out
}

func (e *env) openAlerts() []alertRow { e.t.Helper(); return e.alerts("resolved_at IS NULL") }

// wantAlert checks that exactly one alert is open, and which.
func (e *env) wantAlert(kind rental.AlertKind, rentalID, bikeID string) alertRow {
	e.t.Helper()
	open := e.openAlerts()
	if len(open) != 1 || open[0].kind != kind || open[0].rentalID != rentalID || open[0].bikeID != bikeID || open[0].detail == "" {
		e.t.Fatalf("open alerts %+v, want one %s of rental %q, bike %q", open, kind, rentalID, bikeID)
	}
	return open[0]
}

func (e *env) wantNoAlerts(when string) {
	e.t.Helper()
	if open := e.openAlerts(); len(open) != 0 {
		e.t.Fatalf("%s: open alerts %+v, want none", when, open)
	}
}

// ---- 장시간 미반납 (F39) ----

// 요금 규칙(30분 1,000원, 10분마다 300원, 최대 20,000원)은 11시간을 넘는 순간 최대 요금이 된다.
func TestRideAtTheMaximumFareIsRecorded(t *testing.T) {
	e := newEnv(t)
	r := e.ride(userA, "B001")
	e.app.MockVendor.Wait()
	e.clock.Advance(11 * time.Hour)
	e.watch()
	if got := e.rental(userA, r.Id); *got.CurrentFareKrw != 19900 {
		t.Fatalf("running fare %d at eleven hours, want 19900", *got.CurrentFareKrw)
	}
	e.wantNoAlerts("just below the maximum fare")

	e.clock.Advance(time.Second)
	at := e.clock.Now()
	e.watch()
	if a := e.wantAlert(rental.AlertLongRide, r.Id, "B001"); !a.detected.Equal(at) || a.detail != "최대 요금 20,000원에 이르도록 반납되지 않음" {
		t.Fatalf("%+v, want detected at %s", a, at)
	}
	e.wantState("recording changes nothing", r.Id, rental.InUse)
	e.clock.Advance(5 * time.Hour)
	e.watch()
	if a := e.wantAlert(rental.AlertLongRide, r.Id, "B001"); !a.detected.Equal(at) {
		t.Fatalf("found again at %s: the first time must stay", a.detected)
	}

	if err := e.app.MockVendor.Lock("B001"); err != nil {
		t.Fatal(err)
	}
	eventually(t, 5*time.Second, "the return", func() bool { return e.state(r.Id) == rental.Due })
	e.watch()
	e.wantNoAlerts("after the return")
	if all := e.alerts("true"); len(all) != 1 || !all[0].ended.Equal(e.clock.Now()) {
		t.Fatalf("history %+v, want one row that ended now", all)
	}
	if got := e.rental(userA, r.Id); *got.FareKrw != 20000 {
		t.Fatalf("fare %d, want the maximum", *got.FareKrw)
	}
}

// 예약할 때 고정한 요금 규칙으로 본다. 추가 요금이 없는 규칙은 요금이 늘지 않으므로 12시간으로 본다.
func TestLongRideFollowsThePinnedRule(t *testing.T) {
	path := writeFeeRules(t, feeRuleJSON(30, 1000, 10, 300, 20000, 5))
	e := newEnvWith(t, func(c *wiring.Config) { c.FeeRulesFile = path })
	first := e.ride(userA, "B001")
	saveFeeRules(t, path, feeRuleJSON(30, 1000, 10, 300, 1300, 5)) // at the maximum from 30 minutes on
	e.pollFeeRules(feerule.Applied)
	second := e.ride(userB, "B002")
	saveFeeRules(t, path, feeRuleJSON(30, 1000, 10, 0, 1000, 5)) // no extra fare: the base fare is the maximum
	e.pollFeeRules(feerule.Applied)
	third := e.ride("20260003", "B003")
	saveFeeRules(t, path, feeRuleJSON(30, 1000, 10, 0, 5000, 5)) // the maximum is never reached
	e.pollFeeRules(feerule.Applied)
	fourth := e.ride("20260004", "B004")
	e.app.MockVendor.Wait()

	long := func(when string, want ...string) {
		t.Helper()
		e.watch()
		got := map[string]bool{}
		for _, a := range e.openAlerts() {
			if a.kind != rental.AlertLongRide {
				t.Fatalf("%s: %+v", when, a)
			}
			got[a.rentalID] = true
		}
		for _, id := range want {
			if !got[id] {
				t.Fatalf("%s: ride %s is not recorded (%v)", when, id, got)
			}
		}
		if len(got) != len(want) {
			t.Fatalf("%s: recorded %v, want %v", when, got, want)
		}
	}
	e.clock.Advance(30 * time.Minute)
	long("within the prepaid time") // the third pays its maximum from the start, and that is no long ride
	e.clock.Advance(time.Second)
	long("after 30 minutes", second.Id, third.Id)
	e.clock.Advance(11*time.Hour - 30*time.Minute)
	long("after eleven hours", second.Id, third.Id, first.Id)
	e.clock.Advance(time.Hour - 2*time.Second)
	long("a second before twelve hours", second.Id, third.Id, first.Id)
	e.clock.Advance(time.Second)
	long("after twelve hours", second.Id, third.Id, first.Id, fourth.Id)
}

// ---- 풀렸는지 모르는 잠금 해제, 취소되지 않는 결제 ----

func TestUnlockWithoutAnAnswerIsRecorded(t *testing.T) {
	e := newEnv(t)
	r := e.payReserved(userA, "B001")
	e.app.MockVendor.SetDown(true)
	expect(t, e.unlock(userA, r.Id, "B001"), http.StatusAccepted, "")
	round := func(d time.Duration) {
		t.Helper()
		e.clock.Advance(d)
		e.checkDue()
		if err := e.app.Rentals.RecordAlerts(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	round(3 * time.Second)
	round(66*time.Second + 999*time.Millisecond)
	e.wantNoAlerts("before one minute and the time to ask")
	round(time.Millisecond)
	e.wantAlert(rental.AlertUnlockUnknown, r.Id, "B001")
	e.wantState("recording decides nothing", r.Id, rental.Unlocking)

	e.app.MockVendor.SetDown(false)
	round(time.Minute) // the answer: still locked, so the payment is cancelled (8-1단계)
	e.wantState("with the answer", r.Id, rental.Refunded)
	e.wantNoAlerts("with the answer")
	if s := e.suspension("B001"); s.suspended { // the request never reached the manufacturer
		t.Fatalf("bike %+v, want not suspended", s)
	}
}

func TestRefundGivenUpIsRecordedUntilItIsCancelled(t *testing.T) {
	e := newEnv(t)
	r := e.stuck(userA, "B001")
	f := &faultyPG{Mock: e.app.MockPG, cancelErr: errors.New("cancel refused")}
	svc := e.rentalsWith(f)
	for range 10 {
		e.clock.Advance(time.Minute)
		due(t, svc)
		e.watch()
		e.wantNoAlerts("while it is still retried")
	}
	e.clock.Advance(time.Minute)
	due(t, svc)
	e.watch()
	e.wantAlert(rental.AlertRefundFailed, r.Id, "B001")

	if err := e.app.MockPG.Cancel(context.Background(), r.Id, 1000); err != nil {
		t.Fatal(err)
	}
	e.pgNotice(r.Id, 1)
	e.wantState("after the operator cancelled at the PG", r.Id, rental.Refunded)
	e.watch()
	e.wantNoAlerts("after the cancel")
}

// ---- 이용 건 없이 열린 자전거 ----

// 결제를 취소한 뒤 뒤늦게 열린 자물쇠 (8-1단계에서 남긴 일).
func TestLockThatOpensAfterTheRefundIsRecorded(t *testing.T) {
	e := newEnv(t)
	r := e.stuck(userA, "B001")
	e.clock.Advance(time.Minute)
	e.checkDue()
	e.wantState("after one minute", r.Id, rental.Refunded)
	if err := e.app.MockVendor.Unlock(context.Background(), "B001", r.Id); err != nil {
		t.Fatal(err)
	}
	e.app.MockVendor.Wait()

	e.clock.Advance(59 * time.Second)
	e.collect()
	e.watch()
	e.wantNoAlerts("the collected state may be from before the rental changed")
	e.clock.Advance(time.Minute)
	e.watch()
	e.wantNoAlerts("nothing newer was collected")
	e.collect()
	e.watch()
	e.wantAlert(rental.AlertOpenWithoutRide, "", "B001")
	e.wantState("recording changes nothing", r.Id, rental.Refunded)

	if err := e.app.MockVendor.Lock("B001"); err != nil {
		t.Fatal(err)
	}
	e.app.MockVendor.Wait()
	e.collect()
	e.watch()
	e.wantNoAlerts("locked again")
}

// 타고 있는 자전거와, 운영자가 중지하고 고치는 자전거는 열려 있어도 정상이다.
func TestOpenBikesThatAreNotAbnormal(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	ride := e.ride(userA, "B001")
	for _, bike := range []string{"B002", "B003"} {
		if err := e.app.MockVendor.Unlock(ctx, bike, "by hand"); err != nil {
			t.Fatal(err)
		}
	}
	e.app.MockVendor.Wait()
	if _, err := e.pool.Exec(ctx, `UPDATE bikes SET suspended = true, suspended_reason = '점검', suspended_by = 'admin', suspended_at = $1
		WHERE id = 'B002'`, e.clock.Now()); err != nil {
		t.Fatal(err)
	}
	e.clock.Advance(10 * time.Minute)
	e.collect()
	e.watch()
	e.wantAlert(rental.AlertOpenWithoutRide, "", "B003")

	// 반납하면 잠긴 상태로 모이므로 그 자전거도 걸리지 않는다.
	if err := e.app.MockVendor.Lock("B001"); err != nil {
		t.Fatal(err)
	}
	eventually(t, 5*time.Second, "the return", func() bool { return e.state(ride.Id) == rental.Settled })
	e.watch() // the collected state still says open, from before the return
	e.wantAlert(rental.AlertOpenWithoutRide, "", "B003")
	e.clock.Advance(time.Minute)
	e.collect()
	e.watch()
	e.wantAlert(rental.AlertOpenWithoutRide, "", "B003")
}

// ---- 기록 자체 ----

// 같은 상황은 동시에 찾아도 한 줄이고, 다 보지 못한 확인은 아무 줄도 끝내지 않는다. 다시 생기면 새 줄이다.
func TestAlertIsOneRowPerSituation(t *testing.T) {
	e := newEnv(t)
	e.app.MockVendor.SetDown(true)
	e.app.Rentals.CheckConnections(context.Background())
	e.app.Rentals.CheckConnections(context.Background())
	var all sync.WaitGroup
	for range 8 {
		all.Go(func() {
			if err := e.app.Rentals.RecordAlerts(context.Background()); err != nil {
				t.Error(err)
			}
		})
	}
	all.Wait()
	first := e.wantAlert(rental.AlertVendorDown, "", "")

	e.app.MockVendor.SetDown(false)
	e.app.Rentals.CheckConnections(context.Background())
	stopped, cancel := context.WithCancel(context.Background())
	cancel()
	if err := e.app.Rentals.RecordAlerts(stopped); err == nil {
		t.Fatal("a check that could not read the database reports success")
	}
	e.wantAlert(rental.AlertVendorDown, "", "")
	e.clock.Advance(-time.Minute) // the development clock goes back
	e.watch()
	e.wantNoAlerts("after the answer")

	e.app.MockVendor.SetDown(true)
	e.watch()
	e.watch()
	e.wantAlert(rental.AlertVendorDown, "", "")
	if rows := e.alerts("true"); len(rows) != 2 || !rows[0].ended.Equal(first.detected) {
		t.Fatalf("history %+v, want the first outage ended and a new one", rows)
	}
}
