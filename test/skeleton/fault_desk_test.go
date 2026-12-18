package skeleton_test

// 8-4단계 고장 처리 (docs/implementation-plan.md 2장 8단계, F28, S7, S13, api/admin.yaml).
//
//   - 잠글 수 없는 자전거의 이용을 운영자가 끝낸다: 요금은 신고한 시각까지, 자전거는 이용 중지
//   - 고장 신고는 이용이 끝난 뒤 한 번만 처리한다. 인정하면 낸 돈을 모두 돌려준다 (적립금, 선결제, 추가 요금, 안 낸 추가 요금)
//   - 10번 다시 시도하고 멈춘 결제 취소를 운영자가 다시 시작한다
//   - 어느 길로 가든 금액 식이 맞고, 원장과 PG가 같고, 대조에서 어긋난 건이 없다

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"campusmobility/internal/adapter/pg"
	"campusmobility/internal/domain/rental"
	"campusmobility/internal/entry/admin"
	"campusmobility/internal/entry/public"
	"campusmobility/internal/port"
	"campusmobility/internal/shared/audit"
	"campusmobility/internal/wiring"
)

// ---- helpers ----

// newDesk is the app with an operator who stays logged in however far a test
// moves the clock.
func newDesk(t *testing.T, change func(*wiring.Config)) (*adminEnv, *operator) {
	t.Helper()
	e := newAdminEnv(t, func(c *wiring.Config) {
		c.Ops.IdleTimeout, c.Ops.MaxSessionAge = 10000*time.Hour, 10000*time.Hour
		if change != nil {
			change(c)
		}
	})
	o := e.operator()
	o.enroll()
	return e, o
}

// ask is an operator's request that must succeed.
func ask[T any](o *operator, method, path string, body any) T {
	o.e.t.Helper()
	r := o.do(method, "/admin/api/v1"+path, body)
	expect(o.e.t, r, http.StatusOK, "")
	return decode[T](o.e.t, r)
}

func (o *operator) refused(method, path string, body any, status int, code string) {
	o.e.t.Helper()
	expect(o.e.t, o.do(method, "/admin/api/v1"+path, body), status, code)
}

// fault is the report of a rental as the fault screen shows it.
func (o *operator) fault(rentalID string, kind admin.FaultKind) admin.AdminFault {
	o.e.t.Helper()
	l := ask[admin.AdminFaultList](o, "GET", "/faults", nil)
	for _, f := range slices.Concat(l.Open, l.Resolved) {
		if f.Rental.Id == rentalID && f.Report.Kind == kind {
			return f
		}
	}
	o.e.t.Fatalf("no %s report of %s in %+v", kind, rentalID, l)
	return admin.AdminFault{}
}

func resolvePath(f admin.AdminFault) string { return fmt.Sprintf("/faults/%d/resolve", f.Report.Id) }

// accept is the operator accepting a report: the payment is cancelled.
func (o *operator) accept(f admin.AdminFault) admin.AdminFault {
	o.e.t.Helper()
	return ask[admin.AdminFault](o, "POST", resolvePath(f), admin.ResolveFaultRequest{Refund: new(true), Note: "고장 확인"})
}

// wantAllBack checks that the rider got back everything and both sides agree.
func (e *env) wantAllBack(user, id string, balance int64) {
	e.t.Helper()
	e.wantState("after the refund", id, rental.Refunded)
	e.checkMoney(id)
	if b := e.balance(user); b != balance {
		e.t.Fatalf("balance %d, want %d", b, balance)
	}
	e.wantLedgerEqualsPG("after the refund")
	e.reconcile()
	e.wantNoMismatch("after the refund")
}

// ---- 이용 종료 ----

