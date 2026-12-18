package billing

// 결제 취소 (8단계, F40): 카드로 낸 것을 PG에서 취소하고, 적립금으로 낸 몫은 적립금으로 되돌린다.
// 카드로 낸 것은 선결제와, 탄 뒤에 운영자가 고장 신고를 인정했을 때(8-4단계, F28)는 추가 요금까지다.
// 상태를 바꾸는 것과 다시 시도하는 때는 대여 모듈이 정한다 (architecture.md 6.5 결제 취소 흐름).

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"campusmobility/internal/port"
	"campusmobility/internal/shared/store/ledger"
)

// Ledger entry kinds of a refund (db/migrations 0011, 0014).
const (
	KindPrepayRefunded = "prepay_refunded" // card prepayment cancelled at the PG (−)
	KindExtraRefunded  = "extra_refunded"  // card payment of the extra fare cancelled at the PG (−)
	KindExtraWaived    = "extra_waived"    // unpaid extra fare that is not collected any more (− receivable)
)

// ErrCreditedAlready means a refund was to start for a rental whose card
// payment was already given back as credit. Nothing is recorded.
var ErrCreditedAlready = errors.New("the payment was already given back as credit")

// StartRefund does the part of a refund that needs no PG, inside the caller's
// transaction, the one that moves the rental to refunding (or straight to
// refunded when nothing was paid by card): the credit part is given back and
// an unpaid extra fare is waived. Credit that its expiry already gave back is
// not given twice. The card payments follow with CancelPayments and
// RecordRefund.
func (s *Service) StartRefund(ctx context.Context, tx pgx.Tx, rentalID string, at time.Time) error {
	q := ledger.New(tx)
	m, err := q.RentalMoney(ctx, rentalID)
	if err != nil {
		return fmt.Errorf("rental money: %w", err)
	}
	if m.CreditEarnedKrw > m.LedgerCreditUsedKrw {
		return fmt.Errorf("rental %s: credited %d, credit used %d: %w", rentalID, m.CreditEarnedKrw, m.LedgerCreditUsedKrw, ErrCreditedAlready)
	}
	if m.LedgerCreditUsedKrw > 0 {
		if _, err := q.AppendCreditEarned(ctx, ledger.AppendCreditEarnedParams{
			RentalID: rentalID, AmountKrw: m.LedgerCreditUsedKrw, RecordedAt: at,
		}); err != nil {
			return fmt.Errorf("append credit earned: %w", err)
		}
	}
	if unpaid := m.ExtraDueKrw - m.ExtraPaidKrw; unpaid > 0 {
		if _, err := q.AppendExtraWaived(ctx, ledger.AppendExtraWaivedParams{
			RentalID: rentalID, AmountKrw: unpaid, RecordedAt: at,
		}); err != nil {
			return fmt.Errorf("append extra waived: %w", err)
		}
	}
	return nil
}

// cardPayments lists what the ledger says a rental paid by card: the
// prepayment, and the extra fare. A refund cancels exactly these.
func cardPayments(ctx context.Context, q *ledger.Queries, rentalID string) ([]ledger.ListCardEntriesRow, error) {
	entries, err := q.ListCardEntries(ctx, []string{rentalID})
	if err != nil {
		return nil, fmt.Errorf("card entries: %w", err)
	}
	var paid []ledger.ListCardEntriesRow
	for _, e := range entries {
		if e.Kind == KindPrepayApproved || e.Kind == KindExtraPaid {
			paid = append(paid, e)
		}
	}
	if len(paid) == 0 {
		return nil, fmt.Errorf("rental %s: no card payment to cancel", rentalID)
	}
	return paid, nil
}

// CancelPayments cancels a rental's card payments at the PG and reports
// whether the PG confirms that all of them are cancelled. Repeating it is
// safe (CancelOrder). False means not confirmed: try again later.
func (s *Service) CancelPayments(ctx context.Context, rentalID string) (bool, error) {
	return s.allCards(ctx, rentalID, s.CancelOrder)
}

