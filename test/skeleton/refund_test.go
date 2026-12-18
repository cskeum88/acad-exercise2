package skeleton_test

// 8단계 첫 묶음: 결제 취소와 미수금 (docs/implementation-plan.md 2장 8단계, F36·F40, architecture.md 6.5).
//
//   - 1분이 지나도 잠겨 있으면 결제를 취소하고 그 자전거를 이용 중지한다. 제조사가 답하지 않으면 아무것도 정하지 않는다
//   - 해제 요청을 제조사가 받지 못했으면 결제만 취소하고 자전거는 중지하지 않는다 (사용자 결정 12-15)
//   - 예약이 끝난 뒤에 승인된 카드 결제는 어떤 길로 찾든(조회, PG 통보, 대조, 늦은 응답) 한 번만 취소한다
//   - PG에는 먼저 묻고 취소하며, 안 되면 1분마다 10번 다시 시도한 뒤 멈추고 운영자에게 넘긴다
//   - 추가 요금을 내지 않으면 새로 예약할 수 없고, 내면 바로 풀린다

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"campusmobility/internal/adapter/pg"
	"campusmobility/internal/domain/billing"
	"campusmobility/internal/domain/rental"
	"campusmobility/internal/entry/admin"
	"campusmobility/internal/entry/public"
	"campusmobility/internal/port"
	"campusmobility/internal/wiring"
)

// ---- helpers ----

// stuck pays for a bike whose lock does not open and asks to unlock it.
func (e *env) stuck(user, bike string) public.Rental {
	e.t.Helper()
	if err := e.app.MockVendor.Jam(bike, true); err != nil {
		e.t.Fatal(err)
	}
	r := e.payReserved(user, bike)
	expect(e.t, e.unlock(user, r.Id, bike), http.StatusAccepted, "")
	return r
}

type suspension struct {
	suspended  bool
	reason, by string
}

func (e *env) suspension(bike string) suspension {
	e.t.Helper()
	var s suspension
	if err := e.pool.QueryRow(context.Background(),
		`SELECT suspended, coalesce(suspended_reason, ''), coalesce(suspended_by, '') FROM bikes WHERE id = $1`, bike).
		Scan(&s.suspended, &s.reason, &s.by); err != nil {
		e.t.Fatal(err)
	}
	return s
}

// nextCheck is when the periodic job looks at the rental again, nil: never.
func (e *env) nextCheck(id string) *time.Time {
	e.t.Helper()
	var at *time.Time
	if err := e.pool.QueryRow(context.Background(), `SELECT next_check_at FROM rentals WHERE id = $1`, id).Scan(&at); err != nil {
		e.t.Fatal(err)
	}
	return at
}

func (e *env) pgState(order string) port.PaymentState {
	e.t.Helper()
	i, err := e.app.MockPG.Get(context.Background(), order)
	if err != nil {
		e.t.Fatal(err)
	}
	return i.State
}

func (e *env) wantState(when, id string, want rental.State) {
	e.t.Helper()
	if st := e.state(id); st != want {
		e.t.Fatalf("%s: %s, want %s", when, st, want)
	}
}

