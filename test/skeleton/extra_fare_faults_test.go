package skeleton_test

// 추가 요금 결제에서 PG가 이상하게 답하거나 요청이 겹칠 때 (3단계).
// 모의 PG를 감싼 faultyPG 로 대여 모듈을 따로 만들어 부른다. 주기 작업은 앱의 대여 모듈(e.checkDue)이 한다.

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"campusmobility/internal/adapter/pg"
	"campusmobility/internal/domain/billing"
	"campusmobility/internal/domain/rental"
	"campusmobility/internal/entry/public"
	"campusmobility/internal/port"
)

// faultyPG is the mock PG with faults a test switches on.
type faultyPG struct {
	*pg.Mock
	prepareDown  bool   // Prepare fails (PG unreachable)
	onPrepare    func() // runs once before the next Prepare
	reportAmount int64  // Approve answers this amount instead of the approved one
	afterApprove func() // runs once after the next Approve

	// Faults of the refund (refund_test.go). Set them while nothing runs.
	beforeApprove func() // runs once before the next Approve reaches the PG
	onGet         func() // runs once before the next Get
	down          bool   // Get and Cancel fail (PG unreachable)
	cancelErr     error  // Cancel answers this error…
	cancelsAnyway bool   // …although it cancelled
	cancels       atomic.Int32
	gets          atomic.Int32
}

var errPGDown = errors.New("pg unreachable")

func (f *faultyPG) Get(ctx context.Context, orderID string) (port.PaymentInfo, error) {
	f.gets.Add(1)
	if hook := f.onGet; hook != nil {
		f.onGet = nil
		hook()
	}
	if f.down {
		return port.PaymentInfo{}, errPGDown
	}
	return f.Mock.Get(ctx, orderID)
}

func (f *faultyPG) Cancel(ctx context.Context, orderID string, amountKRW int64) error {
	f.cancels.Add(1)
	if f.down {
		return errPGDown
	}
	if f.cancelErr != nil && !f.cancelsAnyway {
		return f.cancelErr
	}
	if err := f.Mock.Cancel(ctx, orderID, amountKRW); err != nil {
		return err
	}
	return f.cancelErr
}

func (f *faultyPG) Prepare(ctx context.Context, orderID string, amountKRW int64) (port.Checkout, error) {
	if hook := f.onPrepare; hook != nil {
		f.onPrepare = nil
		hook()
	}
	if f.prepareDown {
		return port.Checkout{}, errPGDown
	}
	return f.Mock.Prepare(ctx, orderID, amountKRW)
}

func (f *faultyPG) Approve(ctx context.Context, orderID, authToken string, amountKRW int64) (port.Approval, error) {
	if hook := f.beforeApprove; hook != nil {
		f.beforeApprove = nil
		hook()
	}
	a, err := f.Mock.Approve(ctx, orderID, authToken, amountKRW)
	if hook := f.afterApprove; hook != nil {
		f.afterApprove = nil
		hook()
	}
	if f.reportAmount != 0 {
		a.AmountKRW = f.reportAmount
	}
	return a, err
}

// rentalsWith builds a rental module on the same database and clock whose
// billing talks to pay.
func (e *env) rentalsWith(pay port.Payment) *rental.Service {
	return e.rentalsOn(pay, e.app.MockVendor)
}

func (e *env) rentalsOn(pay port.Payment, dev port.Device) *rental.Service {
	return e.rentalsCfg(pay, dev, rental.DefaultConfig())
}

func (e *env) rentalsCfg(pay port.Payment, dev port.Device, cfg rental.Config) *rental.Service {
	return e.rentalsAt(e.clock, pay, dev, cfg)
}

func (e *env) rentalsAt(clk port.Clock, pay port.Payment, dev port.Device, cfg rental.Config) *rental.Service {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	return rental.New(rental.Deps{
		Pool:      e.pool,
		Billing:   billing.New(e.pool, pay, log),
		Discovery: e.app.Discovery,
		Device:    dev,
		Clock:     clk,
		Log:       log,
	}, cfg)
}

// personOf is the person id the rental belongs to (the service takes it, not the 학번).
func (e *env) personOf(id string) string {
	e.t.Helper()
	var who string
	if err := e.pool.QueryRow(context.Background(), `SELECT user_id FROM rentals WHERE id = $1`, id).Scan(&who); err != nil {
		e.t.Fatal(err)
	}
	return who
}