// 잠기지 않는 자전거: 12분에 신고하고 운영자가 100분 뒤에 끝내도 요금은 12분치다.
func TestOperatorEndsARideThatCannotBeLocked(t *testing.T) {
	e, o := newDesk(t, nil)
	r := e.ride(userA, "B001")
	e.clock.Advance(47 * time.Minute)
	e.reported(userA, r.Id, public.Lock, "고리가 안 들어가요")
	reportedAt := e.clock.Now()
	e.clock.Advance(100 * time.Minute)

	f := o.fault(r.Id, admin.Lock)
	if f.CanResolve || f.CanRefund || f.BikeSuspended || f.Rental.State != admin.RentalStateInUse {
		t.Fatalf("a report of a ride in progress: %+v", f)
	}
	if d := ask[admin.AdminRentalDetail](o, "GET", "/rentals/"+r.Id, nil); !d.CanEndRide || krw(d.Rental.CurrentFareKrw) != 4600 {
		t.Fatalf("before: %+v", d)
	}
	d := ask[admin.AdminRentalDetail](o, "POST", "/rentals/"+r.Id+"/end", admin.EndRideRequest{Reason: " 자물쇠 고장 ", FaultId: &f.Report.Id})
	got := d.Rental
	if got.State != admin.RentalStateDue || krw(got.FareKrw) != 1600 || krw(got.ExtraKrw) != 600 || got.RideMinutes == nil || *got.RideMinutes != 47 ||
		!got.LockedAt.Equal(reportedAt) || got.OperatorEndedAt == nil || !got.OperatorEndedAt.Equal(e.clock.Now()) || d.CanEndRide {
		t.Fatalf("ended: %+v", got)
	}
	if n := len(d.Ledger); n != 2 || d.Ledger[0].Kind != admin.PrepayApproved || d.Ledger[1].Kind != admin.ExtraDue || d.Ledger[1].AmountKrw != 600 {
		t.Fatalf("ledger %+v", d.Ledger)
	}
	if s := e.suspension("B001"); s != (suspension{true, "자물쇠 고장", adminID}) {
		t.Fatalf("bike %+v", s)
	}
	e.checkMoney(r.Id)

	// 사용자는 운영자가 끝냈다는 것을 보고, 추가 요금을 낸 뒤 다른 자전거를 예약한다.
	mine := e.rental(userA, r.Id)
	if mine.State != public.Due || mine.EndedByOperator == nil || !*mine.EndedByOperator || krw(mine.ExtraKrw) != 600 {
		t.Fatalf("the rider sees %+v", mine)
	}
	expect(t, e.payExtra(userA, r.Id, pg.MockAuthOK), http.StatusOK, "")
	e.reserve(userA, "B002")

	rows := e.audits(audit.ActionAdminRideEnded)
	if len(rows) != 1 || rows[0].Actor != adminID || rows[0].Target != "rental:"+r.Id || rows[0].Result != audit.ResultOK ||
		rows[0].Detail != fmt.Sprintf("B001 · 요금: 고장 신고 %d번 시각까지 · 자물쇠 고장", f.Report.Id) {
		t.Fatalf("audit %+v", rows)
	}
	// 끝난 뒤에는 신고를 처리할 수 있다. 이용 종료만으로 신고가 닫히지는 않는다.
	if f = o.fault(r.Id, admin.Lock); !f.CanResolve || !f.CanRefund || !f.BikeSuspended || f.Report.ResolvedAt != nil {
		t.Fatalf("after the end: %+v", f)
	}
}

// 요금을 어디까지 세는가: 신고 시각, 지금, 또는 제조사가 알려 준 더 이른 잠근 시각. 이용 시작보다 앞서지는 않는다.
func TestUntilWhenAnEndedRideIsCharged(t *testing.T) {
	tests := []struct {
		name   string
		report time.Duration // 0: no report is named
		lock   time.Duration // 0: the lock stays open
		down   bool          // the manufacturer does not answer
		ended  time.Duration
		want   time.Duration
	}{
		{"until now", 0, 0, false, 20 * time.Minute, 20 * time.Minute},
		{"until the report", 15 * time.Minute, 0, false, 50 * time.Minute, 15 * time.Minute},
		{"locked before the report", 15 * time.Minute, 10 * time.Minute, false, 50 * time.Minute, 10 * time.Minute},
		{"locked after the report", 15 * time.Minute, 30 * time.Minute, false, 50 * time.Minute, 15 * time.Minute},
		{"locked, no report", 0, 35 * time.Minute, false, 50 * time.Minute, 35 * time.Minute},
		{"the manufacturer is silent", 0, 35 * time.Minute, true, 50 * time.Minute, 50 * time.Minute},
		{"reported while unlocking", time.Nanosecond, 0, false, 50 * time.Minute, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, o := newDesk(t, nil)
			e.app.MockVendor.DropNotifications(true) // nobody hears of the lock but by asking
			var req admin.EndRideRequest
			req.Reason = "고장"
			r := e.payReserved(userA, "B001")
			if tt.want == 0 {
				e.reported(userA, r.Id, public.Lock, "")
				e.clock.Advance(time.Second)
			}
			expect(t, e.unlock(userA, r.Id, "B001"), http.StatusAccepted, "")
			e.clock.Advance(3 * time.Second)
			e.checkDue()
			e.wantState("unlocked", r.Id, rental.InUse)
			start := *e.rental(userA, r.Id).StartedAt

			at := func(d time.Duration, do func()) {
				if d > time.Nanosecond {
					if now := e.clock.Now(); start.Add(d).After(now) {
						e.clock.Advance(start.Add(d).Sub(now))
					}
					do()
				}
			}
			lock := func() {
				at(tt.lock, func() {
					if err := e.app.MockVendor.Lock("B001"); err != nil {
						t.Fatal(err)
					}
				})
			}
			report := func() { at(tt.report, func() { e.reported(userA, r.Id, public.Lock, "") }) }
			if tt.lock < tt.report {
				lock()
				report()
			} else {
				report()
				lock()
			}
			at(tt.ended, func() {})
			e.app.MockVendor.SetDown(tt.down)
			if tt.report != 0 {
				id := o.fault(r.Id, admin.Lock).Report.Id
				req.FaultId = &id
			}
			got := ask[admin.AdminRentalDetail](o, "POST", "/rentals/"+r.Id+"/end", req).Rental
			if d := got.LockedAt.Sub(start); d != tt.want {
				t.Fatalf("charged for %s, want %s", d, tt.want)
			}
			e.checkMoney(r.Id)
		})
	}
}

