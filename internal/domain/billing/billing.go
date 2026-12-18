// Package billing is 정산: fees, the ledger, credits (적립금), payment
// approval and cancel. Only this module writes amounts and ledger entries
// (architecture.md 5.3 R4). It never calls the rental module (R5); rental
// calls billing.
//
// Credits have no balance column: a person's balance is the sum of their
// credit_earned minus credit_used ledger entries (architecture.md ④ 거래 원장).
package billing

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"campusmobility/internal/port"
	"campusmobility/internal/shared/feerule"
	"campusmobility/internal/shared/store"
	"campusmobility/internal/shared/store/ledger"
)

// Ledger entry kinds (db/migrations 0001, 0006). Every amount is positive;
// the kind says which way it goes.
const (
	KindPrepayApproved = "prepay_approved" // card prepayment approved by the PG
	KindCreditUsed     = "credit_used"     // credit spent on a prepayment (−)
	KindCreditEarned   = "credit_earned"   // credit given back on cancel or expiry (+)
)

// Checkout is what the browser needs to open the PG payment window.
type Checkout struct {
	OrderID   string
	AmountKRW int64
	Token     string
}

// Outcome of an approval or a status check.
type Outcome int

const (
	// Unknown means the result is unclear. Check again later with Status.
	Unknown Outcome = iota
	Approved
	Declined
	// Mismatch means the PG reports a different amount. Never treat as paid.
	Mismatch
)

// Result is the outcome of Approve or Status.
type Result struct {
	Outcome    Outcome
	ApprovalNo string
}

// Service is the billing module.
type Service struct {
	pool  *pgxpool.Pool
	pay   port.Payment
	log   *slog.Logger
	rules *feerule.Book // 요금 규칙 읽기: the applied versions of the fee rule file
}

// New creates the billing module. Fares follow the fee rule version each
// rental is pinned to (fee_rule_versions, applied by feerule.Watcher). Calls
// to pay get DefaultLimits.
func New(pool *pgxpool.Pool, pay port.Payment, log *slog.Logger) *Service {
	return &Service{pool: pool, pay: LimitCalls(pay, DefaultLimits()), log: log, rules: feerule.NewBook(pool)}
}

// CurrentRule returns the fee rule version a rental created now is pinned
// to: the latest one applied from the fee rule file. Its bike rule's base
// fare is the prepayment and its hold the reservation hold after payment.
func (s *Service) CurrentRule(ctx context.Context) (feerule.Version, error) {
	return s.rules.Current(ctx)
}

// Rule returns fee rule version n, the rule a rental was pinned to when it
// was created (AD-F003). A rental keeps it to the end, whatever the file says now.
func (s *Service) Rule(ctx context.Context, n int64) (feerule.Version, error) {
	return s.rules.Get(ctx, n)
}

// PrepaySplit is how a prepayment is paid: credit first, the rest by card.
type PrepaySplit struct {
	CreditUsedKRW int64
	CardKRW       int64 // 0: no payment window, the rental is reserved at once
}