func due(t *testing.T, s *rental.Service) {
	t.Helper()
	if err := s.CheckDue(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// ---- 잠금이 풀리지 않음 ----

func TestLockThatDoesNotOpenIsRefundedAndTheBikeSuspended(t *testing.T) {
	e := newEnv(t)
	r := e.stuck(userA, "B001")
	e.clock.Advance(3 * time.Second)
	e.checkDue() // the first query: locked, but the minute is not over
	e.wantState("after 3 seconds", r.Id, rental.Unlocking)
	e.clock.Advance(56*time.Second + 999*time.Millisecond)
	e.checkDue()
	e.wantState("at 59.999 seconds", r.Id, rental.Unlocking)
	if s := e.suspension("B001"); s.suspended || e.pgState(r.Id) != port.PaymentApproved {
		t.Fatalf("acted before the minute was over: %+v", s)
	}
	e.clock.Advance(time.Millisecond)
	e.checkDue()

	got := e.rental(userA, r.Id)
	if got.State != public.Refunded || got.RefundReason == nil || *got.RefundReason != public.RentalRefundReasonUnlockFailed ||
		got.RefundedAt == nil || !got.RefundedAt.Equal(e.clock.Now()) || got.RefundDelayed == nil || *got.RefundDelayed ||
		got.CreditedKrw == nil || *got.CreditedKrw != 0 || got.CardKrw == nil || *got.CardKrw != 1000 {
		t.Fatalf("after one minute: %+v", got)
	}
	if st := e.pgState(r.Id); st != port.PaymentCancelled {
		t.Fatalf("PG says %s, want cancelled", st)
	}
	if l := e.ledgerOf(r.Id); sum(l["prepay_approved"]) != 1000 || sum(l["prepay_refunded"]) != 1000 || len(l) != 2 {
		t.Fatalf("ledger %v", l)
	}
	if b := e.balance(userA); b != 0 {
		t.Fatalf("card money became %d won of credit", b)
	}
	e.checkMoney(r.Id)
	e.wantLedgerEqualsPG("after the refund")
	if s := e.suspension("B001"); s != (suspension{true, rental.SuspendedUnlockFailed, "system"}) {
		t.Fatalf("bike %+v, want suspended by the system", s)
	}

	// 자전거는 아무도 예약할 수 없고, 그 사람은 다른 자전거를 바로 예약할 수 있다.
	if e.availableNow("B001") {
		t.Fatal("the suspended bike is still offered")
	}
	expect(t, e.reserveRaw(userB, "B001"), http.StatusForbidden, "BIKE_UNAVAILABLE")
	e.noCurrent(userA)
	next := e.payReserved(userA, "B002")

	// 뒤늦은 통보(해제됨, PG)는 끝난 건을 되살리지 않는다.
	if err := e.app.MockVendor.Unlock(context.Background(), "B001", r.Id); err != nil {
		t.Fatal(err)
	}
	e.app.MockVendor.Wait()
	e.pgNotice(r.Id, 2)
	e.checkDue()
	e.wantState("after late notices", r.Id, rental.Refunded)
	e.checkMoney(r.Id)
	e.checkMoney(next.Id)

	e.clock.Advance(time.Minute)
	e.reconcile()
	e.wantNoMismatch("a refund both sides know")
}

// 적립금으로 낸 몫은 바로 적립금으로, 카드로 낸 몫은 카드 취소로 돌려준다.
func TestRefundSplitsCreditAndCard(t *testing.T) {
	first := newEnv(t)
	first.earnCredit(userA, "B001")
	first.earnCredit(userB, "B002")

	// 전부 적립금: PG에 취소할 것이 없어 바로 결제 취소됨.
	if err := first.app.MockVendor.Jam("B003", true); err != nil {
		t.Fatal(err)
	}
	all := first.reserve(userA, "B003")
	expect(t, first.unlock(userA, all.Id, "B003"), http.StatusAccepted, "")
	first.clock.Advance(time.Minute)
	first.checkDue()
	if got := first.rental(userA, all.Id); got.State != public.Refunded || *got.CreditedKrw != 1000 || *got.CardKrw != 0 || got.RefundedAt == nil {
		t.Fatalf("paid wholly with credit: %+v", got)
	}
	if b := first.balance(userA); b != 1000 {
		t.Fatalf("balance %d, want the 1000 back", b)
	}
	if st := first.pgState(all.Id); st != port.PaymentNone {
		t.Fatalf("PG has %s for a rental without a card payment", st)
	}
	first.checkMoney(all.Id)

	// 1,500원 중 적립금 1,000원 + 카드 500원.
	rules := writeFeeRules(t, feeRuleJSON(30, 1500, 10, 300, 20000, 5))
	e := first.restart(func(c *wiring.Config) { c.FeeRulesFile = rules })
	mixed := e.stuck(userB, "B004")
	if *mixed.CreditUsedKrw != 1000 || *mixed.CardKrw != 500 {
		t.Fatalf("split %+v", mixed)
	}
	e.clock.Advance(time.Minute)
	e.checkDue()
	if got := e.rental(userB, mixed.Id); got.State != public.Refunded || *got.CreditedKrw != 1000 {
		t.Fatalf("paid with both: %+v", got)
	}
	if l := e.ledgerOf(mixed.Id); sum(l["prepay_refunded"]) != 500 || sum(l["credit_earned"]) != 1000 || e.balance(userB) != 1000 {
		t.Fatalf("ledger %v, balance %d", l, e.balance(userB))
	}
	if st := e.pgState(mixed.Id); st != port.PaymentCancelled {
		t.Fatalf("PG says %s", st)
	}
	e.checkMoney(mixed.Id)
}

// faultyDevice is the mock manufacturer with faults a test switches on.
type faultyDevice struct {
	port.Device
	down     bool
	afterGet func() // runs once after the state was read, before it is answered
}

func (f *faultyDevice) GetStatus(ctx context.Context, bikeID string) (port.BikeStatus, error) {
	if f.down {
		return port.BikeStatus{}, errors.New("manufacturer unreachable")
	}
	st, err := f.Device.GetStatus(ctx, bikeID)
	if hook := f.afterGet; hook != nil {
		f.afterGet = nil
		hook()
	}
	return st, err
}

// 제조사가 답하지 않으면 1분이 지나도 결제를 취소하지도, 중지하지도 않는다. 답이 돌아오면 그 답대로 한다.
func TestSilentManufacturerDecidesNothing(t *testing.T) {
	for _, opens := range []bool{true, false} {
		t.Run(map[bool]string{true: "it had opened", false: "it is locked"}[opens], func(t *testing.T) {
			e := newEnv(t)
			r := e.stuck(userA, "B001")
			dev := &faultyDevice{Device: e.app.MockVendor, down: true}
			svc := e.rentalsOn(e.app.MockPG, dev)
			for range 10 {
				e.clock.Advance(time.Minute)
				due(t, svc)
				e.wantState("without an answer", r.Id, rental.Unlocking)
			}
			if s := e.suspension("B001"); s.suspended || e.pgState(r.Id) != port.PaymentApproved {
				t.Fatalf("decided without an answer: %+v", s)
			}
			want := rental.Refunded
			if opens {
				want = rental.InUse
				e.app.MockVendor.DropNotifications(true)
				if err := e.app.MockVendor.Unlock(context.Background(), "B001", r.Id); err != nil {
					t.Fatal(err)
				}
			}
			dev.down = false
			e.clock.Advance(time.Minute)
			due(t, svc)
			e.wantState("with the answer", r.Id, want)
			if s := e.suspension("B001"); s.suspended == opens {
				t.Fatalf("bike %+v", s)
			}
			e.checkMoney(r.Id)
		})
	}
}

// 장애로 제조사에 닿지 못한 해제 요청: 결제는 똑같이 취소하지만 자전거 탓이 아니므로 중지하지 않는다.
// 그 자전거는 바로 다시 예약되고, 고장이 아니므로 다음 사람의 잠금은 풀린다.
func TestUnlockRequestThatNeverArrivedDoesNotSuspendTheBike(t *testing.T) {
	for name, ask := range map[string]func(*env, public.Rental){
		"refused at once": func(e *env, r public.Rental) {
			e.app.MockVendor.SetDown(true)
			expect(e.t, e.unlock(userA, r.Id, "B001"), http.StatusAccepted, "")
			e.app.MockVendor.SetDown(false)
		},
		"no answer": func(e *env, r public.Rental) {
			cfg := rental.DefaultConfig()
			cfg.DeviceTimeout = 50 * time.Millisecond
			svc := e.rentalsCfg(e.app.MockPG, &deafDevice{silentDevice{Device: e.app.MockVendor}}, cfg)
			if got, err := svc.RequestUnlock(context.Background(), e.personOf(r.Id), r.Id, "B001"); err != nil || got.State != rental.Unlocking {
				e.t.Fatalf("unlock: %+v, %v", got, err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			r := e.payReserved(userA, "B001")
			ask(e, r)
			e.clock.Advance(time.Minute - time.Millisecond)
			e.checkDue()
			e.wantState("before the minute is over", r.Id, rental.Unlocking)
			e.clock.Advance(time.Millisecond)
			e.checkDue()

			if got := e.rental(userA, r.Id); got.State != public.Refunded || *got.RefundReason != public.RentalRefundReasonUnlockFailed {
				t.Fatalf("after one minute: %+v", got)
			}
			if st := e.pgState(r.Id); st != port.PaymentCancelled {
				t.Fatalf("PG says %s, want cancelled", st)
			}
			e.checkMoney(r.Id)
			if s := e.suspension("B001"); s != (suspension{}) {
				t.Fatalf("bike %+v, want not suspended", s)
			}
			if !e.availableNow("B001") {
				t.Fatal("the bike is not offered again")
			}
			e.ride(userB, "B001") // nothing is wrong with it
		})
	}
}

// 풀렸다는 통보가 해제 요청의 답보다 먼저 처리돼도 제조사가 받았다는 기록은 남는다.
func TestAcceptedUnlockRequestIsRecorded(t *testing.T) {
	e := newEnv(t)
	r := e.payReserved(userA, "B001")
	dev := &earlyDevice{Device: e.app.MockVendor, notice: func() {
		if err := e.app.Rentals.HandleVendorNotice(context.Background(), "B001", r.Id); err != nil {
			t.Error(err)
		}
	}}
	e.app.MockVendor.DropNotifications(true)
	got, err := e.rentalsOn(e.app.MockPG, dev).RequestUnlock(context.Background(), e.personOf(r.Id), r.Id, "B001")
	if err != nil || got.State != rental.InUse {
		t.Fatalf("unlock: %+v, %v", got, err)
	}
	var accepted *time.Time
	if err := e.pool.QueryRow(context.Background(), `SELECT unlock_accepted_at FROM rentals WHERE id = $1`, r.Id).Scan(&accepted); err != nil {
		t.Fatal(err)
	}
	if accepted == nil || !accepted.Equal(e.clock.Now()) {
		t.Fatalf("accepted at %v, want %s", accepted, e.clock.Now())
	}
}

// earlyDevice notifies before it answers the unlock request.
type earlyDevice struct {
	port.Device
	notice func()
}

func (d *earlyDevice) Unlock(ctx context.Context, bikeID, requestID string) error {
	err := d.Device.Unlock(ctx, bikeID, requestID)
	d.notice()
	return err
}

// 잠겨 있다는 답을 받은 바로 그 순간에 풀렸다는 통보가 먼저 처리되면, 이용 중이 이긴다: 취소도 중지도 없다.
func TestUnlockAtTheLastMomentWins(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	r := e.stuck(userA, "B001")
	dev := &faultyDevice{Device: e.app.MockVendor}
	dev.afterGet = func() {
		e.app.MockVendor.DropNotifications(true)
		if err := errors.Join(e.app.MockVendor.Unlock(ctx, "B001", r.Id), e.app.Rentals.HandleVendorNotice(ctx, "B001", r.Id)); err != nil {
			t.Error(err)
		}
	}
	e.clock.Advance(time.Minute)
	due(t, e.rentalsOn(e.app.MockPG, dev))
	e.wantState("both at once", r.Id, rental.InUse)
	if s := e.suspension("B001"); s.suspended || e.pgState(r.Id) != port.PaymentApproved {
		t.Fatalf("refunded a ride in progress: %+v", s)
	}
	e.checkMoney(r.Id)
}

// 운영자가 이미 중지한 자전거면 운영자의 사유를 덮어쓰지 않는다.
func TestUnlockFailureKeepsTheOperatorsReason(t *testing.T) {
	e := newEnv(t)
	r := e.stuck(userA, "B001")
	if _, err := e.pool.Exec(context.Background(), `UPDATE bikes SET suspended = true, suspended_reason = '점검', suspended_by = 'admin', suspended_at = $1
		WHERE id = 'B001'`, e.clock.Now()); err != nil {
		t.Fatal(err)
	}
	e.clock.Advance(time.Minute)
	e.checkDue()
	e.wantState("after one minute", r.Id, rental.Refunded)
	if s := e.suspension("B001"); s != (suspension{true, "점검", "admin"}) {
		t.Fatalf("bike %+v, want the operator's reason", s)
	}
}

// 운영자는 자동으로 중지된 자전거와 사유를 보고, 고친 뒤 다시 풀 수 있다.
func TestOperatorSeesAndResumesTheSuspendedBike(t *testing.T) {
	e := newAdminEnv(t, nil)
	o := e.operator()
	o.enroll()
	e.stuck(userA, "B001")
	e.clock.Advance(time.Minute)
	e.checkDue()

	res := o.do("GET", "/admin/api/v1/bikes", nil)
	expect(t, res, http.StatusOK, "")
	b := adminBike(t, decode[admin.AdminBikeList](t, res), "B001")
	if b.Status != admin.AdminBikeStatusSuspended || b.SuspendedBy == nil || *b.SuspendedBy != "system" ||
		b.SuspendedReason == nil || *b.SuspendedReason != rental.SuspendedUnlockFailed || b.SuspendedAt == nil {
		t.Fatalf("B001 %+v", b)
	}
	expect(t, o.do("POST", "/admin/api/v1/bikes/B001/resume", admin.ReasonRequest{Reason: "자물쇠 수리"}), http.StatusOK, "")
	ride := e.ride(userB, "B001")
	e.wantState("after the repair", ride.Id, rental.InUse)
}

// ---- 취소를 다시 시도하기 ----

// PG가 취소를 거절하면 1분마다 10번 다시 시도하고 멈춘다. 매번 먼저 묻는다. 그 뒤 PG에서 취소되면 통보로 끝난다.
func TestRefundIsRetriedTenTimesThenHandedToTheOperator(t *testing.T) {
	e := newEnv(t)
	r := e.stuck(userA, "B001")
	f := &faultyPG{Mock: e.app.MockPG, cancelErr: errors.New("cancel refused")}
	svc := e.rentalsWith(f)
	e.clock.Advance(time.Minute)
	due(t, svc)
	for retry := range 10 {
		if n := int(f.cancels.Load()); n != retry+1 {
			t.Fatalf("%d cancel requests before retry %d", n, retry+1)
		}
		got := e.rental(userA, r.Id)
		if got.State != public.Refunding || *got.RefundDelayed || got.RefundedAt != nil || *got.RefundReason != public.RentalRefundReasonUnlockFailed {
			t.Fatalf("before retry %d: %+v", retry+1, got)
		}
		e.checkMoney(r.Id)
		e.clock.Advance(59 * time.Second)
		due(t, svc) // not yet
		e.clock.Advance(time.Second)
		due(t, svc)
	}
	if c, g := f.cancels.Load(), f.gets.Load(); c != 11 || g < c {
		t.Fatalf("%d cancel requests after %d questions, want 1 + 10 and a question before each", c, g)
	}
	got := e.rental(userA, r.Id)
	if got.State != public.Refunding || !*got.RefundDelayed {
		t.Fatalf("after ten retries: %+v", got)
	}

	// 멈췄다: 시간이 가도, 다시 켜도 더 시도하지 않는다. 이용자는 다른 자전거를 쓸 수 있다.
	if at := e.nextCheck(r.Id); at != nil {
		t.Fatalf("still checked at %s", at)
	}
	if err := svc.ResumeAfterRestart(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.clock.Advance(time.Hour)
	due(t, svc)
	if n := f.cancels.Load(); n != 11 {
		t.Fatalf("%d cancel requests, want no more than 11", n)
	}
	e.payReserved(userA, "B002")
	e.reconcile()
	e.wantNoMismatch("both sides still say approved")

	// 운영자가 PG에서 취소하면 통보를 받고 다시 조회해 끝낸다.
	if err := e.app.MockPG.Cancel(context.Background(), r.Id, 1000); err != nil {
		t.Fatal(err)
	}
	e.pgNotice(r.Id, 2)
	if got := e.rental(userA, r.Id); got.State != public.Refunded || *got.RefundDelayed || got.RefundedAt == nil {
		t.Fatalf("after the notice: %+v", got)
	}
	e.checkMoney(r.Id)
	e.wantLedgerEqualsPG("at the end")
}

// 취소는 됐는데 답이 끊기면, 다시 취소하지 않고 조회로 확인해 끝낸다.
func TestRefundWithALostAnswerCancelsOnce(t *testing.T) {
	e := newEnv(t)
	r := e.stuck(userA, "B001")
	f := &faultyPG{Mock: e.app.MockPG, cancelErr: errors.New("answer lost"), cancelsAnyway: true}
	e.clock.Advance(time.Minute)
	due(t, e.rentalsWith(f))
	e.wantState("answer lost", r.Id, rental.Refunded)
	if n := f.cancels.Load(); n != 1 {
		t.Fatalf("%d cancel requests, want 1", n)
	}
	e.checkMoney(r.Id)
}

// PG에 닿지 않는 동안은 취소를 보내지 않고 기다린다. 그사이 서버를 다시 켜도 이어서 끝낸다.
func TestRefundWaitsForThePGAndSurvivesARestart(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	r := e.stuck(userA, "B001")
	f := &faultyPG{Mock: e.app.MockPG, down: true}
	e.clock.Advance(time.Minute)
	due(t, e.rentalsWith(f))
	e.wantState("PG unreachable", r.Id, rental.Refunding)
	if n := f.cancels.Load(); n != 0 {
		t.Fatalf("%d cancel requests without knowing the state", n)
	}
	if s := e.suspension("B001"); !s.suspended {
		t.Fatal("the bike waits for the PG")
	}
	if _, err := e.pool.Exec(ctx, `UPDATE rentals SET next_check_at = NULL WHERE id = $1`, r.Id); err != nil {
		t.Fatal(err)
	}
	if err := e.app.Rentals.ResumeAfterRestart(ctx); err != nil {
		t.Fatal(err)
	}
	e.checkDue()
	e.wantState("after the restart", r.Id, rental.Refunded)
	e.checkMoney(r.Id)
}

// 시도 횟수를 다 적고 꺼졌으면, 다시 켜서 한 번 더 시도하지 않고 운영자에게 넘긴다.
func TestRefundStoppedBeforeGivingUpIsHandedOver(t *testing.T) {
	e := newEnv(t)
	r := e.stuck(userA, "B001")
	f := &faultyPG{Mock: e.app.MockPG, down: true}
	svc := e.rentalsWith(f)
	e.clock.Advance(time.Minute)
	due(t, svc)
	if _, err := e.pool.Exec(context.Background(), `UPDATE rentals SET refund_attempts = 11 WHERE id = $1`, r.Id); err != nil {
		t.Fatal(err)
	}
	f.down = false
	e.clock.Advance(time.Minute)
	due(t, svc)
	if got := e.rental(userA, r.Id); got.State != public.Refunding || !*got.RefundDelayed || f.cancels.Load() != 0 {
		t.Fatalf("%+v after %d cancel requests", got, f.cancels.Load())
	}
}

// 같은 건을 동시에 여러 번 확인해도 취소 요청도, 원장의 취소도, 적립도 한 번이다.
func TestConcurrentRefundChecksCancelOnce(t *testing.T) {
	first := newEnv(t)
	first.earnCredit(userA, "B005")
	rules := writeFeeRules(t, feeRuleJSON(30, 1500, 10, 300, 20000, 5))
	e := first.restart(func(c *wiring.Config) { c.FeeRulesFile = rules })
	r := e.stuck(userA, "B001")
	f := &faultyPG{Mock: e.app.MockPG}
	svc := e.rentalsWith(f)
	e.clock.Advance(time.Minute)
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			ctx := context.Background()
			var err error
			switch i % 3 {
			case 0:
				err = svc.HandleVendorNotice(ctx, "B001", r.Id)
			case 1:
				err = svc.HandlePaymentNotice(ctx, r.Id)
			default:
				err = svc.CheckDue(ctx)
			}
			if err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	e.wantState("after 16 checks at once", r.Id, rental.Refunded)
	if n := f.cancels.Load(); n != 1 {
		t.Fatalf("%d cancel requests, want 1", n)
	}
	e.checkMoney(r.Id) // every ledger kind at most once
}

// 두 확인이 같은 건을 함께 집어도 시도는 한 번이다: 먼저 읽어 둔 쪽은 횟수가 달라진 것을 보고 물러난다.
func TestOverlappingRetriesCountAsOne(t *testing.T) {
	e := newEnv(t)
	f := &faultyPG{Mock: e.app.MockPG, cancelErr: errors.New("cancel refused")} // every attempt sends a request
	svc := e.rentalsWith(f)
	a := e.stuck(userA, "B001")
	e.clock.Advance(time.Second)
	b := e.stuck(userB, "B002")
	e.clock.Advance(59 * time.Second)
	due(t, svc) // the first attempt for a
	e.clock.Advance(time.Second)
	due(t, svc) // the first attempt for b
	if n := f.cancels.Load(); n != 2 {
		t.Fatalf("%d cancel requests for two first attempts", n)
	}

	// 한 확인이 a, b 를 함께 읽고 a 를 처리하는 사이 다른 확인이 b 를 먼저 시도한다.
	e.clock.Advance(time.Minute)
	f.onGet = func() { due(t, svc) }
	due(t, svc)
	for _, r := range []public.Rental{a, b} {
		var attempts int
		if err := e.pool.QueryRow(context.Background(), `SELECT refund_attempts FROM rentals WHERE id = $1`, r.Id).Scan(&attempts); err != nil {
			t.Fatal(err)
		}
		if attempts != 2 {
			t.Errorf("%s: %d attempts counted, want 2", r.BikeId, attempts)
		}
	}
	if n := f.cancels.Load(); n != 4 {
		t.Fatalf("%d cancel requests, want 2 for each rental", n)
	}
}

// ---- 늦은 승인 ----

// 승인 결과를 모르면 마감 뒤 1분까지만 자전거를 잡아 둔다. 그 뒤 예약을 끝내고 계속 물어, 승인됐으면 취소한다.
func TestUnknownApprovalEndsAfterOneMoreMinute(t *testing.T) {
	first := newEnv(t)
	first.earnCredit(userA, "B005")
	rules := writeFeeRules(t, feeRuleJSON(30, 1500, 10, 300, 20000, 5))
	e := first.restart(func(c *wiring.Config) { c.FeeRulesFile = rules })
	f := &faultyPG{Mock: e.app.MockPG, down: true}
	svc := e.rentalsWith(f)

	r := e.reserve(userA, "B001") // 적립금 1,000원 + 카드 500원
	e.clock.Advance(2*time.Minute + 50*time.Second)
	e.app.MockPG.SetLoseNextApproveResponse(true)
	expect(t, e.pay(userA, r.Id, pg.MockAuthOK), http.StatusAccepted, "")
	limit := r.PaymentDeadline.Add(time.Minute)
	for e.clock.Now().Before(limit.Add(-time.Second)) {
		e.clock.Advance(time.Second)
		due(t, svc)
		if st := e.state(r.Id); st != rental.PaymentPending {
			t.Fatalf("%s before the limit: %s", limit.Sub(e.clock.Now()), st)
		}
	}
	e.clock.Advance(time.Second)
	due(t, svc)
	got := e.rental(userA, r.Id)
	if got.State != public.Cancelled || *got.EndReason != public.RentalEndReasonPaymentTimeout || *got.CreditedKrw != 1000 || got.RefundReason != nil {
		t.Fatalf("at the limit: %+v", got)
	}
	if !e.availableNow("B001") {
		t.Fatal("the bike is still held")
	}
	e.checkMoney(r.Id)
	e.clock.Advance(5 * time.Minute)
	due(t, svc)
	e.wantState("the PG is still silent", r.Id, rental.Cancelled)

	f.down = false
	e.clock.Advance(time.Minute)
	due(t, svc)
	got = e.rental(userA, r.Id)
	if got.State != public.Refunded || *got.RefundReason != public.RentalRefundReasonLateApproval || *got.CreditedKrw != 1000 || got.RefundedAt == nil {
		t.Fatalf("approved after all: %+v", got)
	}
	if b := e.balance(userA); b != 1000 {
		t.Fatalf("balance %d: the credit part was given back twice or not at all", b)
	}
	if s := e.suspension("B001"); s.suspended {
		t.Fatal("a late approval is not the bike's fault")
	}
	if st := e.pgState(r.Id); st != port.PaymentCancelled {
		t.Fatalf("PG says %s, want cancelled", st)
	}
	e.checkMoney(r.Id)
}

// PG가 "승인 없음"이라고 하면 더 묻지 않는다.
func TestUnknownApprovalThatNeverHappened(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	f := &faultyPG{Mock: e.app.MockPG, down: true}
	svc := e.rentalsWith(f)
	r := e.reserve(userA, "B001")
	if _, err := e.pool.Exec(ctx, `UPDATE rentals SET approval_requested_at = $2, next_check_at = $2 WHERE id = $1`, r.Id, e.clock.Now()); err != nil {
		t.Fatal(err)
	}
	e.clock.Advance(4 * time.Minute)
	due(t, svc)
	e.wantState("no answer for a minute after the deadline", r.Id, rental.Cancelled)
	if e.nextCheck(r.Id) == nil {
		t.Fatal("nobody asks the PG any more")
	}
	f.down = false
	e.clock.Advance(time.Minute)
	due(t, svc)
	e.wantState("never approved", r.Id, rental.Cancelled)
	if at := e.nextCheck(r.Id); at != nil {
		t.Fatalf("still checked at %s", at)
	}
	e.checkMoney(r.Id)
}

// PG 통보로도 늦은 승인을 찾는다. 같은 통보가 여러 번 와도 한 번만 취소한다.
// 예약됐다가 이용자가 취소한 건은 그 결제를 이미 적립했으므로 통보가 와도 카드를 취소하지 않는다.
func TestPGNoticeRefundsALateApprovalOnce(t *testing.T) {
	e := newEnv(t)
	late := e.lateApproval(userA, "B001")
	credited := e.earnCredit(userB, "B002")
	e.pgNotice(late.Id, 3)
	e.pgNotice(credited.Id, 3)
	e.checkDue()
	e.wantState("late approval", late.Id, rental.Refunded)
	e.wantState("cancelled by the user", credited.Id, rental.Cancelled)
	if st := e.pgState(credited.Id); st != port.PaymentApproved || e.balance(userB) != 1000 {
		t.Fatalf("the user got the money twice: PG %s, balance %d", st, e.balance(userB))
	}
	if got := e.rental(userA, late.Id); *got.RefundReason != public.RentalRefundReasonLateApproval || got.EndReason == nil || *got.EndReason != public.RentalEndReasonPaymentTimeout {
		t.Fatalf("late approval: %+v", got)
	}
	e.checkMoney(late.Id)
	e.checkMoney(credited.Id)
	e.wantLedgerEqualsPG("after the notices")
}

// PG가 승인하는 사이 예약이 끝나면, 승인 응답을 받은 그 요청이 바로 결제를 취소한다.
func TestApprovalAnsweredAfterTheReservationEnded(t *testing.T) {
	e := newEnv(t)
	r := e.reserve(userA, "B001")
	e.clock.Advance(2*time.Minute + 59*time.Second)
	f := &faultyPG{Mock: e.app.MockPG, beforeApprove: func() {
		e.clock.Advance(4 * time.Second)
		e.checkDue() // the PG knows no approval yet and the deadline is over
		e.wantState("before the approval", r.Id, rental.Cancelled)
	}}
	got, err := e.rentalsWith(f).ConfirmPayment(context.Background(), e.personOf(r.Id), r.Id, pg.MockAuthOK)
	if err != nil || got.State != rental.Refunded || got.RefundReason != rental.RefundLateApproval {
		t.Fatalf("answer: %+v %v", got, err)
	}
	if n := f.cancels.Load(); n != 1 || !e.availableNow("B001") {
		t.Fatalf("%d cancel requests, bike free %v", n, e.availableNow("B001"))
	}
	e.checkMoney(r.Id)
	e.wantLedgerEqualsPG("after the answer")
}

// ---- 대조 ----

// 원장에는 취소로 적혔는데 PG에는 승인으로 남아 있으면 표시한다.
// 운영자가 PG에서 취소했는데 통보가 끊기면 대조가 찾고, 대여 모듈이 다시 조회해 끝낸다.
func TestReconciliationKnowsRefunds(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	done := e.stuck(userA, "B001")
	open := e.stuck(userB, "B002")
	e.clock.Advance(time.Minute)
	f := &faultyPG{Mock: e.app.MockPG, cancelErr: errors.New("cancel refused")}
	if err := e.rentalsWith(f).HandleVendorNotice(ctx, "B002", open.Id); err != nil {
		t.Fatal(err)
	}
	e.checkDue()
	e.wantState("refunded", done.Id, rental.Refunded)
	e.wantState("the PG refused", open.Id, rental.Refunding)

	odd := &oddPG{Mock: e.app.MockPG, change: func(id string, i port.PaymentInfo) port.PaymentInfo {
		if id == done.Id {
			i.State = port.PaymentApproved
		}
		return i
	}}
	e.clock.Advance(time.Minute)
	if err := e.reconcilerWith(odd, testWriter{t}).Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	m := e.wantMismatch(billing.MismatchPGNotCancelled, done.Id)
	if krw(m.PGKRW) != 1000 || krw(m.LedgerKRW) != 1000 || m.Detail == "" {
		t.Fatalf("mismatch %+v", m)
	}
	if err := e.app.Rentals.SettleMismatches(ctx); err != nil { // an operator must look: nothing to settle here
		t.Fatal(err)
	}
	e.wantState("still refunded", done.Id, rental.Refunded)
	e.reconcile()
	e.wantNoMismatch("once the PG agrees")

	if err := e.app.MockPG.Cancel(ctx, open.Id, 1000); err != nil {
		t.Fatal(err)
	}
	e.clock.Advance(59 * time.Second)
	e.reconcile()
	e.wantNoMismatch("the refund may still be on its way into the ledger")
	e.clock.Advance(3 * time.Minute)
	e.reconcile()
	e.wantMismatch(billing.MismatchPGCancelled, open.Id)
	if err := e.app.Rentals.SettleMismatches(ctx); err != nil {
		t.Fatal(err)
	}
	e.wantState("settled by the reconciliation", open.Id, rental.Refunded)
	e.reconcile()
	e.wantNoMismatch("at the end")
	e.checkMoney(open.Id)
	e.wantLedgerEqualsPG("at the end")
}

// testWriter sends log lines to the test log.
type testWriter struct{ t *testing.T }

func (w testWriter) Write(p []byte) (int, error) {
	w.t.Logf("%s", p)
	return len(p), nil
}

// ---- 미수금 ----

// 추가 요금을 내지 않으면 어느 자전거도 예약할 수 없다. 카드가 거절되면 그대로이고, 내면 바로 풀린다.
func TestUnpaidExtraFareBlocksReservations(t *testing.T) {
	e := newEnv(t)
	owed := e.rideFor(userA, "B001", 47*time.Minute)
	if owed.State != public.Due {
		t.Fatalf("after 47 minutes: %s", owed.State)
	}
	var before int
	count := func() (n int) {
		if err := e.pool.QueryRow(context.Background(), `SELECT count(*) FROM rentals`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before = count()
	expect(t, e.reserveRaw(userA, "B001"), http.StatusConflict, "UNPAID_FARE")
	expect(t, e.reserveRaw(userA, "B002"), http.StatusConflict, "UNPAID_FARE")
	expect(t, e.payExtra(userA, owed.Id, pg.MockAuthDecline), http.StatusPaymentRequired, "PAYMENT_DECLINED")
	e.clock.Advance(24 * time.Hour)
	expect(t, e.reserveRaw(userA, "B002"), http.StatusConflict, "UNPAID_FARE")
	if n := count(); n != before || !e.availableNow("B002") {
		t.Fatalf("a refused reservation left something behind: %d rentals, want %d", n, before)
	}
	if cur := e.current(userA); cur.Id != owed.Id || cur.State != public.Due || cur.ExtraCheckout == nil {
		t.Fatalf("the screen has no way to pay: %+v", cur)
	}
	e.reserve(userB, "B001") // another person is not affected

	expect(t, e.payExtra(userA, owed.Id, pg.MockAuthOK), http.StatusOK, "")
	e.payReserved(userA, "B002")
	e.checkMoney(owed.Id)
}

// 요금이 정해지기 전(반납 처리 중)에 예약하면 진행 중인 건으로 거절한다. 같은 순간에 겹쳐도 DB 규칙이 막는다.
func TestNoSecondRentalWhileReturning(t *testing.T) {
	e := newEnv(t)
	r := e.ride(userA, "B001")
	if _, err := e.pool.Exec(context.Background(), `UPDATE rentals SET state = 'returning', next_check_at = NULL WHERE id = $1`, r.Id); err != nil {
		t.Fatal(err)
	}
	expect(t, e.reserveRaw(userA, "B002"), http.StatusConflict, "ALREADY_RENTING")
}
