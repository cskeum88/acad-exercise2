package skeleton_test

// 3단계 반납과 요금: 추가 요금 결제 (docs/implementation-plan.md 2장 3단계, F11, architecture.md 6.5 미수금 → 정산 완료).
//
//   - 47분 = 1,600원. 선결제 1,000원 뒤 600원이 미수금이고, 원장에 미수금 한 줄이 반납과 함께 적힌다
//   - 거절된 카드는 미수금 그대로, 승인되면 정산 완료와 원장의 추가 요금 결제가 한 트랜잭션
//   - 승인 결과를 모르면 202, 주기 작업이 PG에 조회해 마무리한다. 기다리는 동안의 새 요청은 PAYMENT_IN_PROGRESS
//   - PG 주문번호는 <이용 건 번호>-x. 같은 요청이 여러 번 와도 한 번만 승인·기록한다
//   - 모든 경우에 금액 식(checkMoney)이 맞는다

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"campusmobility/internal/adapter/pg"
	"campusmobility/internal/entry/public"
	"campusmobility/internal/port"
)

func (e *env) payExtra(user, id, token string) resp {
	return e.call(user, "POST", "/api/v1/rentals/"+id+"/extra-payment", public.ConfirmPaymentRequest{AuthToken: token}, nil)
}

// rideFor rides a bike for d by the manual clock, locks it and waits for the
// return to finish (due or settled).
func (e *env) rideFor(user, bike string, d time.Duration) public.Rental {
	e.t.Helper()
	r := e.ride(user, bike)
	e.clock.Advance(d)
	if err := e.app.MockVendor.Lock(bike); err != nil {
		e.t.Fatal(err)
	}
	eventually(e.t, 5*time.Second, "returned", func() bool {
		st := e.rental(user, r.Id).State
		return st == public.Due || st == public.Settled
	})
	e.app.MockVendor.Wait()
	return e.rental(user, r.Id)
}

// extraApprovals counts the PG approvals of a rental's extra fare order.
func (e *env) extraApprovals(id string) int {
	e.t.Helper()
	txs, err := e.app.MockPG.ListTransactions(context.Background(), time.Time{}, e.clock.Now().Add(time.Hour))
	if err != nil {
		e.t.Fatal(err)
	}
	n := 0
	for _, tx := range txs {
		if tx.OrderID == id+"-x" && tx.State == port.PaymentApproved {
			n++
		}
	}
	return n
}

func wantFeeRule(t *testing.T, r public.Rental) {
	t.Helper()
	if f := r.FeeRule; f.BaseMinutes != 30 || f.BaseKrw != 1000 || f.UnitMinutes != 10 || f.UnitKrw != 300 || f.MaxKrw < f.BaseKrw || f.Version < 1 {
		t.Fatalf("fee rule: %+v", f)
	}
}

