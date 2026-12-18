package billing_test

// 결제 취소 (8단계, F40): PG에는 먼저 묻고 승인된 것만 취소하며, 취소됐다는 답을 들어야 끝난 것으로 본다.

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"

	"github.com/jackc/pgx/v5"

	"campusmobility/internal/adapter/pg"
	"campusmobility/internal/domain/billing"
	"campusmobility/internal/port"
	"campusmobility/internal/shared/store"
	"campusmobility/internal/testkit"
)

// refund inserts a rental whose payment is being cancelled (refunding) or was
// cancelled (refunded). creditUsed is the part paid with credit.
func (f *fixture) refund(id, state string, prepay, creditUsed int64) {
	f.t.Helper()
	f.exec(`INSERT INTO bikes (id, name, map_x, map_y, battery_percent) VALUES ($1, $1, 0, 0, 90)`, "bike-"+id)
	f.exec(`INSERT INTO rentals (id, user_id, bike_id, state, prepay_krw, credit_used_krw, fee_rule_version, created_at, payment_deadline, updated_at,
			refund_reason, refund_requested_at, refunded_at)
		VALUES ($1, $2, $3, $4, $5, $6, 1, $7, $7, $7, 'unlock_failed', $7, CASE WHEN $4 = 'refunded' THEN $7::timestamptz END)`,
		id, person, "bike-"+id, state, prepay, creditUsed, f.now)
}

func (f *fixture) ledger(id, kind string) (rows int, sum int64) {
	f.t.Helper()
	if err := f.pool.QueryRow(context.Background(),
		`SELECT count(*), coalesce(sum(amount_krw), 0) FROM ledger_entries WHERE rental_id = $1 AND kind = $2`, id, kind).Scan(&rows, &sum); err != nil {
		f.t.Fatal(err)
	}
	return rows, sum
}

// 적립금으로 낸 몫만 한 번 돌려준다. 카드 몫은 적립금이 되지 않는다.
func TestStartRefundGivesBackTheCreditPartOnce(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	f.earn("earned", 400)
	f.refund("mixed", "refunding", 1000, 0)
	f.exec(`UPDATE rentals SET state = 'payment_pending', refund_reason = NULL, refund_requested_at = NULL WHERE id = 'mixed'`)
	f.inTx(func(tx pgx.Tx) error {
		split, err := f.bill.UseCredit(ctx, tx, person, "mixed", 1000, f.now)
		if err == nil && (split.CreditUsedKRW != 400 || split.CardKRW != 600) {
			err = errors.New("split is not 400 + 600")
		}
		return err
	})
	f.inTx(func(tx pgx.Tx) error { return f.bill.RecordPrepayment(ctx, tx, "mixed", 600, "A-6", f.now) })
	if b := f.balance(); b != 0 {
		t.Fatalf("balance %d after using the credit", b)
	}
	for range 2 {
		f.inTx(func(tx pgx.Tx) error { return f.bill.StartRefund(ctx, tx, "mixed", f.now) })
	}
	if n, sum := f.ledger("mixed", "credit_earned"); n != 1 || sum != 400 || f.balance() != 400 {
		t.Fatalf("credit given back %d times, %d won, balance %d; want once, 400, 400", n, sum, f.balance())
	}

	// 적립금을 쓰지 않은 건은 돌려줄 적립금이 없다.
	f.refund("card", "refunding", 1000, 0)
	f.inTx(func(tx pgx.Tx) error { return f.bill.StartRefund(ctx, tx, "card", f.now) })
	if n, _ := f.ledger("card", "credit_earned"); n != 0 {
		t.Fatalf("%d credit rows for a card payment", n)
	}

	// 카드 몫까지 이미 적립한 건은 카드 취소까지 하면 두 번 돌려주게 되므로 거절한다.
	err := store.InTx(ctx, f.pool, func(tx pgx.Tx) error { return f.bill.StartRefund(ctx, tx, "earned", f.now) })
	if !errors.Is(err, billing.ErrCreditedAlready) {
		t.Fatalf("refund of a payment already credited: %v", err)
	}
	if err := store.InTx(ctx, f.pool, func(tx pgx.Tx) error { return f.bill.StartRefund(ctx, tx, "nobody", f.now) }); err == nil {
		t.Fatal("refund of an unknown rental")
	}
}