// extraPaidRows counts the ledger's extra fare card payments of a rental.
func (e *env) extraPaidRows(id string) int {
	e.t.Helper()
	var n int
	if err := e.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM ledger_entries WHERE rental_id = $1 AND kind = 'extra_paid'`, id).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

// PG에 닿지 않으면 503: 승인을 요청하지 않고, 미수금 그대로, 화면에는 결제창 없이 보인다.
func TestExtraFarePGUnreachable(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	r := e.rideFor(userA, "B002", 47*time.Minute)
	f := &faultyPG{Mock: e.app.MockPG, prepareDown: true}
	svc := e.rentalsWith(f)
	who := e.personOf(r.Id)

	if _, err := svc.PayExtraFare(ctx, who, r.Id, pg.MockAuthOK); !errors.Is(err, rental.ErrPaymentUnavailable) {
		t.Fatalf("pay with the PG down: %v, want PAYMENT_UNAVAILABLE", err)
	}
	got, err := svc.Get(ctx, who, r.Id)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != rental.Due || got.ExtraCheckout != nil || got.ExtraApprovalAsked != nil {
		t.Fatalf("after the PG failed: state %s, checkout %+v, asked %v", got.State, got.ExtraCheckout, got.ExtraApprovalAsked)
	}
	if n := e.extraApprovals(r.Id); n != 0 {
		t.Fatalf("%d approvals with the PG down", n)
	}

	f.prepareDown = false // the PG is back: paying works
	paid, err := svc.PayExtraFare(ctx, who, r.Id, pg.MockAuthOK)
	if err != nil || paid.State != rental.Settled || paid.ExtraPaidAt == nil {
		t.Fatalf("pay after the PG is back: %+v %v", paid, err)
	}
	e.checkMoney(r.Id)
}

// 승인 응답의 금액이 다르면 믿지 않고(정산하지 않음) 기다린다. 주기 작업이 PG에 조회해 실제 승인 금액이 맞으면 정산한다.
func TestExtraFareApprovalAnswerWithWrongAmount(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	r := e.rideFor(userA, "B003", 47*time.Minute)
	f := &faultyPG{Mock: e.app.MockPG, reportAmount: 500}
	svc := e.rentalsWith(f)
	who := e.personOf(r.Id)

	got, err := svc.PayExtraFare(ctx, who, r.Id, pg.MockAuthOK)
	if err != nil || got.State != rental.Due || got.ExtraApprovalAsked == nil {
		t.Fatalf("approval answered 500 for 600: %+v %v, want due and waiting", got, err)
	}
	if n := e.extraPaidRows(r.Id); n != 0 {
		t.Fatalf("recorded %d extra payments on a wrong amount", n)
	}
	expect(t, e.payExtra(userA, r.Id, pg.MockAuthOK), 409, "PAYMENT_IN_PROGRESS")
	e.checkMoney(r.Id)

	e.clock.Advance(time.Minute)
	e.checkDue() // Status: the PG holds 600 approved
	if st := e.rental(userA, r.Id); st.State != public.Settled || st.ExtraPaidAt == nil {
		t.Fatalf("after the job: %s, paid at %v", st.State, st.ExtraPaidAt)
	}
	if n, p := e.extraApprovals(r.Id), e.extraPaidRows(r.Id); n != 1 || p != 1 {
		t.Fatalf("approvals %d, ledger rows %d, want 1 and 1", n, p)
	}
	e.checkMoney(r.Id)
}

// 승인 응답이 늦게 오는 사이 주기 작업이 먼저 정산해도, 응답을 받은 요청은 정산된 이용 건을 그대로 돌려주고 원장은 한 번만 적는다.
func TestExtraFareJobSettlesBeforeTheAnswer(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	r := e.rideFor(userA, "B006", 47*time.Minute)
	f := &faultyPG{Mock: e.app.MockPG}
	f.afterApprove = func() {
		e.clock.Advance(time.Minute)
		e.checkDue()
		if st := e.state(r.Id); st != "settled" {
			t.Errorf("the job did not settle first: %s", st)
		}
	}
	svc := e.rentalsWith(f)

	got, err := svc.PayExtraFare(ctx, e.personOf(r.Id), r.Id, pg.MockAuthOK)
	if err != nil || got.State != rental.Settled || got.ExtraPaidAt == nil {
		t.Fatalf("pay answered after the job: %+v %v", got, err)
	}
	if n, p := e.extraApprovals(r.Id), e.extraPaidRows(r.Id); n != 1 || p != 1 {
		t.Fatalf("approvals %d, ledger rows %d, want 1 and 1", n, p)
	}
	e.checkMoney(r.Id)
}

// 두 요청이 겹쳐 다른 요청이 먼저 "승인 요청함"을 적으면, 늦은 요청은 PG에 승인을 묻지 않고 PAYMENT_IN_PROGRESS.
func TestExtraFareSecondRequestLosesTheMark(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	r := e.rideFor(userA, "B007", 47*time.Minute)
	f := &faultyPG{Mock: e.app.MockPG}
	f.onPrepare = func() { e.markExtraAsked(r.Id) } // the other request marks while this one prepares
	svc := e.rentalsWith(f)

	if _, err := svc.PayExtraFare(ctx, e.personOf(r.Id), r.Id, pg.MockAuthOK); !errors.Is(err, rental.ErrPaymentInProgress) {
		t.Fatalf("late request: %v, want PAYMENT_IN_PROGRESS", err)
	}
	if n := e.extraApprovals(r.Id); n != 0 {
		t.Fatalf("the late request asked the PG: %d approvals", n)
	}
	e.checkMoney(r.Id)
}

// 확인 시각만 남고 "승인 요청함"이 없는 미수금(요청이 거절로 끝난 직후)은 주기 작업이 확인 시각만 지운다.
func TestExtraFareJobWithNothingToCheck(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	r := e.rideFor(userA, "B010", 47*time.Minute)
	if _, err := e.pool.Exec(ctx, `UPDATE rentals SET next_check_at = $2 WHERE id = $1`, r.Id, e.clock.Now()); err != nil {
		t.Fatal(err)
	}
	e.checkDue()
	var next *time.Time
	if err := e.pool.QueryRow(ctx, `SELECT next_check_at FROM rentals WHERE id = $1`, r.Id).Scan(&next); err != nil {
		t.Fatal(err)
	}
	if st := e.state(r.Id); st != "due" || next != nil {
		t.Fatalf("state %s, next check %v: want due with no check", st, next)
	}
	expect(t, e.payExtra(userA, r.Id, pg.MockAuthOK), 200, "")
	e.checkMoney(r.Id)
}