// 47분 = 1,600원: 600원 미수금 → 거절되는 카드는 미수금 그대로 → 정상 카드로 정산 완료.
func TestExtraFareDeclinedThenPaid(t *testing.T) {
	e := newEnv(t)
	r := e.rideFor(userA, "B007", 47*time.Minute)

	if r.State != public.Due || *r.RideMinutes != 47 || *r.FareKrw != 1600 || *r.ExtraKrw != 600 || r.ExtraPaidAt != nil {
		t.Fatalf("due: %+v", r)
	}
	wantFeeRule(t, r)
	if c := r.ExtraCheckout; c == nil || c.OrderId != r.Id+"-x" || c.AmountKrw != 600 || c.Token == "" {
		t.Fatalf("extra checkout: %+v", c)
	}
	cur := decode[public.Rental](t, e.call(userA, "GET", "/api/v1/rentals/current", nil, nil))
	if cur.Id != r.Id || cur.State != public.Due || cur.ExtraCheckout == nil {
		t.Fatalf("current: %+v", cur)
	}
	if l := e.ledgerOf(r.Id); len(l["extra_due"]) != 1 || l["extra_due"][0] != 600 {
		t.Fatalf("receivable not recorded with the return: %v", l)
	}
	e.checkMoney(r.Id)

	// 거절: 미수금 그대로이고 다시 낼 수 있다.
	expect(t, e.payExtra(userA, r.Id, pg.MockAuthDecline), http.StatusPaymentRequired, "PAYMENT_DECLINED")
	if got := e.rental(userA, r.Id); got.State != public.Due || got.ExtraCheckout == nil {
		t.Fatalf("after the declined card: %+v", got)
	}
	e.checkMoney(r.Id)

	e.clock.Advance(time.Minute)
	paidAt := e.clock.Now()
	res := e.payExtra(userA, r.Id, pg.MockAuthOK)
	expect(t, res, http.StatusOK, "")
	got := decode[public.Rental](t, res)
	if got.State != public.Settled || got.ExtraPaidAt == nil || !got.ExtraPaidAt.Equal(paidAt) || got.ExtraCheckout != nil ||
		*got.ExtraKrw != 600 || *got.FareKrw != 1600 {
		t.Fatalf("paid: %+v", got)
	}
	e.checkMoney(r.Id)
	if l := e.ledgerOf(r.Id); len(l["extra_paid"]) != 1 || l["extra_paid"][0] != 600 {
		t.Fatalf("extra payment ledger: %v", l)
	}
	e.noCurrent(userA)

	// 같은 요청을 다시 보내도 같은 결과, 승인과 원장은 한 번.
	again := e.payExtra(userA, r.Id, pg.MockAuthOK)
	expect(t, again, http.StatusOK, "")
	if a := decode[public.Rental](t, again); a.State != public.Settled || !a.ExtraPaidAt.Equal(paidAt) {
		t.Fatalf("again: %+v", a)
	}
	if n := e.extraApprovals(r.Id); n != 1 {
		t.Fatalf("PG approvals of the extra fare: %d", n)
	}
	e.checkMoney(r.Id)
	if receipt := e.rental(userA, r.Id); receipt.ExtraPaidAt == nil || !receipt.ExtraPaidAt.Equal(paidAt) {
		t.Fatalf("receipt: %+v", receipt)
	}
}

// 승인 결과를 모르면 202 (미수금 그대로). 그동안의 새 요청은 PAYMENT_IN_PROGRESS.
// 주기 작업이 PG에 조회해 승인을 확인하면 정산 완료.
func TestExtraFareUnknownApprovalSettledByJob(t *testing.T) {
	e := newEnv(t)
	r := e.rideFor(userA, "B003", 41*time.Minute)
	if r.State != public.Due || *r.ExtraKrw != 600 {
		t.Fatalf("41 minutes: %+v", r)
	}

	e.app.MockPG.SetLoseNextApproveResponse(true)
	res := e.payExtra(userA, r.Id, pg.MockAuthOK)
	expect(t, res, http.StatusAccepted, "")
	if got := decode[public.Rental](t, res); got.State != public.Due || got.ExtraPaidAt != nil {
		t.Fatalf("unknown: %+v", got)
	}
	expect(t, e.payExtra(userA, r.Id, pg.MockAuthOK), http.StatusConflict, "PAYMENT_IN_PROGRESS")
	e.checkMoney(r.Id)

	e.checkDue() // before FirstCheckAfter: nothing asked yet
	if st := e.state(r.Id); st != "due" {
		t.Fatalf("before the check: %s", st)
	}
	e.clock.Advance(3 * time.Second)
	e.checkDue()
	got := e.rental(userA, r.Id)
	if got.State != public.Settled || got.ExtraPaidAt == nil {
		t.Fatalf("after the job: %+v", got)
	}
	if n := e.extraApprovals(r.Id); n != 1 {
		t.Fatalf("PG approvals: %d", n)
	}
	e.checkMoney(r.Id)
	expect(t, e.payExtra(userA, r.Id, pg.MockAuthOK), http.StatusOK, "")
	e.checkDue() // nothing left to check
	e.checkMoney(r.Id)
}

