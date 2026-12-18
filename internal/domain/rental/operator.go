package rental

// 운영자가 이용 건에 하는 일 (8-4단계, F23·F24·F28, S7): the admin screen looks
// rentals up, ends a ride whose bike cannot be locked, decides about a fault
// report and starts a stuck refund again. Only the ops module calls these
// (운영 → 대여). They take an admin ID and no owner; the caller writes the
// audit log.
//
//   - Ending a ride: the fare runs until the fault was reported (or until now
//     when no report is named), never longer than the manufacturer says the
//     bike was unlocked. The bike is suspended in the same transaction.
//   - A fault report is decided once, after the rental is over. Accepting it
//     cancels everything paid (refund.go), in the same transaction as the
//     decision; the card part follows at the PG with the usual retries.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"campusmobility/internal/shared/store"
)

// SearchPage is how many rentals Search returns at a time.
const SearchPage = 30

// Filter narrows Search. Empty fields do not narrow.
type Filter struct {
	UserID string // person id
	BikeID string
	States []State
	Before string // the last rental of the previous page
}

// Search returns rentals of everybody, the newest reservation first. next is
// the Before of the next page, "" when there is none.
func (s *Service) Search(ctx context.Context, f Filter) (rentals []Rental, next string, err error) {
	p := store.SearchRentalsParams{MaxRows: SearchPage + 1}
	if f.UserID != "" {
		p.UserID = &f.UserID
	}
	if f.BikeID != "" {
		p.BikeID = &f.BikeID
	}
	for _, st := range f.States {
		p.States = append(p.States, string(st))
	}
	if f.Before != "" {
		last, err := s.q.GetRental(ctx, f.Before)
		if store.IsNotFound(err) {
			return nil, "", ErrRentalNotFound
		}
		if err != nil {
			return nil, "", fmt.Errorf("get rental: %w", err)
		}
		p.BeforeAt, p.BeforeID = &last.CreatedAt, last.ID
	}
	rows, err := s.q.SearchRentals(ctx, p)
	if err != nil {
		return nil, "", fmt.Errorf("search rentals: %w", err)
	}
	if len(rows) > SearchPage {
		rows = rows[:SearchPage]
		next = rows[SearchPage-1].ID
	}
	rentals, err = s.completeAll(ctx, rows)
	return rentals, next, err
}

// Unpaid is what riders still owe (미수금).
type Unpaid struct {
	Rentals  []Rental // the oldest first, at most the limit asked for
	Total    int      // all of them
	TotalKRW int64
}

// Unpaid lists the rentals whose extra fare is not paid yet.
func (s *Service) Unpaid(ctx context.Context, limit int) (Unpaid, error) {
	total, err := s.q.UnpaidTotal(ctx)
	if err != nil {
		return Unpaid{}, fmt.Errorf("unpaid total: %w", err)
	}
	rows, err := s.q.ListUnpaidRentals(ctx, int32(limit))
	if err != nil {
		return Unpaid{}, fmt.Errorf("unpaid rentals: %w", err)
	}
	rentals, err := s.completeAll(ctx, rows)
	if err != nil {
		return Unpaid{}, err
	}
	return Unpaid{Rentals: rentals, Total: int(total.Rentals), TotalKRW: total.Krw}, nil
}

// Find returns any rental by its ID.
func (s *Service) Find(ctx context.Context, rentalID string) (Rental, error) {
	r, err := s.load(ctx, rentalID)
	if err != nil {
		return Rental{}, err
	}
	return s.withRunningFare(r), nil
}

func (s *Service) completeAll(ctx context.Context, rows []store.Rental) ([]Rental, error) {
	out := make([]Rental, 0, len(rows))
	for _, row := range rows {
		r, err := s.complete(ctx, row)
		if err != nil {
			return nil, err
		}
		out = append(out, s.withRunningFare(r))
	}
	return out, nil
}

// CanEndRide reports whether an operator can end the ride now.
func (r Rental) CanEndRide() bool { return r.State == InUse }