func TestWhichRidesCannotBeEnded(t *testing.T) {
	e, o := newDesk(t, nil)
	end := func(id string, fault *int64) (string, admin.EndRideRequest) {
		return "/rentals/" + id + "/end", admin.EndRideRequest{Reason: "고장", FaultId: fault}
	}
	path, body := end("nothing", nil)
	o.refused("POST", path, body, http.StatusNotFound, "RENTAL_NOT_FOUND")

	waiting := e.reserve(userA, "B001")
	path, body = end(waiting.Id, nil)
	o.refused("POST", path, body, http.StatusConflict, "INVALID_STATE")
	expect(t, e.pay(userA, waiting.Id, pg.MockAuthOK), http.StatusOK, "")
	o.refused("POST", path, body, http.StatusConflict, "INVALID_STATE")

	other := e.rideFor(userB, "B002", 5*time.Minute)
	e.reported(userB, other.Id, public.Lock, "")
	path, body = end(other.Id, nil)
	o.refused("POST", path, body, http.StatusConflict, "INVALID_STATE") // returned already

	unlocking := e.stuck("20260004", "B004") // the bike has not answered yet
	path, body = end(unlocking.Id, nil)
	o.refused("POST", path, body, http.StatusConflict, "INVALID_STATE")
	if d := ask[admin.AdminRentalDetail](o, "GET", "/rentals/"+unlocking.Id, nil); d.CanEndRide {
		t.Fatalf("offers to end a ride that has not started: %+v", d)
	}

	ride := e.ride("20260003", "B003")
	faultID := o.fault(other.Id, admin.Lock).Report.Id
	path, body = end(ride.Id, &faultID) // the report of another rental
	o.refused("POST", path, body, http.StatusNotFound, "FAULT_NOT_FOUND")
	o.refused("POST", path, admin.EndRideRequest{Reason: "  "}, http.StatusBadRequest, "REASON_REQUIRED")

	e.wantState("refused", ride.Id, rental.InUse)
	for _, bike := range []string{"B001", "B002", "B003", "B004"} {
		if s := e.suspension(bike); s.suspended {
			t.Fatalf("a refused end suspended %s: %+v", bike, s)
		}
	}
	if n := len(e.audits(audit.ActionAdminRideEnded)); n != 0 {
		t.Fatalf("%d ended rides recorded", n)
	}
}

// 운영자가 끝내는 순간에 사용자가 잠그면 하나만 이긴다: 반납이 먼저면 INVALID_STATE이고 자전거도 중지되지 않는다.
func TestAReturnAtTheSameMomentWins(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	r := e.ride(userA, "B001")
	e.clock.Advance(10 * time.Minute)
	dev := &faultyDevice{Device: e.app.MockVendor}
	dev.afterGet = func() {
		e.app.MockVendor.DropNotifications(true)
		if err := errors.Join(e.app.MockVendor.Lock("B001"), e.app.Rentals.HandleVendorNotice(ctx, "B001", "")); err != nil {
			t.Error(err)
		}
	}
	_, err := e.rentalsOn(e.app.MockPG, dev).EndRide(ctx, adminID, r.Id, "고장", nil)
	if !errors.Is(err, rental.ErrInvalidState) {
		t.Fatalf("answered %v, want INVALID_STATE", err)
	}
	e.wantState("returned by the rider", r.Id, rental.Settled)
	if s := e.suspension("B001"); s.suspended {
		t.Fatalf("bike %+v", s)
	}
	if got := e.rental(userA, r.Id); got.EndedByOperator != nil {
		t.Fatalf("the rider returned it: %+v", got)
	}
	e.checkMoney(r.Id)
}

// 끝낸 뒤에 자물쇠가 잠겨도 이미 끝난 이용 건은 그대로다. 운영자가 중지한 자전거는 열려 있어도 정상이고,
// 열린 채로 이용을 다시 열면 이상 상황에 나온다.
func TestLockingAfterTheOperatorEndedTheRide(t *testing.T) {
	e, o := newDesk(t, nil)
	r := e.ride(userA, "B001")
	e.clock.Advance(10 * time.Minute)
	ask[admin.AdminRentalDetail](o, "POST", "/rentals/"+r.Id+"/end", admin.EndRideRequest{Reason: "자물쇠 고장"})
	e.wantState("ended", r.Id, rental.Settled)
	e.clock.Advance(2 * time.Minute)
	e.collect()
	e.watch()
	e.wantNoAlerts("the operator suspended the bike")
	ask[admin.AdminBike](o, "POST", "/bikes/B001/resume", admin.ReasonRequest{Reason: "수리함"})
	e.watch()
	e.wantAlert(rental.AlertOpenWithoutRide, "", "B001")

	before := e.rental(userA, r.Id)
	e.clock.Advance(10 * time.Minute)
	if err := e.app.MockVendor.Lock("B001"); err != nil {
		t.Fatal(err)
	}
	e.app.MockVendor.Wait()
	if after := e.rental(userA, r.Id); !after.LockedAt.Equal(*before.LockedAt) || krw(after.FareKrw) != krw(before.FareKrw) || after.State != before.State {
		t.Fatalf("after locking %+v, was %+v", after, before)
	}
	e.collect()
	e.watch()
	e.wantNoAlerts("locked again")
}

