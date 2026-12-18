package rental

// PG 통보 (4단계, implementation-plan.md 3.3): 통보는 "이 주문을 다시 확인해 보라"는 신호일 뿐이다.

import (
	"context"
	"fmt"

	"campusmobility/internal/domain/billing"
	"campusmobility/internal/shared/store"
)

// HandlePaymentNotice is called by the notification boundary after the
// signature is verified. Only the order number is trusted: the PG is asked
// for the state and the amount. A notice speeds up an approval this system
// asked for and is still waiting on, the refund of a card approved after the
// reservation ended, and the end of a refund. Everything else is left as it
// is: a second notice finds the rental already paid, an answer that is not an
// approval is judged by the periodic job at its own time, and an approval
// nobody waits for is found by the reconciliation (billing.Reconciler), which
// comes back here (SettleMismatches).
func (s *Service) HandlePaymentNotice(ctx context.Context, orderID string) error {
	rentalID, extra := billing.RentalOfOrder(orderID)
	row, err := s.q.GetRental(ctx, rentalID)
	if store.IsNotFound(err) {
		s.Log.Warn("payment notice for an unknown order", "order", orderID)
		return nil
	}
	if err != nil {
		return fmt.Errorf("get rental: %w", err)
	}
	r, err := s.fromRow(ctx, row)
	if err != nil {
		return err
	}
	switch {
	case !extra && r.State == PaymentPending && r.ApprovalAsked != nil:
		if res := s.Billing.Status(ctx, r.ID, r.CardKRW); res.Outcome == billing.Approved {
			return s.finalizeApproved(ctx, r, res.ApprovalNo)
		}
	case !extra && r.State == Cancelled:
		return s.checkLateApproval(ctx, r)
	case r.State == Refunding: // about the prepayment or, after a ride, the extra fare
		done, err := s.Billing.PaymentsCancelled(ctx, r.ID)
		if err != nil {
			return err
		}
		if done {
			return s.finishRefund(ctx, r.ID)
		}
	case extra && r.State == Due && r.ExtraApprovalAsked != nil && r.ExtraKRW != nil:
		if res := s.Billing.ExtraStatus(ctx, r.ID, *r.ExtraKRW); res.Outcome == billing.Approved {
			return s.finalizeExtraPaid(ctx, r, res.ApprovalNo)
		}
	}
	return nil
}