// UseCredit pays as much of a new rental's prepayment as the person's credit
// allows, inside the caller's transaction (the one that inserts the rental),
// so a rental that is not created uses no credit. It appends credit_used and
// records the split on the rental.
//
// The balance never goes negative: a per-person transaction lock makes
// concurrent uses of one person's credit wait for each other, so each one
// reads the balance after the previous one's use is committed.
func (s *Service) UseCredit(ctx context.Context, tx pgx.Tx, personID, rentalID string, prepayKRW int64, at time.Time) (PrepaySplit, error) {
	q := ledger.New(tx)
	if err := q.LockCredit(ctx, personID); err != nil {
		return PrepaySplit{}, fmt.Errorf("lock credit: %w", err)
	}
	balance, err := q.CreditBalance(ctx, personID)
	if err != nil {
		return PrepaySplit{}, fmt.Errorf("credit balance: %w", err)
	}
	use := min(max(balance, 0), prepayKRW)
	if use == 0 {
		return PrepaySplit{CardKRW: prepayKRW}, nil
	}
	if _, err := q.AppendEntry(ctx, ledger.AppendEntryParams{
		RentalID: rentalID, Kind: KindCreditUsed, AmountKrw: use, RecordedAt: at,
	}); err != nil {
		return PrepaySplit{}, fmt.Errorf("append credit used: %w", err)
	}
	n, err := q.SetPrepaySplit(ctx, ledger.SetPrepaySplitParams{ID: rentalID, CreditUsedKrw: use})
	if err != nil {
		return PrepaySplit{}, fmt.Errorf("set prepay split: %w", err)
	}
	if n != 1 {
		return PrepaySplit{}, fmt.Errorf("set prepay split: rental %s is not a new payment_pending rental", rentalID)
	}
	return PrepaySplit{CreditUsedKRW: use, CardKRW: prepayKRW - use}, nil
}

// CreditBack gives back as credit everything actually paid for a rental that
// ended without a ride (cancelled, payment timeout, hold expired): the card
// prepayment if it was approved, plus the credit used. It runs inside the
// caller's transaction, the one that ends the rental, and credits a rental at
// most once: calling it again returns the first amount. It returns the
// amount credited (0 when nothing was paid).
func (s *Service) CreditBack(ctx context.Context, tx pgx.Tx, rentalID string, at time.Time) (int64, error) {
	q := ledger.New(tx)
	paid, err := q.PaidForRental(ctx, rentalID)
	if err != nil {
		return 0, fmt.Errorf("paid for rental: %w", err)
	}
	if paid == 0 {
		return 0, nil
	}
	n, err := q.AppendCreditEarned(ctx, ledger.AppendCreditEarnedParams{RentalID: rentalID, AmountKrw: paid, RecordedAt: at})
	if err != nil {
		return 0, fmt.Errorf("append credit earned: %w", err)
	}
	if n == 0 {
		return creditedFor(ctx, q, rentalID) // already credited
	}
	return paid, nil
}

// Credited returns what a rental's cancel or expiry credited (0 if none).
func (s *Service) Credited(ctx context.Context, rentalID string) (int64, error) {
	return creditedFor(ctx, ledger.New(s.pool), rentalID)
}

// CreditBalance returns a person's credit balance: credit earned minus credit used.
func (s *Service) CreditBalance(ctx context.Context, personID string) (int64, error) {
	b, err := ledger.New(s.pool).CreditBalance(ctx, personID)
	if err != nil {
		return 0, fmt.Errorf("credit balance: %w", err)
	}
	return b, nil
}

func creditedFor(ctx context.Context, q *ledger.Queries, rentalID string) (int64, error) {
	amount, err := q.CreditedForRental(ctx, rentalID)
	if store.IsNotFound(err) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("credited for rental: %w", err)
	}
	return amount, nil
}

// Fare is the fare for a ride from start to end under rule, the rule the
// rental is pinned to. The screen shows it as the running fare while riding.
func (s *Service) Fare(rule feerule.Rule, start, end time.Time) int64 {
	return rule.Fare(end.Sub(start))
}

// FareResult is the confirmed fare of one ride.
type FareResult struct {
	Minutes  int
	FareKRW  int64
	ExtraKRW int64 // what is still owed after the prepayment
}