// EndRide ends a ride for the operator (F28) and takes the bike out of
// service, with the admin ID and the reason as its suspension; a bike already
// suspended keeps its first reason. The fare runs until the named report of
// this rental (faultID nil: until now). A normal return at the same moment wins
// or loses as a whole: then the answer is INVALID_STATE.
func (s *Service) EndRide(ctx context.Context, adminID, rentalID, reason string, faultID *int64) (Rental, error) {
	r, err := s.load(ctx, rentalID)
	if err != nil {
		return Rental{}, err
	}
	if !r.CanEndRide() || r.StartedAt == nil {
		return Rental{}, ErrInvalidState
	}
	now := s.Clock.Now()
	until := now
	if faultID != nil {
		i := slices.IndexFunc(r.Faults, func(f FaultReport) bool { return f.ID == *faultID })
		if i < 0 {
			return Rental{}, ErrFaultNotFound
		}
		if t := r.Faults[i].ReportedAt; t.Before(until) {
			until = t
		}
	}
	until = s.lockedBefore(ctx, r, until)

	err = store.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		q := store.New(tx)
		n, err := q.MarkEndedByOperator(ctx, store.MarkEndedByOperatorParams{
			ID: r.ID, CutOff: until, Now: now, NextCheckAt: now.Add(s.cfg.FirstCheckAfter),
		})
		if err != nil {
			return fmt.Errorf("mark ended by operator: %w", err)
		}
		if n == 0 {
			return ErrInvalidState
		}
		if _, err := q.SuspendBikeIfInService(ctx, store.SuspendBikeIfInServiceParams{
			ID: r.BikeID, Reason: reason, Now: now, SuspendedBy: adminID,
		}); err != nil {
			return fmt.Errorf("suspend bike: %w", err)
		}
		return nil
	})
	if err != nil {
		return Rental{}, err
	}
	s.Log.Warn("ride ended by an operator", "rental", r.ID, "bike", r.BikeID, "admin", adminID, "fare_until", until)
	if r, err = s.load(ctx, r.ID); err != nil {
		return Rental{}, err
	}
	if err := s.finishReturn(ctx, r); err != nil {
		// The ride has ended; the periodic job settles the fare.
		s.Log.Error("settle the ended ride", "rental", r.ID, "err", err)
	}
	return s.Find(ctx, r.ID)
}

// lockedBefore returns until, or the earlier moment the manufacturer says the
// bike was locked at: the rider must not pay for longer than a normal return
// would cost. It is never before the start of the ride. A manufacturer that
// does not answer does not stop the operator.
func (s *Service) lockedBefore(ctx context.Context, r Rental, until time.Time) time.Time {
	st, err := s.Device.GetStatus(ctx, r.BikeID)
	if err != nil {
		s.Log.Warn("ending a ride without the manufacturer's answer", "rental", r.ID, "bike", r.BikeID, "err", err)
	} else if st.Locked && st.LockedAt != nil && st.LockedAt.Before(until) {
		until = *st.LockedAt
	}
	if until.Before(*r.StartedAt) {
		until = *r.StartedAt
	}
	return until
}

// Fault is a fault report with the rental it belongs to.
type Fault struct {
	Report        FaultReport
	Rental        Rental
	BikeSuspended bool
}

// CanResolve reports whether the report can be decided now: it is open and
// the rental is over.
func (f Fault) CanResolve() bool { return f.resolvable() == nil }

// CanRefund reports whether accepting the report can cancel the payment now.
func (f Fault) CanRefund() bool { return f.CanResolve() && f.refundable() == nil }

func (f Fault) resolvable() error {
	switch {
	case f.Report.ResolvedAt != nil:
		return ErrFaultResolved
	case !f.Rental.over():
		return ErrInvalidState
	}
	return nil
}

func (f Fault) refundable() error {
	switch r := f.Rental; {
	case r.State == Due && r.ExtraApprovalAsked != nil:
		return ErrPaymentInProgress
	case r.State == Due || r.State == Settled:
		return nil
	}
	return ErrNotRefundable // cancelled or refunded: the payment was given back already
}

// over reports whether nothing more happens to the rental by itself but the
// payment of an extra fare or the end of a refund.
func (r Rental) over() bool {
	switch r.State {
	case Due, Settled, Cancelled, Refunding, Refunded:
		return true
	}
	return false
}

// OpenFaults lists the reports no operator has decided yet, the oldest first.
func (s *Service) OpenFaults(ctx context.Context) ([]Fault, error) {
	rows, err := s.q.ListOpenFaultReports(ctx)
	if err != nil {
		return nil, fmt.Errorf("open fault reports: %w", err)
	}
	return s.withRentals(ctx, rows)
}

// ResolvedFaults lists the reports decided last, the latest first.
func (s *Service) ResolvedFaults(ctx context.Context, limit int) ([]Fault, error) {
	rows, err := s.q.ListResolvedFaultReports(ctx, int32(limit))
	if err != nil {
		return nil, fmt.Errorf("resolved fault reports: %w", err)
	}
	return s.withRentals(ctx, rows)
}

