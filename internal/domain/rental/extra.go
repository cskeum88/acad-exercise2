package rental

// 추가 요금 결제 (3단계, F11): 미수금(due) → 정산 완료(settled).
//
//   - The PG order number is billing.ExtraOrderID(rental ID), so the same
//     request is approved and recorded once (implementation-plan.md 3.1).
//   - Approval is asked by the system with the card authentication result. An
//     unclear answer marks "extra approval requested" and the periodic job
//     asks the PG (Status) until it knows; while it waits, new requests are
//     refused with PAYMENT_IN_PROGRESS. A declined card clears the mark and
//     the rental stays due.
//   - due → settled and the ledger's extra_paid change in one transaction (AD-I002, R4).
//   - The extra fare is paid by card only in step 3 (no credit).
//   - While a rental is due the person cannot reserve (UNPAID_FARE, step 8);
//     paying lifts it at once.

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"campusmobility/internal/domain/billing"
	"campusmobility/internal/shared/store"
)

// PayExtraFare pays the extra fare of the user's due rental by card. It
// returns the rental settled once the PG approved, or still due while the
// approval result is unknown (the job settles it). Paying a rental whose
// extra fare was already paid returns it as it is.
func (s *Service) PayExtraFare(ctx context.Context, userID, rentalID, authToken string) (Rental, error) {
	r, err := s.owned(ctx, userID, rentalID)
	if err != nil {
		return Rental{}, err
	}
	if r, done, err := s.extraAnswer(ctx, r); done {
		return r, err
	}
	extra := *r.ExtraKRW
	// The screen prepared the order when it showed the due rental; preparing
	// again is harmless and makes sure the PG knows the order and amount.
	if _, err := s.Billing.PrepareExtra(ctx, r.ID, extra); err != nil {
		s.Log.Warn("prepare extra payment failed", "rental", r.ID, "err", err)
		return Rental{}, ErrPaymentUnavailable
	}

	now := s.Clock.Now()
	next := now.Add(s.cfg.FirstCheckAfter)
	n, err := s.q.MarkExtraApprovalRequested(ctx, store.MarkExtraApprovalRequestedParams{ID: r.ID, Now: &now, NextCheckAt: &next})
	if err != nil {
		return Rental{}, fmt.Errorf("mark extra approval requested: %w", err)
	}
	if n == 0 {
		// Another request asked first (a second tap), or it was paid meanwhile.
		r, err := s.load(ctx, r.ID)
		if err != nil {
			return Rental{}, err
		}
		if r, done, err := s.extraAnswer(ctx, r); done {
			return r, err
		}
		return Rental{}, ErrPaymentInProgress // the other request has just been answered: try again
	}

	res := s.Billing.ApproveExtra(ctx, r.ID, authToken, extra)
	switch res.Outcome {
	case billing.Approved:
		if err := s.finalizeExtraPaid(ctx, r, res.ApprovalNo); err != nil {
			return Rental{}, err
		}
	case billing.Declined:
		// The PG answered: nothing is pending, the user may pay again.
		s.clearExtraApproval(ctx, r.ID, now)
		return Rental{}, ErrPaymentDeclined
	case billing.Mismatch:
		// Never treat as paid. The job keeps asking; operators see it in step 8.
		s.Log.Error("extra fare amount mismatch", "rental", r.ID)
	case billing.Unknown:
		// The periodic job asks the PG after FirstCheckAfter.
	}
	return s.Get(ctx, userID, r.ID)
}

// extraAnswer answers an extra payment for a rental that cannot be paid now.
// done is false for a due rental with no approval pending, which goes on.
func (s *Service) extraAnswer(ctx context.Context, r Rental) (Rental, bool, error) {
	switch {
	case r.State == Settled && r.ExtraPaidAt != nil:
		return s.withExtras(ctx, r), true, nil // paid: answer the same way again
	case r.State != Due || r.ExtraKRW == nil || *r.ExtraKRW <= 0:
		return Rental{}, true, ErrNoExtraFare
	case r.ExtraApprovalAsked != nil:
		return Rental{}, true, ErrPaymentInProgress
	}
	return r, false, nil
}

// checkExtraPayment asks the PG about an extra fare approval whose answer did
// not come. Approved settles the rental; declined (no such approval at the
// PG) lets the user pay again; anything unclear is asked again a minute later.
func (s *Service) checkExtraPayment(ctx context.Context, r Rental) error {
	if r.ExtraApprovalAsked == nil || r.ExtraKRW == nil {
		s.clearCheck(ctx, r.ID)
		return nil
	}
	res := s.Billing.ExtraStatus(ctx, r.ID, *r.ExtraKRW)
	switch res.Outcome {
	case billing.Approved:
		return s.finalizeExtraPaid(ctx, r, res.ApprovalNo)
	case billing.Declined:
		s.clearExtraApproval(ctx, r.ID, *r.ExtraApprovalAsked)
	default:
		s.recheckLater(ctx, r.ID) // never let the user pay twice while the PG may have approved
	}
	return nil
}

// finalizeExtraPaid moves due → settled and records the card payment of the
// extra fare in one transaction. Running it twice records the ledger once.
func (s *Service) finalizeExtraPaid(ctx context.Context, r Rental, approvalNo string) error {
	now := s.Clock.Now()
	return store.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		n, err := store.New(tx).MarkExtraPaid(ctx, store.MarkExtraPaidParams{ID: r.ID, Now: now})
		if err != nil {
			return fmt.Errorf("mark extra paid: %w", err)
		}
		if n == 0 {
			return nil // already settled
		}
		return s.Billing.RecordExtraPayment(ctx, tx, r.ID, *r.ExtraKRW, approvalNo, now)
	})
}

// clearExtraApproval removes the "approval requested" mark the request at
// askedAt set, unless a newer request replaced it.
func (s *Service) clearExtraApproval(ctx context.Context, id string, askedAt time.Time) {
	if _, err := s.q.ClearExtraApprovalRequest(ctx, store.ClearExtraApprovalRequestParams{
		ID: id, AskedAt: &askedAt, Now: s.Clock.Now(),
	}); err != nil {
		s.Log.Error("clear extra approval request", "rental", id, "err", err)
	}
}

// withExtras adds what the screen needs for the extra fare: the payment
// window while due. A PG that cannot prepare leaves it out; the screen then
// says it cannot take the payment now.
func (s *Service) withExtras(ctx context.Context, r Rental) Rental {
	if r.State != Due || r.ExtraKRW == nil || *r.ExtraKRW <= 0 {
		return r
	}
	c, err := s.Billing.PrepareExtra(ctx, r.ID, *r.ExtraKRW)
	if err != nil {
		s.Log.Warn("prepare extra payment failed", "rental", r.ID, "err", err)
		return r
	}
	r.ExtraCheckout = &c
	return r
}