// PaymentsCancelled asks the PG whether all of a rental's card payments are
// cancelled. It changes nothing at the PG.
func (s *Service) PaymentsCancelled(ctx context.Context, rentalID string) (bool, error) {
	return s.allCards(ctx, rentalID, s.OrderCancelled)
}

// allCards runs check on every card payment of a rental, also after one of
// them failed, so one stuck order does not hold up the other.
func (s *Service) allCards(ctx context.Context, rentalID string, check func(ctx context.Context, orderID string, amountKRW int64) bool) (bool, error) {
	paid, err := cardPayments(ctx, ledger.New(s.pool), rentalID)
	if err != nil {
		return false, err
	}
	all := true
	for _, p := range paid {
		if !check(ctx, orderOf(p.RentalID, p.Kind), p.AmountKrw) {
			all = false
		}
	}
	return all, nil
}

// CancelOrder cancels one card payment at the PG and reports whether the PG
// confirms that it is cancelled. It asks first and sends the cancel only for
// a payment that is still approved, so repeating it is safe; then it asks
// again, so a lost answer to the cancel does not matter.
func (s *Service) CancelOrder(ctx context.Context, orderID string, amountKRW int64) bool {
	info, err := s.pay.Get(ctx, orderID)
	if err != nil {
		s.log.Warn("cancel payment: the PG does not answer", "order", orderID, "err", err)
		return false
	}
	if info.State != port.PaymentApproved {
		return s.cancelled(orderID, info, amountKRW)
	}
	if info.AmountKRW != amountKRW {
		s.log.Error("cancel payment: amount mismatch, not cancelled", "order", orderID, "want", amountKRW, "got", info.AmountKRW)
		return false
	}
	if err := s.pay.Cancel(ctx, orderID, amountKRW); err != nil {
		s.log.Warn("cancel payment unclear", "order", orderID, "err", err)
	}
	return s.OrderCancelled(ctx, orderID, amountKRW)
}

// OrderCancelled asks the PG whether one card payment is cancelled.
func (s *Service) OrderCancelled(ctx context.Context, orderID string, amountKRW int64) bool {
	info, err := s.pay.Get(ctx, orderID)
	if err != nil {
		s.log.Warn("payment status unclear", "order", orderID, "err", err)
		return false
	}
	return s.cancelled(orderID, info, amountKRW)
}

func (s *Service) cancelled(orderID string, info port.PaymentInfo, amountKRW int64) bool {
	if info.State == port.PaymentCancelled && info.AmountKRW == amountKRW {
		return true
	}
	s.log.Warn("payment not cancelled", "order", orderID, "state", info.State, "want", amountKRW, "got", info.AmountKRW)
	return false
}

// RecordRefund appends the confirmed cancels of a rental's card payments
// inside the caller's transaction, the one that moves the rental to refunded.
// Amounts and approval numbers are those of the recorded approvals. Each
// payment is refunded once: calling it again records nothing.
func (s *Service) RecordRefund(ctx context.Context, tx pgx.Tx, rentalID string, at time.Time) error {
	q := ledger.New(tx)
	paid, err := cardPayments(ctx, q, rentalID)
	if err != nil {
		return err
	}
	for _, p := range paid {
		if p.Kind == KindExtraPaid {
			_, err = q.AppendExtraRefunded(ctx, ledger.AppendExtraRefundedParams{
				RentalID: rentalID, AmountKrw: p.AmountKrw, PgApprovalNo: p.PgApprovalNo, RecordedAt: at,
			})
		} else {
			_, err = q.AppendPrepayRefunded(ctx, ledger.AppendPrepayRefundedParams{
				RentalID: rentalID, AmountKrw: p.AmountKrw, PgApprovalNo: p.PgApprovalNo, RecordedAt: at,
			})
		}
		if err != nil {
			return fmt.Errorf("append the cancel of %s: %w", p.Kind, err)
		}
	}
	return nil
}