func (s *Service) withRentals(ctx context.Context, rows []store.FaultReport) ([]Fault, error) {
	out := make([]Fault, 0, len(rows))
	for _, row := range rows {
		f, err := s.withRental(ctx, row)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, nil
}

func (s *Service) withRental(ctx context.Context, row store.FaultReport) (Fault, error) {
	r, err := s.Find(ctx, row.RentalID)
	if err != nil {
		return Fault{}, fmt.Errorf("rental of fault report %d: %w", row.ID, err)
	}
	bike, err := s.q.GetBike(ctx, row.BikeID)
	if err != nil {
		return Fault{}, fmt.Errorf("bike of fault report %d: %w", row.ID, err)
	}
	return Fault{Report: toFault(row), Rental: r, BikeSuspended: bike.Suspended}, nil
}

// FindFault returns any fault report by its ID.
func (s *Service) FindFault(ctx context.Context, id int64) (Fault, error) {
	row, err := s.q.GetFaultReport(ctx, id)
	if store.IsNotFound(err) {
		return Fault{}, ErrFaultNotFound
	}
	if err != nil {
		return Fault{}, fmt.Errorf("get fault report: %w", err)
	}
	return s.withRental(ctx, row)
}

// ResolveFault closes a fault report with the operator's decision (F28). With
// refund the report is accepted and everything paid for the rental goes back:
// credit and an unpaid extra fare at once, card payments as soon as the PG
// confirms. The decision and the start of the refund are one transaction, so
// neither is left without the other. The bike's suspension does not change.
func (s *Service) ResolveFault(ctx context.Context, adminID string, id int64, refund bool, note string) (Fault, error) {
	f, err := s.FindFault(ctx, id)
	if err != nil {
		return Fault{}, err
	}
	err = s.resolveFault(ctx, adminID, f, refund, note)
	if errors.Is(err, errNotMoved) {
		// Somebody was faster: an operator, or the rider paying the extra
		// fare. The new state says which refusal it is.
		if f, err = s.FindFault(ctx, id); err != nil {
			return Fault{}, err
		}
		if err = s.refused(f, refund); err == nil {
			err = ErrInvalidState
		}
	}
	if err != nil {
		return Fault{}, err
	}
	s.Log.Info("fault report resolved", "fault", id, "rental", f.Rental.ID, "admin", adminID, "refund", refund)
	if refund {
		if err := s.refundNow(ctx, f.Rental.ID); err != nil {
			// The refund has started; the periodic job tries again.
			s.Log.Error("refund after a fault report", "rental", f.Rental.ID, "err", err)
		}
	}
	return s.FindFault(ctx, id)
}

// refused says why the report cannot be decided this way now, or nil.
func (s *Service) refused(f Fault, refund bool) error {
	if err := f.resolvable(); err != nil {
		return err
	}
	if refund {
		return f.refundable()
	}
	return nil
}

func (s *Service) resolveFault(ctx context.Context, adminID string, f Fault, refund bool, note string) error {
	if err := s.refused(f, refund); err != nil {
		return err
	}
	now := s.Clock.Now()
	return store.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		q := store.New(tx)
		n, err := q.ResolveFaultReport(ctx, store.ResolveFaultReportParams{
			ID: f.Report.ID, Now: now, ResolvedBy: adminID, RefundAccepted: refund, ResolutionNote: note,
		})
		if err != nil {
			return fmt.Errorf("resolve fault report: %w", err)
		}
		if n == 0 {
			return errNotMoved
		}
		if !refund {
			return nil
		}
		n, err = q.MarkFaultRefund(ctx, store.MarkFaultRefundParams{ID: f.Rental.ID, Now: now, NextCheckAt: now.Add(s.cfg.RecheckEvery)})
		if err != nil {
			return fmt.Errorf("mark fault refund: %w", err)
		}
		if n == 0 {
			return errNotMoved
		}
		return s.Billing.StartRefund(ctx, tx, f.Rental.ID, now)
	})
}

// CanRetryRefund reports whether the retries of a refund are used up.
func (r Rental) CanRetryRefund() bool { return r.State == Refunding && r.RefundFailedAt != nil }

// RetryRefund starts the attempts of a refund again that stopped after every
// retry (F24). The PG is asked first, so a payment the operator cancelled at
// the PG themselves only gets confirmed. The first attempt is made at once.
func (s *Service) RetryRefund(ctx context.Context, rentalID string) (Rental, error) {
	r, err := s.load(ctx, rentalID)
	if err != nil {
		return Rental{}, err
	}
	if !r.CanRetryRefund() {
		return Rental{}, ErrInvalidState
	}
	n, err := s.q.RestartRefund(ctx, store.RestartRefundParams{ID: r.ID, Now: s.Clock.Now()})
	if err != nil {
		return Rental{}, fmt.Errorf("restart refund: %w", err)
	}
	if n == 0 {
		return Rental{}, ErrInvalidState // another operator was faster, or it was just confirmed
	}
	if err := s.refundNow(ctx, r.ID); err != nil {
		// The attempts have started again; the periodic job goes on.
		s.Log.Error("retry refund", "rental", r.ID, "err", err)
	}
	return s.Find(ctx, r.ID)
}