// ---- 고장 신고 처리 ----

// 처리만 하고 결제는 그대로 둔다.
func TestAFaultResolvedWithoutARefund(t *testing.T) {
	e, o := newDesk(t, nil)
	r := e.rideFor(userA, "B001", 47*time.Minute)
	e.reported(userA, r.Id, public.Brake, "끼익 소리")
	ledger := e.ledgerOf(r.Id)
	e.clock.Advance(time.Minute)
	f := ask[admin.AdminFault](o, "POST", resolvePath(o.fault(r.Id, admin.Brake)), admin.ResolveFaultRequest{Refund: new(false), Note: " 패드 교체 "})
	if p := f.Report; p.ResolvedAt == nil || !p.ResolvedAt.Equal(e.clock.Now()) || p.ResolvedBy == nil || *p.ResolvedBy != adminID ||
		p.Refunded == nil || *p.Refunded || *p.ResolutionNote != "패드 교체" || f.CanResolve || f.CanRefund || f.Rental.State != admin.RentalStateDue {
		t.Fatalf("resolved %+v", f)
	}
	if got := e.ledgerOf(r.Id); len(got) != len(ledger) {
		t.Fatalf("ledger %v, was %v", got, ledger)
	}
	// 자전거는 중지된 그대로다. 다시 여는 것은 따로 한다.
	if s := e.suspension("B001"); !s.suspended || !f.BikeSuspended {
		t.Fatalf("bike %+v", s)
	}
	// 사용자는 처리된 것만 본다. 누가 무엇이라고 적었는지는 보이지 않는다.
	mine := e.call(userA, "GET", "/api/v1/rentals/"+r.Id, nil, nil)
	if got := decode[public.Rental](t, mine); got.State != public.Due || got.FaultReports == nil || (*got.FaultReports)[0].ResolvedAt == nil {
		t.Fatalf("the rider sees %+v", got)
	}
	for _, secret := range []string{"패드 교체", `"` + adminID + `"`, "resolvedBy", "resolutionNote"} {
		if bytes.Contains(mine.body, []byte(secret)) {
			t.Fatalf("the rider's answer holds %q: %s", secret, mine.body)
		}
	}
	// 한 번만 처리한다.
	o.refused("POST", resolvePath(f), admin.ResolveFaultRequest{Note: "또", Refund: new(true)}, http.StatusConflict, "FAULT_RESOLVED")
	o.refused("POST", "/faults/999/resolve", admin.ResolveFaultRequest{Refund: new(false), Note: "없음"}, http.StatusNotFound, "FAULT_NOT_FOUND")
	rows := e.audits(audit.ActionAdminFaultResolved)
	if len(rows) != 1 || rows[0].Target != fmt.Sprintf("fault:%d", f.Report.Id) || rows[0].Detail != "결제 그대로 · rental:"+r.Id+" · 패드 교체" {
		t.Fatalf("audit %+v", rows)
	}
}