// 취소 기록은 승인 기록의 금액과 승인번호로 한 번만. 승인 기록이 없으면 적지 않는다.
func TestRecordRefundOnce(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	f.refund("r1", "refunding", 1000, 0)
	if err := store.InTx(ctx, f.pool, func(tx pgx.Tx) error { return f.bill.RecordRefund(ctx, tx, "r1", f.now) }); err == nil {
		t.Fatal("recorded the cancel of a payment that was never recorded")
	}
	f.inTx(func(tx pgx.Tx) error { return f.bill.RecordPrepayment(ctx, tx, "r1", 1000, "A-1", f.now) })
	for range 2 {
		f.inTx(func(tx pgx.Tx) error { return f.bill.RecordRefund(ctx, tx, "r1", f.now) })
	}
	var approvalNo string
	if err := f.pool.QueryRow(ctx, `SELECT pg_approval_no FROM ledger_entries WHERE rental_id = 'r1' AND kind = 'prepay_refunded'`).Scan(&approvalNo); err != nil {
		t.Fatal(err) // 두 줄이면 첫 줄만 읽히므로 아래에서 센다
	}
	if n, sum := f.ledger("r1", "prepay_refunded"); n != 1 || sum != 1000 || approvalNo != "A-1" {
		t.Fatalf("refund recorded %d times, %d won, approval %s", n, sum, approvalNo)
	}
}

// cancelPG is the mock PG with faults on the way to a cancel. It counts calls.
type cancelPG struct {
	*pg.Mock
	getErr    error // the first Get fails
	getAfter  error // the Get after the cancel fails
	cancelErr error // Cancel answers this error…
	cancels   bool  // …although it cancelled
	gets      int
	cancelled int
}

func (c *cancelPG) Get(ctx context.Context, orderID string) (port.PaymentInfo, error) {
	c.gets++
	if c.gets == 1 && c.getErr != nil {
		return port.PaymentInfo{}, c.getErr
	}
	if c.gets > 1 && c.getAfter != nil {
		return port.PaymentInfo{}, c.getAfter
	}
	return c.Mock.Get(ctx, orderID)
}

func (c *cancelPG) Cancel(ctx context.Context, orderID string, amountKRW int64) error {
	c.cancelled++
	if c.cancelErr == nil || c.cancels {
		if err := c.Mock.Cancel(ctx, orderID, amountKRW); err != nil {
			return err
		}
	}
	return c.cancelErr
}

func TestCancelOrder(t *testing.T) {
	down := errors.New("pg down")
	tests := []struct {
		name     string
		pg       cancelPG
		approved int64 // 0: the PG never approved the order
		before   bool  // cancelled at the PG already
		want     bool
		cancels  int // cancel requests sent
	}{
		{name: "approved", approved: 1000, want: true, cancels: 1},
		{name: "cancelled already: not asked again", approved: 1000, before: true, want: true, cancels: 0},
		{name: "never approved", want: false, cancels: 0},
		{name: "approved with another amount", approved: 900, want: false, cancels: 0},
		{name: "cancelled with another amount", approved: 900, before: true, want: false, cancels: 0},
		{name: "no answer to the first question", pg: cancelPG{getErr: down}, approved: 1000, want: false, cancels: 0},
		{name: "cancel refused", pg: cancelPG{cancelErr: down}, approved: 1000, want: false, cancels: 1},
		{name: "cancelled but the answer is lost", pg: cancelPG{cancelErr: down, cancels: true}, approved: 1000, want: true, cancels: 1},
		{name: "cancelled but nothing confirms it", pg: cancelPG{getAfter: down}, approved: 1000, want: false, cancels: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			mock := pg.NewMock(testkit.NewClock())
			if tt.approved > 0 {
				if _, err := mock.Prepare(ctx, "r1", tt.approved); err != nil {
					t.Fatal(err)
				}
				if a, err := mock.Approve(ctx, "r1", pg.MockAuthOK, tt.approved); err != nil || a.Status != port.ApprovalApproved {
					t.Fatalf("approve: %+v %v", a, err)
				}
			}
			if tt.before {
				if err := mock.Cancel(ctx, "r1", tt.approved); err != nil {
					t.Fatal(err)
				}
			}
			tt.pg.Mock = mock
			bill := billing.New(nil, &tt.pg, slog.New(slog.NewTextHandler(io.Discard, nil)))
			if got := bill.CancelOrder(ctx, "r1", 1000); got != tt.want {
				t.Errorf("confirmed %v, want %v", got, tt.want)
			}
			if tt.pg.cancelled != tt.cancels {
				t.Errorf("%d cancel requests, want %d", tt.pg.cancelled, tt.cancels)
			}
		})
	}
}
