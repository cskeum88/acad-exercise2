package billing_test

// 추가 요금 (3단계): 미수금과 추가 요금 결제의 원장 기록, PG 주문번호, 이용 건마다의 금액 식.

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"campusmobility/internal/adapter/pg"
	"campusmobility/internal/domain/billing"
	"campusmobility/internal/shared/store"
	"campusmobility/internal/testkit"
)

func TestExtraOrderID(t *testing.T) {
	const id = "5f0c2a3e-1b2c-4d3e-8f00-0123456789ab"
	order := billing.ExtraOrderID(id)
	if order == id || order != id+"-x" {
		t.Fatalf("extra order %q must differ from the prepayment order %q", order, id)
	}
	if r, extra := billing.RentalOfOrder(order); r != id || !extra {
		t.Fatalf("RentalOfOrder(%q) = %q, %v", order, r, extra)
	}
	if r, extra := billing.RentalOfOrder(id); r != id || extra {
		t.Fatalf("RentalOfOrder(%q) = %q, %v", id, r, extra)
	}
}

// returned makes a rental that was returned with the fare and extra fare set, its card prepayment approved.
func (f *fixture) returned(id, state string, fare, extra int64) {
	f.t.Helper()
	f.rental(id, state, 1000)
	f.exec(`UPDATE rentals SET fare_krw = $2, extra_krw = $3, ride_minutes = 47 WHERE id = $1`, id, fare, extra)
	f.exec(`INSERT INTO ledger_entries (rental_id, kind, amount_krw, pg_approval_no, recorded_at)
		VALUES ($1, 'prepay_approved', 1000, 'A-1', $2)`, id, f.now)
}

func (f *fixture) identity(id string) billing.FareIdentity {
	f.t.Helper()
	got, err := f.bill.CheckFareIdentity(context.Background(), id)
	if err != nil {
		f.t.Fatal(err)
	}
	return got
}

func (f *fixture) wantHolds(id string) billing.FareIdentity {
	f.t.Helper()
	got := f.identity(id)
	if !got.Holds() {
		f.t.Fatalf("identity broken: %s", got)
	}
	return got
}

func (f *fixture) wantProblem(id, problem string) {
	f.t.Helper()
	got := f.identity(id)
	if got.Holds() || !slices.ContainsFunc(got.Problems, func(p string) bool { return strings.Contains(p, problem) }) {
		f.t.Fatalf("want a problem with %q, got %s", problem, got)
	}
}