// 인정하면 낸 것을 모두 돌려준다: 무엇으로 냈든, 추가 요금을 냈든 아직 안 냈든.
func TestAnAcceptedFaultGivesEverythingBack(t *testing.T) {
	long := 47 * time.Minute // 1,600원: 600원이 추가 요금
	tests := []struct {
		name   string
		credit int64 // earned before the ride
		ride   time.Duration
		payIt  bool // the extra fare is paid
		ledger map[string]int64
		orders []string // cancelled at the PG, by suffix
	}{
		{"card, no extra fare", 0, 10 * time.Minute, false,
			map[string]int64{"prepay_approved": 1000, "prepay_refunded": 1000}, []string{""}},
		{"card, extra fare paid", 0, long, true,
			map[string]int64{"prepay_approved": 1000, "extra_due": 600, "extra_paid": 600, "prepay_refunded": 1000, "extra_refunded": 600}, []string{"", "-x"}},
		{"card, extra fare not paid", 0, long, false,
			map[string]int64{"prepay_approved": 1000, "extra_due": 600, "extra_waived": 600, "prepay_refunded": 1000}, []string{""}},
		{"credit, no extra fare", 1000, 10 * time.Minute, false,
			map[string]int64{"credit_used": 1000, "credit_earned": 1000}, nil},
		{"credit, extra fare paid by card", 1000, long, true,
			map[string]int64{"credit_used": 1000, "credit_earned": 1000, "extra_due": 600, "extra_paid": 600, "extra_refunded": 600}, []string{"-x"}},
		{"credit, extra fare not paid", 1000, long, false,
			map[string]int64{"credit_used": 1000, "credit_earned": 1000, "extra_due": 600, "extra_waived": 600}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, o := newDesk(t, nil)
			if tt.credit != 0 {
				e.earnCredit(userA, "B002")
			}
			r := e.rentalRide(userA, "B001", tt.ride)
			if tt.payIt {
				expect(t, e.payExtra(userA, r, pg.MockAuthOK), http.StatusOK, "")
			}
			e.checkMoney(r)
			e.reported(userA, r, public.Chain, "")
			f := o.fault(r, admin.Chain)
			if !f.CanRefund {
				t.Fatalf("cannot be refunded: %+v", f)
			}
			f = o.accept(f)
			if f.Rental.State != admin.RentalStateRefunded || f.Rental.RefundReason == nil || *f.Rental.RefundReason != admin.FaultAccepted ||
				f.Report.Refunded == nil || !*f.Report.Refunded || f.CanResolve || f.CanRefund {
				t.Fatalf("accepted: %+v", f)
			}
			e.wantAllBack(userA, r, tt.credit)
			got := e.ledgerOf(r)
			if len(got) != len(tt.ledger) {
				t.Fatalf("ledger %v, want %v", got, tt.ledger)
			}
			for kind, amount := range tt.ledger {
				if !slices.Equal(got[kind], []int64{amount}) {
					t.Fatalf("ledger %v, want %v", got, tt.ledger)
				}
			}
			for _, suffix := range tt.orders {
				if st := e.pgState(r + suffix); st != port.PaymentCancelled {
					t.Fatalf("PG says %s of the order %q", st, r+suffix)
				}
			}
			mine := e.rental(userA, r)
			if mine.State != public.Refunded || *mine.RefundReason != public.RentalRefundReasonFaultAccepted || mine.RefundedAt == nil ||
				krw(mine.FareKrw) != map[bool]int64{true: 1600, false: 1000}[tt.ride == long] {
				t.Fatalf("the rider sees %+v", mine)
			}
			e.reserve(userA, "B003") // 미수금도 없으므로 바로 다시 예약한다
		})
	}
}

// rentalRide rides with whatever the person has, credit or card, and returns the rental's ID.
func (e *env) rentalRide(user, bike string, d time.Duration) string {
	e.t.Helper()
	id := e.payReserved2(user, bike)
	expect(e.t, e.unlock(user, id, bike), http.StatusAccepted, "")
	eventually(e.t, 5*time.Second, "in use", func() bool { return e.state(id) == rental.InUse })
	e.clock.Advance(d)
	if err := e.app.MockVendor.Lock(bike); err != nil {
		e.t.Fatal(err)
	}
	e.app.MockVendor.Wait()
	if st := e.state(id); st != rental.Due && st != rental.Settled {
		e.t.Fatalf("returned: %s", st)
	}
	return id
}

// 이미 돌려준 결제는 다시 취소하지 않는다. 처리만 할 수 있다.
func TestAFaultOfARentalThatWasGivenBack(t *testing.T) {
	e, o := newDesk(t, nil)
	cancelled := e.earnCredit(userA, "B001")
	e.reported(userA, cancelled.Id, public.Tire, "")
	stuck := e.stuck(userB, "B002")
	e.clock.Advance(time.Minute)
	e.checkDue()
	e.wantState("not unlocked", stuck.Id, rental.Refunded)
	e.reported(userB, stuck.Id, public.Lock, "")

	for id, kind := range map[string]admin.FaultKind{cancelled.Id: admin.Tire, stuck.Id: admin.Lock} {
		f := o.fault(id, kind)
		if !f.CanResolve || f.CanRefund {
			t.Fatalf("%+v", f)
		}
		ledger := e.ledgerOf(id)
		o.refused("POST", resolvePath(f), admin.ResolveFaultRequest{Refund: new(true), Note: "취소"}, http.StatusConflict, "NOT_REFUNDABLE")
		if again := o.fault(id, kind); again.Report.ResolvedAt != nil || len(e.ledgerOf(id)) != len(ledger) {
			t.Fatalf("a refused decision was recorded: %+v", again)
		}
		ask[admin.AdminFault](o, "POST", resolvePath(f), admin.ResolveFaultRequest{Refund: new(false), Note: "수리함"})
		e.checkMoney(id)
	}
}

// 이용 중인 건의 신고는 아직 처리할 수 없다: 이용부터 끝낸다.
func TestAFaultOfARideInProgressWaits(t *testing.T) {
	e, o := newDesk(t, nil)
	r := e.ride(userA, "B001")
	e.reported(userA, r.Id, public.Lock, "")
	f := o.fault(r.Id, admin.Lock)
	for _, refund := range []bool{false, true} {
		o.refused("POST", resolvePath(f), admin.ResolveFaultRequest{Refund: new(refund), Note: "처리"}, http.StatusConflict, "INVALID_STATE")
	}
	o.refused("POST", resolvePath(f), admin.ResolveFaultRequest{Refund: new(false), Note: ""}, http.StatusBadRequest, "REASON_REQUIRED")
	e.wantState("refused", r.Id, rental.InUse)
	ask[admin.AdminRentalDetail](o, "POST", "/rentals/"+r.Id+"/end", admin.EndRideRequest{Reason: "자물쇠 고장", FaultId: &f.Report.Id})
	o.accept(f)
	e.wantAllBack(userA, r.Id, 0)
}

