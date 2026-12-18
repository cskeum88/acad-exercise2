package rental

// 결제 취소 (8단계, F40): 해제 요청 중(unlocking), 취소·만료(cancelled), 또는 탄 뒤(정산 완료 settled, 미수금 due)
// → 결제 취소 중(refunding) → 결제 취소됨(refunded).
//
//   - The lock did not open: the manufacturer still reports it locked
//     UnlockWait after the request. If the manufacturer had taken the request
//     the bike is to blame and is suspended in the same transaction; if the
//     request never got there (an outage) the bike stays rentable. No answer
//     from the manufacturer decides nothing.
//   - The card was approved after the reservation ended: found by asking the
//     PG about an approval whose answer never came, by a PG notice, or by the
//     reconciliation (SettleMismatches).
//   - The operator accepted a fault report after the ride (operator.go): all
//     that was paid goes back, the extra fare too.
//   - The credit part goes back at once. The card part is refunded only when
//     the PG confirms the cancel; it is asked before every cancel.
//   - A cancel is retried every RecheckEvery, RefundRetries times. Then the
//     rental stays refunding with RefundFailedAt set, for the operator, who can
//     start the retries again (RetryRefund).

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"campusmobility/internal/domain/billing"
	"campusmobility/internal/shared/store"
)

// RefundReason says why a rental's payment is cancelled.
type RefundReason string

const (
	RefundUnlockFailed RefundReason = "unlock_failed" // 잠금이 풀리지 않음
	RefundLateApproval RefundReason = "late_approval" // 예약이 끝난 뒤에 카드가 승인됨
	// The operator accepted a fault report of a finished ride (F28).
	RefundFaultAccepted RefundReason = "fault_accepted"
)

// SuspendedUnlockFailed is the suspension reason operators see on a bike
// whose lock did not open.
const SuspendedUnlockFailed = "잠금이 풀리지 않음 (자동 중지)"

// suspendedBySystem is who suspended a bike when no operator did.
const suspendedBySystem = "system"

// unlockFailed ends a rental whose lock did not open: its payment is
// cancelled and, when the manufacturer had taken the unlock request, the bike
// suspended, in one transaction. When the bike was found unlocked at the same
// moment, only one of the two happens.
func (s *Service) unlockFailed(ctx context.Context, r Rental) error {
	now := s.Clock.Now()
	bikeFailed := r.unlockAccepted != nil
	err := store.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		q := store.New(tx)
		n, err := q.MarkUnlockFailed(ctx, store.MarkUnlockFailedParams{ID: r.ID, Now: now, NextCheckAt: now.Add(s.cfg.RecheckEvery)})
		if err != nil {
			return fmt.Errorf("mark unlock failed: %w", err)
		}
		if n == 0 {
			return errNotMoved
		}
		if bikeFailed {
			if _, err := q.SuspendBikeIfInService(ctx, store.SuspendBikeIfInServiceParams{
				ID: r.BikeID, Reason: SuspendedUnlockFailed, Now: now, SuspendedBy: suspendedBySystem,
			}); err != nil {
				return fmt.Errorf("suspend bike: %w", err)
			}
		}
		return s.Billing.StartRefund(ctx, tx, r.ID, now)
	})
	if errors.Is(err, errNotMoved) {
		return nil
	}
	if err != nil {
		return err
	}
	if bikeFailed {
		s.Log.Error("the lock did not open: cancelling the payment, bike suspended", "rental", r.ID, "bike", r.BikeID)
	} else {
		s.Log.Warn("the unlock request did not reach the manufacturer: cancelling the payment, bike not suspended", "rental", r.ID, "bike", r.BikeID)
	}
	s.refreshList(ctx)
	return s.refundNow(ctx, r.ID)
}

// errNotMoved rolls a transaction back whose conditional update changed no
// row: someone else moved the rental first.
var errNotMoved = errors.New("rental not moved")

// checkLateApproval asks the PG whether the card of a rental that ended
// without a reservation was approved after all, and then cancels the payment.
// A rental that was reserved gave its payment back as credit: not late.
func (s *Service) checkLateApproval(ctx context.Context, r Rental) error {
	if r.ReservedAt != nil || r.CardKRW == 0 {
		return s.stopChecking(ctx, r)
	}
	res := s.Billing.Status(ctx, r.ID, r.CardKRW)
	switch res.Outcome {
	case billing.Approved:
		return s.refundLateApproval(ctx, r, res.ApprovalNo)
	case billing.Unknown:
		s.recheckLater(ctx, r.ID)
	default:
		// Not approved. An approval that still goes through later, or one
		// with another amount, is found by the reconciliation.
		return s.stopChecking(ctx, r)
	}
	return nil
}

// stopChecking ends the checks of a rental, unless it left the state it was
// checked in: a refund started meanwhile must keep its own check time.
func (s *Service) stopChecking(ctx context.Context, r Rental) error {
	err := s.q.SetNextCheckInState(ctx, store.SetNextCheckInStateParams{ID: r.ID, State: string(r.State)})
	if err != nil {
		return fmt.Errorf("stop checking: %w", err)
	}
	return nil
}