// ConfirmFare fixes the fare of a ride inside the caller's transaction, so the
// rental state and the amount change together. The ride runs from the unlock
// until the lock time the manufacturer reported, and the fare follows the fee
// rule version pinned to the rental when it was created (AD-F003), read here
// so no caller can pass another. Running it twice keeps the first amount.
func (s *Service) ConfirmFare(ctx context.Context, tx pgx.Tx, rentalID string, prepaidKRW int64, start, lockedAt time.Time) (FareResult, error) {
	pinned, err := store.New(tx).GetRentalFeeRuleVersion(ctx, rentalID)
	if err != nil {
		return FareResult{}, fmt.Errorf("pinned fee rule of %s: %w", rentalID, err)
	}
	rule, err := s.rules.GetIn(ctx, tx, pinned)
	if err != nil {
		return FareResult{}, err
	}
	ride := lockedAt.Sub(start)
	fare := rule.Bike.Fare(ride)
	extra := max(fare-prepaidKRW, 0)
	if _, err := ledger.New(tx).SetFare(ctx, ledger.SetFareParams{ID: rentalID, FareKrw: &fare, ExtraKrw: &extra}); err != nil {
		return FareResult{}, fmt.Errorf("set fare: %w", err)
	}
	return FareResult{Minutes: feerule.Minutes(ride), FareKRW: fare, ExtraKRW: extra}, nil
}

// Ping asks the PG whether it answers at all (연동 확인, F43).
func (s *Service) Ping(ctx context.Context) error { return s.pay.Ping(ctx) }

// Prepare asks the PG for payment-window values for one order.
func (s *Service) Prepare(ctx context.Context, orderID string, amountKRW int64) (Checkout, error) {
	c, err := s.pay.Prepare(ctx, orderID, amountKRW)
	if err != nil {
		return Checkout{}, fmt.Errorf("prepare payment: %w", err)
	}
	return Checkout{OrderID: c.OrderID, AmountKRW: c.AmountKRW, Token: c.Token}, nil
}

// Approve asks the PG to approve. Errors and unclear answers become Unknown.
func (s *Service) Approve(ctx context.Context, orderID, authToken string, amountKRW int64) Result {
	a, err := s.pay.Approve(ctx, orderID, authToken, amountKRW)
	if err != nil {
		s.log.Warn("payment approve unclear", "order", orderID, "err", err)
		return Result{Outcome: Unknown}
	}
	switch a.Status {
	case port.ApprovalApproved:
		if a.AmountKRW != amountKRW {
			s.log.Error("payment amount mismatch", "order", orderID, "want", amountKRW, "got", a.AmountKRW)
			return Result{Outcome: Mismatch}
		}
		return Result{Outcome: Approved, ApprovalNo: a.ApprovalNo}
	case port.ApprovalDeclined:
		return Result{Outcome: Declined}
	default:
		return Result{Outcome: Unknown}
	}
}

// Status asks the PG what happened to an order whose result was unclear.
func (s *Service) Status(ctx context.Context, orderID string, amountKRW int64) Result {
	info, err := s.pay.Get(ctx, orderID)
	if err != nil {
		s.log.Warn("payment status unclear", "order", orderID, "err", err)
		return Result{Outcome: Unknown}
	}
	switch info.State {
	case port.PaymentApproved:
		if info.AmountKRW != amountKRW {
			s.log.Error("payment amount mismatch", "order", orderID, "want", amountKRW, "got", info.AmountKRW)
			return Result{Outcome: Mismatch}
		}
		return Result{Outcome: Approved, ApprovalNo: info.ApprovalNo}
	case port.PaymentNone, port.PaymentCancelled:
		return Result{Outcome: Declined}
	default:
		return Result{Outcome: Unknown}
	}
}

// RecordPrepayment appends the approved prepayment to the ledger inside the
// caller's transaction, so the rental state and the ledger change together.
func (s *Service) RecordPrepayment(ctx context.Context, tx pgx.Tx, orderID string, amountKRW int64, approvalNo string, at time.Time) error {
	_, err := ledger.New(tx).AppendEntry(ctx, ledger.AppendEntryParams{
		RentalID:     orderID,
		Kind:         KindPrepayApproved,
		AmountKrw:    amountKRW,
		PgApprovalNo: &approvalNo,
		RecordedAt:   at,
	})
	if err != nil {
		return fmt.Errorf("append ledger: %w", err)
	}
	return nil
}