// 신고 두 건 중 하나로 결제를 취소하면, 다른 하나는 결제와 상관없이 닫는다.
func TestTwoReportsOfOneRentalRefundOnce(t *testing.T) {
	e, o := newDesk(t, nil)
	r := e.rideFor(userA, "B001", 47*time.Minute)
	e.reported(userA, r.Id, public.Tire, "")
	e.reported(userA, r.Id, public.Brake, "")
	o.accept(o.fault(r.Id, admin.Tire))
	second := o.fault(r.Id, admin.Brake)
	if !second.CanResolve || second.CanRefund {
		t.Fatalf("%+v", second)
	}
	o.refused("POST", resolvePath(second), admin.ResolveFaultRequest{Refund: new(true), Note: "취소"}, http.StatusConflict, "NOT_REFUNDABLE")
	ask[admin.AdminFault](o, "POST", resolvePath(second), admin.ResolveFaultRequest{Refund: new(false), Note: "같은 건"})
	e.wantAllBack(userA, r.Id, 0)
	if n := ask[admin.Attention](o, "GET", "/attention", nil).OpenFaults; n != 0 {
		t.Fatalf("%d open reports", n)
	}
	rows := e.audits(audit.ActionAdminFaultResolved)
	if len(rows) != 2 || rows[0].Detail != "결제 취소 · rental:"+r.Id+" · 고장 확인" || rows[1].Detail != "결제 그대로 · rental:"+r.Id+" · 같은 건" {
		t.Fatalf("audit %+v", rows)
	}
}

// 운영자 여럿이 한꺼번에 눌러도 한 번만 처리되고 한 번만 취소된다.
func TestAFaultResolvedTwiceAtOnce(t *testing.T) {
	e, o := newDesk(t, nil)
	r := e.rideFor(userA, "B001", 47*time.Minute)
	e.reported(userA, r.Id, public.Tire, "")
	f := o.fault(r.Id, admin.Tire)
	svc := e.rentalsWith(e.app.MockPG)
	const n = 8
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			_, errs[i] = svc.ResolveFault(context.Background(), fmt.Sprintf("admin%d", i), f.Report.Id, i%2 == 0, "처리")
		})
	}
	wg.Wait()
	winner := -1
	for i, err := range errs {
		switch {
		case err == nil && winner < 0:
			winner = i
		case err == nil:
			t.Fatalf("both %d and %d resolved the report", winner, i)
		case !errors.Is(err, rental.ErrFaultResolved):
			t.Fatalf("answered %v, want FAULT_RESOLVED", err)
		}
	}
	if winner < 0 {
		t.Fatal("nobody resolved it")
	}
	f = o.fault(r.Id, admin.Tire)
	if *f.Report.ResolvedBy != fmt.Sprintf("admin%d", winner) || *f.Report.Refunded != (winner%2 == 0) {
		t.Fatalf("resolved %+v, the winner was %d", f.Report, winner)
	}
	if winner%2 == 0 {
		e.wantAllBack(userA, r.Id, 0)
	} else {
		e.wantState("no refund", r.Id, rental.Due)
		e.checkMoney(r.Id)
	}
}

// 추가 요금을 내는 중이면 기다린다. 승인이 끝난 뒤에 인정하면 둘 다 취소한다.
func TestAFaultWhileTheExtraFareIsBeingPaid(t *testing.T) {
	e, o := newDesk(t, nil)
	r := e.rideFor(userA, "B001", 47*time.Minute)
	e.reported(userA, r.Id, public.Tire, "")
	f := o.fault(r.Id, admin.Tire)
	e.app.MockPG.SetLoseNextApproveResponse(true)
	expect(t, e.payExtra(userA, r.Id, pg.MockAuthOK), http.StatusAccepted, "")
	if f = o.fault(r.Id, admin.Tire); f.CanRefund || !f.CanResolve || !f.Rental.ExtraApprovalPending {
		t.Fatalf("while the approval is unknown: %+v", f)
	}
	o.refused("POST", resolvePath(f), admin.ResolveFaultRequest{Refund: new(true), Note: "취소"}, http.StatusConflict, "PAYMENT_IN_PROGRESS")
	if f = o.fault(r.Id, admin.Tire); f.Report.ResolvedAt != nil {
		t.Fatalf("a refused decision was recorded: %+v", f)
	}
	e.clock.Advance(time.Minute)
	e.checkDue()
	e.wantState("the approval was found", r.Id, rental.Settled)
	o.accept(f)
	e.wantAllBack(userA, r.Id, 0)
	if e.pgState(r.Id) != port.PaymentCancelled || e.pgState(r.Id+"-x") != port.PaymentCancelled {
		t.Fatal("a card payment still stands")
	}
}