// 미수금은 이용 건마다 한 번, 추가 요금 결제는 그 미수금과 같은 금액으로 한 번만 적는다.
func TestReceivableAndExtraPaymentAreRecordedOnce(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	f.returned("owed", "due", 1600, 600)

	for range 2 {
		f.inTx(func(tx pgx.Tx) error { return f.bill.RecordReceivable(ctx, tx, "owed", 600, f.now) })
	}
	got := f.wantHolds("owed")
	if !got.Confirmed || got.OutstandingKRW != 600 || got.CardKRW != 1000 || got.FareKRW != 1600 {
		t.Fatalf("due: %s", got)
	}
	if _, ok, err := f.bill.ExtraPaid(ctx, "owed"); ok || err != nil {
		t.Fatalf("paid before paying: %v %v", ok, err)
	}

	// 금액이 미수금과 다르면 적지 않는다.
	err := store.InTx(ctx, f.pool, func(tx pgx.Tx) error {
		return f.bill.RecordExtraPayment(ctx, tx, "owed", 500, "X-1", f.now)
	})
	if !errors.Is(err, billing.ErrNoReceivable) {
		t.Fatalf("paying 500 of 600: %v", err)
	}

	f.exec(`UPDATE rentals SET state = 'settled' WHERE id = 'owed'`)
	later := f.now.Add(5 * time.Minute)
	for range 2 {
		f.inTx(func(tx pgx.Tx) error { return f.bill.RecordExtraPayment(ctx, tx, "owed", 600, "X-1", later) })
	}
	got = f.wantHolds("owed")
	if got.OutstandingKRW != 0 || got.CardKRW != 1600 || got.PaidKRW() != 1600 {
		t.Fatalf("settled: %s", got)
	}
	paid, ok, err := f.bill.ExtraPaid(ctx, "owed")
	if err != nil || !ok || paid.AmountKRW != 600 || paid.ApprovalNo != "X-1" || !paid.PaidAt.Equal(later) {
		t.Fatalf("extra paid: %+v %v %v", paid, ok, err)
	}
	var rows int
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM ledger_entries WHERE rental_id = 'owed'`).Scan(&rows); err != nil || rows != 3 {
		t.Fatalf("ledger rows %d (%v), want prepay, receivable and extra payment", rows, err)
	}
}

func TestExtraPaymentNeedsAReceivable(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	f.returned("short", "settled", 1000, 0)
	err := store.InTx(ctx, f.pool, func(tx pgx.Tx) error {
		return f.bill.RecordExtraPayment(ctx, tx, "short", 600, "X-1", f.now)
	})
	if !errors.Is(err, billing.ErrNoReceivable) {
		t.Fatalf("extra payment without a receivable: %v", err)
	}
	err = store.InTx(ctx, f.pool, func(tx pgx.Tx) error { return f.bill.RecordReceivable(ctx, tx, "short", 0, f.now) })
	if err == nil {
		t.Fatal("a receivable of 0 won must be refused")
	}
	f.wantHolds("short")
}

// 추가 요금의 PG 주문은 이용 건 번호에서 만든 번호다. 결제창 준비·승인·조회가 모두 그 번호로 간다.
func TestExtraFareUsesItsOwnPGOrder(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	mock := pg.NewMock(testkit.NewClock())
	f.bill = billing.New(f.pool, mock, slog.New(slog.NewTextHandler(io.Discard, nil)))

	c, err := f.bill.PrepareExtra(ctx, "r1", 600)
	if err != nil || c.OrderID != "r1-x" || c.AmountKRW != 600 {
		t.Fatalf("prepare: %+v %v", c, err)
	}
	if res := f.bill.ExtraStatus(ctx, "r1", 600); res.Outcome != billing.Declined {
		t.Fatalf("status before approval: %+v", res)
	}
	if res := f.bill.ApproveExtra(ctx, "r1", pg.MockAuthDecline, 600); res.Outcome != billing.Declined {
		t.Fatalf("declined card: %+v", res)
	}
	res := f.bill.ApproveExtra(ctx, "r1", pg.MockAuthOK, 600)
	if res.Outcome != billing.Approved || res.ApprovalNo == "" {
		t.Fatalf("approve: %+v", res)
	}
	if st := f.bill.ExtraStatus(ctx, "r1", 600); st.Outcome != billing.Approved || st.ApprovalNo != res.ApprovalNo {
		t.Fatalf("status: %+v", st)
	}
	// 선결제 주문(r1)은 건드리지 않았다.
	if info, _ := mock.Get(ctx, "r1"); info.State != "none" {
		t.Fatalf("prepayment order touched: %+v", info)
	}
	if st := f.bill.ExtraStatus(ctx, "r1", 500); st.Outcome != billing.Mismatch {
		t.Fatalf("status with another amount: %+v", st)
	}
}

// 금액 식: 카드 결제 + 적립금 사용 + 미수금 − 적립 − 결제 취소 = 확정 요금. 상태마다 오른쪽이 다르다.
func TestFareIdentityByState(t *testing.T) {
	f := setup(t)
	ctx := context.Background()

	// 결제 확인 중: 적립금 몫만 냈다.
	f.earn("earned", 300)
	f.rental("waiting", "payment_pending", 1000)
	f.inTx(func(tx pgx.Tx) error {
		_, err := f.bill.UseCredit(ctx, tx, person, "waiting", 1000, f.now)
		return err
	})
	if got := f.wantHolds("waiting"); got.Confirmed || got.FareKRW != 300 || got.CreditUsedKRW != 300 {
		t.Fatalf("waiting: %s", got)
	}
	// 예약됨부터 반납 처리 중까지: 선결제 전부.
	f.exec(`INSERT INTO ledger_entries (rental_id, kind, amount_krw, pg_approval_no, recorded_at) VALUES ('waiting', 'prepay_approved', 700, 'A-7', $1)`, f.now)
	for _, st := range []string{"reserved", "unlocking", "in_use", "returning"} {
		f.exec(`UPDATE rentals SET state = $2 WHERE id = $1`, "waiting", st)
		if got := f.wantHolds("waiting"); got.Confirmed || got.FareKRW != 1000 || got.CardKRW != 700 {
			t.Fatalf("%s: %s", st, got)
		}
	}
	// 취소·만료: 낸 것을 모두 적립했으니 확정 요금 0.
	if got := f.wantHolds("earned"); !got.Confirmed || got.FareKRW != 0 || got.CreditedKRW != 300 {
		t.Fatalf("cancelled: %s", got)
	}
	// 결제 취소 중: 적립금 몫은 돌려줬고 카드 몫은 아직 취소되지 않았다. 취소됨: 낸 것이 없다.
	f.refund("refund", "refunding", 1000, 300)
	for kind, amount := range map[string]int64{"prepay_approved": 700, "credit_used": 300, "credit_earned": 300} {
		f.exec(`INSERT INTO ledger_entries (rental_id, kind, amount_krw, recorded_at) VALUES ('refund', $1, $2, $3)`, kind, amount, f.now)
	}
	if got := f.wantHolds("refund"); got.Confirmed || got.FareKRW != 700 || got.RefundedKRW != 0 {
		t.Fatalf("refunding: %s", got)
	}
	f.exec(`INSERT INTO ledger_entries (rental_id, kind, amount_krw, recorded_at) VALUES ('refund', 'prepay_refunded', 700, $1)`, f.now)
	f.exec(`UPDATE rentals SET state = 'refunded', refunded_at = $1 WHERE id = 'refund'`, f.now)
	if got := f.wantHolds("refund"); !got.Confirmed || got.FareKRW != 0 || got.RefundedKRW != 700 {
		t.Fatalf("refunded: %s", got)
	}
	// 30분 안에 반납: 추가 요금 없이 정산 완료.
	f.returned("short", "settled", 1000, 0)
	if got := f.wantHolds("short"); !got.Confirmed || got.OutstandingKRW != 0 {
		t.Fatalf("settled without extra: %s", got)
	}

	if _, err := f.bill.CheckFareIdentity(ctx, "nobody"); !errors.Is(err, billing.ErrUnknownRental) {
		t.Fatalf("unknown rental: %v", err)
	}
}

// 금액 식이나 상태의 모양이 깨지면 Problems 로 알린다 (오류가 아니다).
func TestFareIdentityReportsBreaks(t *testing.T) {
	f := setup(t)
	f.exec(`DROP INDEX rentals_one_unsettled_per_user`) // 깨진 건 여럿을 한 사람에게 만든다
	ctx := context.Background()
	receivable := func(id string, amount int64) {
		f.inTx(func(tx pgx.Tx) error { return f.bill.RecordReceivable(ctx, tx, id, amount, f.now) })
	}

	f.returned("no-receivable", "due", 1600, 600)
	f.wantProblem("no-receivable", "원장의 받을 금액 0원, 이용 건의 추가 요금 600원")
	f.wantProblem("no-receivable", "미수금인데 받을 금액이 없음")

	f.returned("unpaid-settled", "settled", 1600, 600)
	receivable("unpaid-settled", 600)
	f.wantProblem("unpaid-settled", "정산 완료인데 받을 금액이 600원 남음")

	f.returned("no-fare", "due", 1600, 600)
	f.exec(`UPDATE rentals SET fare_krw = NULL, extra_krw = NULL WHERE id = 'no-fare'`)
	f.wantProblem("no-fare", "반납했는데 정해진 요금이 없음")

	f.returned("overpaid", "settled", 1600, 600)
	receivable("overpaid", 300)
	f.exec(`INSERT INTO ledger_entries (rental_id, kind, amount_krw, recorded_at) VALUES ('overpaid', 'extra_paid', 600, $1)`, f.now)
	f.wantProblem("overpaid", "낸 추가 요금 600원이 받을 금액 300원보다 많음")

	f.returned("card-differs", "settled", 1000, 0)
	f.exec(`UPDATE rentals SET credit_used_krw = 200 WHERE id = 'card-differs'`)
	f.wantProblem("card-differs", "선결제 카드 승인 1,000원, 카드로 낼 몫 800원")
	f.wantProblem("card-differs", "쓴 적립금이 원장 0원, 이용 건 200원")

	f.rental("approved-early", "payment_pending", 1000)
	f.exec(`INSERT INTO ledger_entries (rental_id, kind, amount_krw, recorded_at) VALUES ('approved-early', 'prepay_approved', 1000, $1)`, f.now)
	f.wantProblem("approved-early", "결제 확인 중인데 원장에 카드 승인이 있음")

	f.rental("cancelled-extra", "cancelled", 1000)
	f.exec(`UPDATE rentals SET ended_at = $2, end_reason = 'cancelled_by_user' WHERE id = $1`, "cancelled-extra", f.now)
	receivable("cancelled-extra", 100)
	f.wantProblem("cancelled-extra", "타지 않고 취소됐는데 추가 요금이 있음")
	f.wantProblem("cancelled-extra", "낸 금액 100원, 요금 0원")

	// 결제 취소 (8단계)
	entry := func(id, kind string, amount int64) {
		f.exec(`INSERT INTO ledger_entries (rental_id, kind, amount_krw, recorded_at) VALUES ($1, $2, $3, $4)`, id, kind, amount, f.now)
	}
	f.refund("nothing-paid", "refunding", 1000, 0)
	f.wantProblem("nothing-paid", "결제 취소 중인데 카드로 낸 돈이 없음")
	f.refund("not-refunded", "refunded", 1000, 0)
	entry("not-refunded", "prepay_approved", 1000)
	f.wantProblem("not-refunded", "낸 금액 1,000원, 요금 0원")
	f.refund("credit-kept", "refunding", 1000, 400)
	entry("credit-kept", "prepay_approved", 600)
	entry("credit-kept", "credit_used", 400)
	f.wantProblem("credit-kept", "돌려준 적립금 0원, 쓴 적립금 400원")
	f.refund("extra-refunded", "refunding", 1000, 0)
	entry("extra-refunded", "prepay_approved", 1000)
	entry("extra-refunded", "extra_due", 100)
	f.wantProblem("extra-refunded", "타지 않고 결제를 취소했는데 추가 요금이 있음")
	f.returned("refunded-ride", "settled", 1000, 0)
	entry("refunded-ride", "prepay_refunded", 1000)
	f.wantProblem("refunded-ride", "정산 완료 상태인데 원장에 카드 결제 취소가 있음")
	if got := f.identity("refunded-ride"); !strings.Contains(got.String(), "refunded 1000") {
		t.Fatalf("String: %s", got)
	}
}