// refundLateApproval records the late approval, so the ledger agrees with
// the PG, and starts its refund in one transaction. A rental that has not
// ended, or was reserved before it ended, is left as it is.
func (s *Service) refundLateApproval(ctx context.Context, r Rental, approvalNo string) error {
	now := s.Clock.Now()
	err := store.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		n, err := store.New(tx).MarkLateApproval(ctx, store.MarkLateApprovalParams{ID: r.ID, Now: now, NextCheckAt: now.Add(s.cfg.RecheckEvery)})
		if err != nil {
			return fmt.Errorf("mark late approval: %w", err)
		}
		if n == 0 {
			return errNotMoved
		}
		if err := s.Billing.RecordPrepayment(ctx, tx, r.ID, r.CardKRW, approvalNo, now); err != nil {
			return err
		}
		return s.Billing.StartRefund(ctx, tx, r.ID, now)
	})
	if errors.Is(err, errNotMoved) {
		return nil
	}
	if err != nil {
		return err
	}
	s.Log.Warn("card approved after the reservation ended: cancelling the payment", "rental", r.ID)
	return s.refundNow(ctx, r.ID)
}

// refundNow makes the first attempt right after a rental became refunding.
func (s *Service) refundNow(ctx context.Context, id string) error {
	r, err := s.load(ctx, id)
	if err != nil || r.State != Refunding {
		return err // paid wholly with credit: refunded already
	}
	return s.checkRefund(ctx, r)
}

// checkRefund makes one attempt to cancel the card payments. The attempt is
// counted before the PG is asked, so a restart cannot add attempts.
func (s *Service) checkRefund(ctx context.Context, r Rental) error {
	if r.RefundFailedAt != nil {
		return s.stopChecking(ctx, r)
	}
	if r.RefundAttempts > s.cfg.RefundRetries { // stopped before giving up was recorded
		return s.giveUpRefund(ctx, r)
	}
	n, err := s.q.BeginRefundAttempt(ctx, store.BeginRefundAttemptParams{
		ID: r.ID, SeenAttempts: int32(r.RefundAttempts), NextCheckAt: s.Clock.Now().Add(s.cfg.RecheckEvery),
	})
	if err != nil {
		return fmt.Errorf("begin refund attempt: %w", err)
	}
	if n == 0 {
		return nil // another check is at it
	}
	done, err := s.Billing.CancelPayments(ctx, r.ID)
	if err != nil { // counted like an attempt the PG did not answer
		s.Log.Error("cancel payments", "rental", r.ID, "err", err)
	}
	if done {
		return s.finishRefund(ctx, r.ID)
	}
	if r.RefundAttempts == s.cfg.RefundRetries {
		return s.giveUpRefund(ctx, r)
	}
	return nil
}

// finishRefund moves refunding → refunded and records the cancelled card
// payments in one transaction. Running it twice records the ledger once.
func (s *Service) finishRefund(ctx context.Context, id string) error {
	now := s.Clock.Now()
	return store.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		n, err := store.New(tx).MarkRefunded(ctx, store.MarkRefundedParams{ID: id, Now: now})
		if err != nil {
			return fmt.Errorf("mark refunded: %w", err)
		}
		if n == 0 {
			return nil // already refunded
		}
		return s.Billing.RecordRefund(ctx, tx, id, now)
	})
}

func (s *Service) giveUpRefund(ctx context.Context, r Rental) error {
	n, err := s.q.MarkRefundFailed(ctx, store.MarkRefundFailedParams{ID: r.ID, Now: s.Clock.Now()})
	if err != nil {
		return fmt.Errorf("mark refund failed: %w", err)
	}
	if n == 1 {
		s.Log.Error("payment not cancelled after every retry: an operator must look", "rental", r.ID)
	}
	return nil
}

// SettleMismatches looks again at the orders the reconciliation found in the
// PG's hands but not in the ledger: a card approved after its reservation
// ended is refunded, and a refund the PG confirms is finished. The periodic
// job calls it after each reconciliation (정산은 대여를 부르지 않는다, R5).
// Like a notice, a mismatch only says which order to ask the PG about.
func (s *Service) SettleMismatches(ctx context.Context) error {
	open, err := s.Billing.OpenMismatches(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, m := range open {
		if m.RentalID == "" || (m.Kind != billing.MismatchPGOnly && m.Kind != billing.MismatchPGCancelled) {
			continue
		}
		if err := s.HandlePaymentNotice(ctx, m.OrderID); err != nil {
			errs = append(errs, fmt.Errorf("order %s: %w", m.OrderID, err))
		}
	}
	return errors.Join(errs...)
}

// approvalLimit is until when a bike is kept for an approval whose result is
// unknown (3분 직전의 승인: 최대 1분 더).
func (s *Service) approvalLimit(r Rental) time.Time { return r.PaymentDeadline.Add(s.cfg.ApprovalWait) }