// 운영자가 보고 있던 사이에 사용자가 결제를 시작하면 취소하지 않고, 취소가 먼저면 사용자의 결제 요청을 받지 않는다.
func TestTheRiderPaysWhileTheOperatorAccepts(t *testing.T) {
	ctx := context.Background()
	t.Run("the rider was first", func(t *testing.T) {
		e, o := newDesk(t, nil)
		r := e.rideFor(userA, "B001", 47*time.Minute)
		e.reported(userA, r.Id, public.Tire, "")
		f := o.fault(r.Id, admin.Tire)
		faulty := &faultyPG{Mock: e.app.MockPG}
		faulty.beforeApprove = func() {
			_, err := e.app.Rentals.ResolveFault(ctx, adminID, f.Report.Id, true, "취소")
			if !errors.Is(err, rental.ErrPaymentInProgress) {
				t.Errorf("answered %v, want PAYMENT_IN_PROGRESS", err)
			}
		}
		if _, err := e.rentalsWith(faulty).PayExtraFare(ctx, e.personOf(r.Id), r.Id, pg.MockAuthOK); err != nil {
			t.Fatal(err)
		}
		e.wantState("paid", r.Id, rental.Settled)
		e.checkMoney(r.Id)
	})
	t.Run("the rider started after the operator's check", func(t *testing.T) {
		e, o := newDesk(t, nil)
		r := e.rideFor(userA, "B001", 47*time.Minute)
		e.reported(userA, r.Id, public.Tire, "")
		f := o.fault(r.Id, admin.Tire)
		started := false
		clk := clockHook{Clock: e.clock, before: func() {
			if started {
				return
			}
			started = true
			e.app.MockPG.SetLoseNextApproveResponse(true)
			expect(t, e.payExtra(userA, r.Id, pg.MockAuthOK), http.StatusAccepted, "")
		}}
		svc := e.rentalsAt(clk, e.app.MockPG, e.app.MockVendor, rental.DefaultConfig())
		if _, err := svc.ResolveFault(ctx, adminID, f.Report.Id, true, "취소"); !started || !errors.Is(err, rental.ErrPaymentInProgress) {
			t.Fatalf("payment started %t, answered %v, want PAYMENT_IN_PROGRESS", started, err)
		}
		if f = o.fault(r.Id, admin.Tire); f.Report.ResolvedAt != nil {
			t.Fatalf("the refused decision stayed: %+v", f)
		}
		e.clock.Advance(time.Minute)
		e.checkDue()
		e.wantState("the approval was found", r.Id, rental.Settled)
		e.checkMoney(r.Id)
	})
	t.Run("the operator was first", func(t *testing.T) {
		e, o := newDesk(t, nil)
		r := e.rideFor(userA, "B001", 47*time.Minute)
		e.reported(userA, r.Id, public.Tire, "")
		o.accept(o.fault(r.Id, admin.Tire))
		expect(t, e.payExtra(userA, r.Id, pg.MockAuthOK), http.StatusConflict, "NO_EXTRA_FARE")
		e.wantAllBack(userA, r.Id, 0)
	})
}

// clockHook runs before each time it is asked for the time: the service asks
// between its checks and its transaction.
type clockHook struct {
	port.Clock
	before func()
}

func (c clockHook) Now() time.Time {
	c.before()
	return c.Clock.Now()
}

// ---- 결제 취소가 안 될 때 ----

// 추가 요금 쪽만 취소되지 않아도 끝났다고 하지 않는다. 다시 시도하면 남은 것만 취소되고, 원장에는 둘이 함께 적힌다.
func TestARefundOfTwoPaymentsFinishesOnlyWhenBothAreCancelled(t *testing.T) {
	e, o := newDesk(t, nil)
	r := e.rideFor(userA, "B001", 47*time.Minute)
	expect(t, e.payExtra(userA, r.Id, pg.MockAuthOK), http.StatusOK, "")
	e.reported(userA, r.Id, public.Tire, "")
	f := o.fault(r.Id, admin.Tire)
	half := &halfPG{Mock: e.app.MockPG, refuse: r.Id + "-x"}
	svc := e.rentalsWith(half)
	if _, err := svc.ResolveFault(context.Background(), adminID, f.Report.Id, true, "고장 확인"); err != nil {
		t.Fatal(err)
	}
	e.wantState("half cancelled", r.Id, rental.Refunding)
	if e.pgState(r.Id) != port.PaymentCancelled || e.pgState(r.Id+"-x") != port.PaymentApproved {
		t.Fatalf("PG: %s and %s", e.pgState(r.Id), e.pgState(r.Id+"-x"))
	}
	if l := e.ledgerOf(r.Id); len(l["prepay_refunded"])+len(l["extra_refunded"]) != 0 {
		t.Fatalf("ledger %v before both are cancelled", l)
	}
	e.checkMoney(r.Id)
	half.refuse = ""
	e.clock.Advance(time.Minute)
	due(t, svc)
	if !slices.Equal(half.cancelled, []string{r.Id, r.Id + "-x"}) {
		t.Fatalf("cancelled %v, want each once", half.cancelled)
	}
	e.wantAllBack(userA, r.Id, 0)
}

