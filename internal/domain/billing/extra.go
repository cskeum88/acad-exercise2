package billing

// 추가 요금 (3단계, F11): 반납이 미수금으로 끝나면 미수금을 원장에 적고, 이용자가 카드로
// 추가 요금을 내면 승인과 원장 기록을 남긴다 (architecture.md 6.5 미수금 → 정산 완료).
// 추가 요금은 3단계에서는 카드로만 낸다 (적립금은 쓰지 않는다).

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"campusmobility/internal/shared/store"
	"campusmobility/internal/shared/store/ledger"
)

// Ledger entry kinds of the extra fare (db/migrations 0008).
const (
	KindExtraDue  = "extra_due"  // 미수금: extra fare owed when a return ends in due (+ receivable)
	KindExtraPaid = "extra_paid" // 추가 요금 카드 결제: the card approval of that extra fare
)

// ExtraOrderSuffix marks the PG order number of a rental's extra fare.
// Rental IDs are UUIDs, so "<rental ID>-x" never collides with a prepayment order.
const ExtraOrderSuffix = "-x"

// ExtraOrderID is the PG order number of a rental's extra fare. It is derived
// from the rental ID, so asking again for the same rental reaches the same PG
// order and is approved and recorded once (implementation-plan.md 3.1 멱등 키).
func ExtraOrderID(rentalID string) string { return rentalID + ExtraOrderSuffix }

// RentalOfOrder maps a PG order number back to its rental and says whether it
// is the extra fare. The reconciliation (step 4) and the PG notification use it.
func RentalOfOrder(orderID string) (rentalID string, extra bool) {
	if id, ok := strings.CutSuffix(orderID, ExtraOrderSuffix); ok {
		return id, true
	}
	return orderID, false
}

// RecordReceivable appends the extra fare a return leaves owing (미수금) inside
// the caller's transaction, the one that moves the rental to due. A rental has
// at most one receivable: calling it again records nothing.
func (s *Service) RecordReceivable(ctx context.Context, tx pgx.Tx, rentalID string, amountKRW int64, at time.Time) error {
	if amountKRW <= 0 {
		return fmt.Errorf("receivable of rental %s: amount %d must be positive", rentalID, amountKRW)
	}
	if _, err := ledger.New(tx).AppendExtraDue(ctx, ledger.AppendExtraDueParams{
		RentalID: rentalID, AmountKrw: amountKRW, RecordedAt: at,
	}); err != nil {
		return fmt.Errorf("append extra due: %w", err)
	}
	return nil
}

// PrepareExtra asks the PG for the payment window of a rental's extra fare.
// Preparing the same order again is harmless (same order number and amount).
func (s *Service) PrepareExtra(ctx context.Context, rentalID string, amountKRW int64) (Checkout, error) {
	return s.Prepare(ctx, ExtraOrderID(rentalID), amountKRW)
}

// ApproveExtra asks the PG to approve a rental's extra fare.
func (s *Service) ApproveExtra(ctx context.Context, rentalID, authToken string, amountKRW int64) Result {
	return s.Approve(ctx, ExtraOrderID(rentalID), authToken, amountKRW)
}

// ExtraStatus asks the PG what happened to the extra fare of a rental whose
// approval result was unclear.
func (s *Service) ExtraStatus(ctx context.Context, rentalID string, amountKRW int64) Result {
	return s.Status(ctx, ExtraOrderID(rentalID), amountKRW)
}

// ErrNoReceivable means an extra payment was to be recorded for a rental
// without a matching receivable. Nothing is recorded.
var ErrNoReceivable = errors.New("extra payment does not match the receivable")

// RecordExtraPayment appends the approved extra fare inside the caller's
// transaction, the one that moves the rental from due to settled. The amount
// must be the rental's receivable. A rental's extra fare is recorded once:
// calling it again records nothing.
func (s *Service) RecordExtraPayment(ctx context.Context, tx pgx.Tx, rentalID string, amountKRW int64, approvalNo string, at time.Time) error {
	q := ledger.New(tx)
	due, err := q.ExtraDueForRental(ctx, rentalID)
	if store.IsNotFound(err) {
		due = 0
	} else if err != nil {
		return fmt.Errorf("extra due: %w", err)
	}
	if due != amountKRW || due <= 0 {
		return fmt.Errorf("rental %s: paid %d, receivable %d: %w", rentalID, amountKRW, due, ErrNoReceivable)
	}
	if _, err := q.AppendExtraPaid(ctx, ledger.AppendExtraPaidParams{
		RentalID: rentalID, AmountKrw: amountKRW, PgApprovalNo: &approvalNo, RecordedAt: at,
	}); err != nil {
		return fmt.Errorf("append extra paid: %w", err)
	}
	return nil
}

// ExtraPayment is the recorded card payment of a rental's extra fare.
type ExtraPayment struct {
	AmountKRW  int64
	ApprovalNo string
	PaidAt     time.Time
}

// ExtraPaid returns the extra fare payment of a rental, or false if none was recorded.
func (s *Service) ExtraPaid(ctx context.Context, rentalID string) (ExtraPayment, bool, error) {
	row, err := ledger.New(s.pool).ExtraPaidForRental(ctx, rentalID)
	if store.IsNotFound(err) {
		return ExtraPayment{}, false, nil
	}
	if err != nil {
		return ExtraPayment{}, false, fmt.Errorf("extra paid: %w", err)
	}
	p := ExtraPayment{AmountKRW: row.AmountKrw, PaidAt: row.RecordedAt}
	if row.PgApprovalNo != nil {
		p.ApprovalNo = *row.PgApprovalNo
	}
	return p, true, nil
}