// 같은 건에 동시에 여러 번 눌러도 승인과 원장은 한 번 (이용 건 번호에서 만든 주문번호, 조건부 상태 변경).
func TestExtraFareConcurrentRequests(t *testing.T) {
	e := newEnv(t)
	r := e.rideFor(userA, "B001", 47*time.Minute)

	const n = 10
	statuses := make([]int, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range n {
		wg.Go(func() {
			<-start
			res, err := e.post(userA, "/api/v1/rentals/"+r.Id+"/extra-payment", public.ConfirmPaymentRequest{AuthToken: pg.MockAuthOK})
			statuses[i], errs[i] = res.status, err
		})
	}
	close(start)
	wg.Wait()
	ok := 0
	for i := range n {
		if errs[i] != nil {
			t.Fatal(errs[i])
		}
		switch statuses[i] {
		case http.StatusOK:
			ok++
		case http.StatusConflict: // PAYMENT_IN_PROGRESS while the first one waits for the PG
		default:
			t.Fatalf("request %d: %d", i, statuses[i])
		}
	}
	if ok == 0 {
		t.Fatalf("no request settled it: %v", statuses)
	}
	if st := e.state(r.Id); st != "settled" {
		t.Fatalf("state %s", st)
	}
	if c := e.extraApprovals(r.Id); c != 1 {
		t.Fatalf("PG approvals: %d", c)
	}
	e.checkMoney(r.Id)
}

// 낼 추가 요금이 없는 건(30분 안에 반납, 이용 중)은 NO_EXTRA_FARE, 남의 건은 RENTAL_NOT_FOUND.
func TestExtraFareRefusals(t *testing.T) {
	e := newEnv(t)
	short := e.rideFor(userA, "B002", 29*time.Minute)
	if short.State != public.Settled || *short.ExtraKrw != 0 || short.ExtraCheckout != nil || short.ExtraPaidAt != nil || *short.FareKrw != 1000 {
		t.Fatalf("29 minutes: %+v", short)
	}
	wantFeeRule(t, short)
	e.checkMoney(short.Id)
	expect(t, e.payExtra(userA, short.Id, pg.MockAuthOK), http.StatusConflict, "NO_EXTRA_FARE")
	if l := e.ledgerOf(short.Id); len(l["extra_due"])+len(l["extra_paid"]) != 0 {
		t.Fatalf("no extra fare, but %v", l)
	}

	riding := e.ride(userA, "B004")
	expect(t, e.payExtra(userA, riding.Id, pg.MockAuthOK), http.StatusConflict, "NO_EXTRA_FARE")
	e.clock.Advance(35 * time.Minute)
	if err := e.app.MockVendor.Lock("B004"); err != nil {
		t.Fatal(err)
	}
	eventually(t, 5*time.Second, "due", func() bool { return e.rental(userA, riding.Id).State == public.Due })

	// 남의 미수금은 "없음"으로 답하고 아무것도 바꾸지 않는다 (AD-S001).
	expect(t, e.payExtra(userB, riding.Id, pg.MockAuthOK), http.StatusNotFound, "RENTAL_NOT_FOUND")
	expect(t, e.payExtra(userB, "no-such-rental", pg.MockAuthOK), http.StatusNotFound, "RENTAL_NOT_FOUND")
	expect(t, e.payExtra("", riding.Id, pg.MockAuthOK), http.StatusUnauthorized, "UNAUTHENTICATED")
	if st := e.state(riding.Id); st != "due" || e.extraApprovals(riding.Id) != 0 {
		t.Fatalf("someone else's request changed it: %s", st)
	}
	e.checkMoney(riding.Id)
}

// markExtraAsked writes "extra approval requested" as a request whose PG call
// never arrived would leave it, due for the job's check now.
func (e *env) markExtraAsked(id string) {
	e.t.Helper()
	now := e.clock.Now()
	if _, err := e.pool.Exec(context.Background(),
		`UPDATE rentals SET extra_approval_requested_at = $2, next_check_at = $2 WHERE id = $1`, id, now); err != nil {
		e.t.Fatal(err)
	}
}

// 승인을 요청했다고 적혔지만 PG에 그 승인이 없으면(요청이 닿지 않음) 주기 작업이 표시를 지워 다시 낼 수 있게 한다.
func TestExtraFareApprovalNeverReachedThePG(t *testing.T) {
	e := newEnv(t)
	r := e.rideFor(userA, "B008", 50*time.Minute)
	if r.State != public.Due || *r.ExtraKrw != 600 {
		t.Fatalf("50 minutes: %+v", r)
	}
	e.markExtraAsked(r.Id)
	expect(t, e.payExtra(userA, r.Id, pg.MockAuthOK), http.StatusConflict, "PAYMENT_IN_PROGRESS")
	e.checkDue() // PG: <id>-x prepared but never approved
	// The mark is gone: the next request reaches the PG (declined card → 402, not 409).
	expect(t, e.payExtra(userA, r.Id, pg.MockAuthDecline), http.StatusPaymentRequired, "PAYMENT_DECLINED")
	e.checkMoney(r.Id)
	expect(t, e.payExtra(userA, r.Id, pg.MockAuthOK), http.StatusOK, "")
	e.checkMoney(r.Id)
}

// PG가 다른 금액으로 승인했다고 하면 낸 것으로 치지 않는다. 미수금 그대로이고 1분마다 다시 묻는다
// (어긋난 승인은 4단계 결제 대조가 찾아 운영자에게 보인다).
func TestExtraFareAmountMismatchIsNeverPaid(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	r := e.ride(userA, "B005")
	order := r.Id + "-x"
	if _, err := e.app.MockPG.Prepare(ctx, order, 500); err != nil {
		t.Fatal(err)
	}
	if a, err := e.app.MockPG.Approve(ctx, order, pg.MockAuthOK, 500); err != nil || a.Status != port.ApprovalApproved {
		t.Fatalf("approve 500: %+v %v", a, err)
	}
	e.clock.Advance(47 * time.Minute)
	if err := e.app.MockVendor.Lock("B005"); err != nil {
		t.Fatal(err)
	}
	eventually(t, 5*time.Second, "due", func() bool { return e.rental(userA, r.Id).State == public.Due })

	e.markExtraAsked(r.Id)
	e.checkDue()
	if st := e.state(r.Id); st != "due" {
		t.Fatalf("a 500-won approval paid a 600-won fare: %s", st)
	}
	expect(t, e.payExtra(userA, r.Id, pg.MockAuthOK), http.StatusConflict, "PAYMENT_IN_PROGRESS")
	var next *time.Time
	if err := e.pool.QueryRow(ctx, `SELECT next_check_at FROM rentals WHERE id = $1`, r.Id).Scan(&next); err != nil {
		t.Fatal(err)
	}
	if next == nil || !next.Equal(e.clock.Now().Add(time.Minute)) {
		t.Fatalf("next check %v, want a minute later", next)
	}
	e.checkMoney(r.Id)
}

// 승인 결과를 기다리는 미수금도 재시작 뒤 확인 시각이 빠졌으면 다시 확인한다.
func TestExtraFareCheckedAfterRestart(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	r := e.rideFor(userA, "B010", 47*time.Minute)
	e.app.MockPG.SetLoseNextApproveResponse(true)
	expect(t, e.payExtra(userA, r.Id, pg.MockAuthOK), http.StatusAccepted, "")
	if _, err := e.pool.Exec(ctx, `UPDATE rentals SET next_check_at = NULL WHERE id = $1`, r.Id); err != nil {
		t.Fatal(err)
	}
	e.clock.Advance(time.Minute)
	e.checkDue()
	if st := e.state(r.Id); st != "due" {
		t.Fatalf("lost check time: nothing looks at it: %s", st)
	}
	if err := e.app.Rentals.ResumeAfterRestart(ctx); err != nil {
		t.Fatal(err)
	}
	e.checkDue()
	if st := e.state(r.Id); st != "settled" {
		t.Fatalf("after resume: %s", st)
	}
	e.checkMoney(r.Id)
}