// halfPG refuses to cancel one order.
type halfPG struct {
	*pg.Mock
	refuse    string
	cancelled []string
}

func (h *halfPG) Cancel(ctx context.Context, orderID string, amountKRW int64) error {
	if orderID == h.refuse {
		return errors.New("cancel refused")
	}
	h.cancelled = append(h.cancelled, orderID)
	return h.Mock.Cancel(ctx, orderID, amountKRW)
}

// 10번 다시 시도하고 멈춘 취소: 이상 상황에 나오고, 운영자가 다시 시작하면 곧바로 한 번 시도하고 또 10번까지 이어진다.
func TestOperatorStartsAStoppedRefundAgain(t *testing.T) {
	e, o := newDesk(t, nil)
	r := e.rideFor(userA, "B001", 10*time.Minute)
	e.reported(userA, r.Id, public.Tire, "")
	f := o.fault(r.Id, admin.Tire)
	o.refused("POST", "/rentals/"+r.Id+"/refund/retry", nil, http.StatusConflict, "INVALID_STATE")
	o.refused("POST", "/rentals/nothing/refund/retry", nil, http.StatusNotFound, "RENTAL_NOT_FOUND")

	e.app.MockPG.SetDown(true)
	o.accept(f)
	retry := func() admin.AdminRentalDetail {
		return ask[admin.AdminRentalDetail](o, "POST", "/rentals/"+r.Id+"/refund/retry", nil)
	}
	giveUp := func(when string) {
		t.Helper()
		for i := range 10 {
			if d := ask[admin.AdminRentalDetail](o, "GET", "/rentals/"+r.Id, nil); d.CanRetryRefund || d.Rental.RefundAttempts != i+1 || d.Rental.RefundFailedAt != nil {
				t.Fatalf("%s, before retry %d: %+v", when, i+1, d)
			}
			o.refused("POST", "/rentals/"+r.Id+"/refund/retry", nil, http.StatusConflict, "INVALID_STATE")
			e.clock.Advance(time.Minute)
			e.checkDue()
		}
		if d := ask[admin.AdminRentalDetail](o, "GET", "/rentals/"+r.Id, nil); !d.CanRetryRefund || d.Rental.RefundAttempts != 11 || d.Rental.RefundFailedAt == nil {
			t.Fatalf("%s, given up: %+v", when, d)
		}
		if e.nextCheck(r.Id) != nil {
			t.Fatalf("%s: still checked", when)
		}
	}
	giveUp("the first round")
	if err := e.app.Rentals.RecordAlerts(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.wantAlert(rental.AlertRefundFailed, r.Id, "B001")

	if d := retry(); d.Rental.State != admin.RentalStateRefunding || d.Rental.RefundAttempts != 1 || d.CanRetryRefund {
		t.Fatalf("restarted while the PG is down: %+v", d)
	}
	giveUp("the second round")
	e.app.MockPG.SetDown(false)
	if d := retry(); d.Rental.State != admin.RentalStateRefunded || d.CanRetryRefund || len(d.Ledger) != 2 {
		t.Fatalf("restarted with the PG back: %+v", d)
	}
	e.wantAllBack(userA, r.Id, 0)
	if err := e.app.Rentals.RecordAlerts(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.wantNoAlerts("refunded")
	rows := e.audits(audit.ActionAdminRefundRetried)
	if len(rows) != 2 || rows[0].Target != "rental:"+r.Id || rows[0].Detail != "아직 확인되지 않음" || rows[1].Detail != "취소됨" {
		t.Fatalf("audit %+v", rows)
	}
}

// PG 화면에서 손으로 취소한 뒤 다시 시작하면, 묻기만 하고 또 취소하지 않는다.
func TestARestartedRefundAsksFirst(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	r := e.stuck(userA, "B001")
	f := &faultyPG{Mock: e.app.MockPG, cancelErr: errors.New("cancel refused")}
	svc := e.rentalsWith(f)
	for range 11 {
		e.clock.Advance(time.Minute)
		due(t, svc)
	}
	if err := e.app.MockPG.Cancel(ctx, r.Id, 1000); err != nil {
		t.Fatal(err)
	}
	cancels := f.cancels.Load()
	got, err := svc.RetryRefund(ctx, r.Id)
	if err != nil || got.State != rental.Refunded {
		t.Fatalf("%+v %v", got, err)
	}
	if f.cancels.Load() != cancels {
		t.Fatal("cancelled a payment the PG had cancelled already")
	}
	e.wantAllBack(userA, r.Id, 0)
}
