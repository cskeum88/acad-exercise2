// Package rental is 대여: the rental state machine (architecture.md 6.5).
//
// Walking Skeleton used 4 of the 10 states (payment_pending → reserved →
// unlocking → in_use). The screen-flow extension (12-10) adds the return:
// in_use → returning → settled, or due when more is owed. Step 2 (예약 규칙)
// adds cancelled: cancel by the user (F08), payment timeout and hold expiry
// (F30), with everything paid given back as credit. Step 8 completes the ten
// with refunding and refunded (refund.go), and refuses a new reservation
// while an extra fare is unpaid (F36). It also pauses new reservations while
// the manufacturer or the PG does not answer (outage.go, F43) and records
// abnormal situations for the operator (alerts.go, F39).
//
// Rules kept here:
//   - The DB partial unique indexes decide "one per bike, one per person" (AD-I001).
//   - Reservations only in operating hours (Hours); the re-reservation limit is
//     the account module's answer (대여 → 계정).
//   - A rental is pinned to the fee rule version current when it is created
//     (AD-F003, step 3). Its prepayment (the base fare), the hold after
//     payment, the running fare and the confirmed fare all follow that
//     version, whatever the fee rule file says later.
//   - Credit pays first; the card pays the rest (billing.UseCredit). With no
//     card part the rental starts reserved, without the PG.
//   - Approval is requested only within the 3-minute payment window.
//   - A reservation is held until reserved_until: unlockable before it,
//     expired from it on. Unlock, cancel and expiry are conditional updates,
//     so when they race on one rental exactly one wins.
//   - State and ledger change in one transaction; billing writes the ledger (AD-I002, R4).
//   - Notifications are trusted only after re-querying the port (AD-S001).
//   - Waiting items are re-checked by the periodic job when no notification comes.
package rental

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"campusmobility/internal/domain/account"
	"campusmobility/internal/domain/billing"
	"campusmobility/internal/domain/discovery"
	"campusmobility/internal/port"
	"campusmobility/internal/shared/feerule"
	"campusmobility/internal/shared/store"
)

// State of a rental, all 10 of architecture.md 6.5.
type State string

const (
	PaymentPending State = "payment_pending" // 결제 확인 중
	Reserved       State = "reserved"        // 예약됨
	Unlocking      State = "unlocking"       // 해제 요청 중
	InUse          State = "in_use"          // 이용 중
	Returning      State = "returning"       // 반납 처리 중
	Due            State = "due"             // 미수금
	Settled        State = "settled"         // 정산 완료
	Cancelled      State = "cancelled"       // 취소·만료
	Refunding      State = "refunding"       // 결제 취소 중
	Refunded       State = "refunded"        // 결제 취소됨
)

// EndReason says why a rental was cancelled or expired.
type EndReason string

const (
	EndCancelledByUser EndReason = "cancelled_by_user" // 이용자 취소 (F08)
	EndPaymentTimeout  EndReason = "payment_timeout"   // 3분 안에 결제하지 못함
	EndHoldExpired     EndReason = "hold_expired"      // 예약 5분 지남 (F30)
)

// Config holds the time values (architecture.md 8장). The prepayment and the
// hold after payment are not here: they come from the fee rule version each
// rental is pinned to (요금 규칙 파일, step 3).
type Config struct {
	PaymentWindow   time.Duration // 3분
	FirstCheckAfter time.Duration // 통보가 없으면 3초 뒤 조회
	RecheckEvery    time.Duration // 이후 1분마다
	ApprovalWait    time.Duration // 승인 결과를 모르면 마감 뒤 1분까지 더 기다린다
	UnlockWait      time.Duration // 해제를 요청하고 1분 뒤에도 잠겨 있으면 풀리지 않은 것이다
	RefundRetries   int           // 결제 취소 다시 시도 10번 (RecheckEvery마다)
	DeviceTimeout   time.Duration // 제조사 호출 하나의 시간 제한 (PG는 billing.Limits)
	CheckWorkers    int           // 기다리는 건을 한꺼번에 몇 개까지 확인하나 (외부가 느려도 서로 기다리지 않게)
	OutageAfter     int           // 연동 확인이 이만큼 연속 실패하면 새 예약을 막는다 (2번)
	PingTimeout     time.Duration // 연동 확인 하나의 시간 제한
	UnlockAlert     time.Duration // 해제 결과를 이만큼 모르면 이상 상황으로 남긴다 (UnlockWait 뒤 조회할 시간을 더한 값)
	LongRide        time.Duration // 최대 요금에 이르지 않아도 이만큼 반납하지 않으면 이상 상황으로 남긴다
	Hours           Hours         // 예약 가능 시간: 공휴일을 뺀 평일 08~22시 (한국 시각)
}

// DefaultConfig returns the values decided in Stage 4.
func DefaultConfig() Config {
	return Config{
		PaymentWindow:   3 * time.Minute,
		FirstCheckAfter: 3 * time.Second,
		RecheckEvery:    time.Minute,
		ApprovalWait:    time.Minute,
		UnlockWait:      time.Minute,
		RefundRetries:   10,
		DeviceTimeout:   5 * time.Second,
		CheckWorkers:    20,
		OutageAfter:     2,
		PingTimeout:     10 * time.Second,
		UnlockAlert:     time.Minute + 10*time.Second,
		LongRide:        12 * time.Hour,
		Hours:           DefaultHours(),
	}
}

// Rental is the view of one rental returned to callers.
type Rental struct {
	ID              string
	UserID          string
	BikeID          string
	State           State
	CreatedAt       time.Time
	PrepayKRW       int64 // = CreditUsedKRW + CardKRW
	CreditUsedKRW   int64 // prepaid with credit
	CardKRW         int64 // prepaid by card; 0: no payment window
	PaymentDeadline time.Time
	ApprovalAsked   *time.Time
	ReservedAt      *time.Time // nil: never reserved, so nothing was given back for the card
	ReservedUntil   *time.Time
	UnlockAskedAt   *time.Time
	StartedAt       *time.Time
	LockedAt        *time.Time
	RideMinutes     *int
	FareKRW         *int64
	ExtraKRW        *int64
	CurrentFareKRW  *int64 // while riding: the fare if locked now
	EndedAt         *time.Time
	EndReason       EndReason // set when cancelled
	CreditedKRW     *int64    // cancelled, refunding, refunded: what was given back as credit
	Checkout        *billing.Checkout
	FeeRule         feerule.Version // the fee rule pinned when the rental was created (AD-F003)
	// Extra fare (step 3, extra.go)
	ExtraApprovalAsked *time.Time        // due: an extra fare approval was asked and its result is awaited
	ExtraPaidAt        *time.Time        // settled: when the extra fare was paid by card
	ExtraCheckout      *billing.Checkout // due: the payment window of the extra fare
	// Refund (step 8, refund.go). What is cancelled at the PG are the card
	// payments in the ledger: CardKRW, and after a ride the extra fare.
	RefundReason   RefundReason // refunding, refunded
	RefundAskedAt  *time.Time   // when the refund was started
	RefundedAt     *time.Time   // refunded: when the PG confirmed the cancel
	RefundFailedAt *time.Time   // refunding: the retries are used up, an operator must look
	RefundAttempts int          // how often the PG was asked to cancel
	// The operator ended the ride (step 8-4, operator.go): LockedAt is then
	// when the fare stopped, not when the rider locked the bike.
	OperatorEndedAt *time.Time
	// Fault reports of this rental, oldest first (step 8, faults.go)
	Faults []FaultReport

	unlockAccepted *time.Time // nil: the manufacturer did not confirm that it took the unlock request
}

// Deps are the collaborators of the rental module.
type Deps struct {
	Pool      *pgxpool.Pool
	Billing   *billing.Service
	Discovery *discovery.Service
	Accounts  *account.Service // 예약 가능 여부 (재예약 제한)
	Device    port.Device
	Clock     port.Clock
	Log       *slog.Logger
	NewID     func() string // nil: random
}

// Service is the rental module.
type Service struct {
	Deps
	cfg   Config
	q     *store.Queries
	links []*link // the outside systems a new rental needs (outage.go)
}

// New creates the rental module.
func New(d Deps, cfg Config) *Service {
	if d.NewID == nil {
		d.NewID = randomID
	}
	d.Device = limitedDevice{d.Device, cfg.DeviceTimeout}
	return &Service{Deps: d, cfg: cfg, q: store.New(d.Pool), links: []*link{
		{name: "manufacturer", kind: AlertVendorDown, ping: d.Device.Ping},
		{name: "PG", kind: AlertPGDown, ping: d.Billing.Ping},
	}}
}

// Reserve creates a rental for the bike. Reservations are taken only in
// operating hours, while the manufacturer and the PG answer, and not within
// the re-reservation limit. In one
// transaction the rental is inserted and billing pays the prepayment with
// credit first; a rental that cannot be inserted (bike taken, already
// renting) uses no credit. With nothing left for the card the rental starts
// reserved; otherwise it waits in payment_pending for the card part only.
func (s *Service) Reserve(ctx context.Context, userID, bikeID string) (Rental, error) {
	now := s.Clock.Now()
	if !s.cfg.Hours.Allows(now) {
		return Rental{}, ErrOutsideHours
	}
	if s.ReservationsPaused() {
		return Rental{}, ErrReservationsPaused
	}
	bike, err := s.q.GetBike(ctx, bikeID)
	if store.IsNotFound(err) {
		return Rental{}, ErrBikeNotFound
	}
	if err != nil {
		return Rental{}, fmt.Errorf("get bike: %w", err)
	}
	if bike.Suspended {
		return Rental{}, ErrBikeUnavailable
	}
	limit, err := s.Accounts.ReservationLimit(ctx, userID, bikeID, now)
	if err != nil {
		return Rental{}, err
	}
	if limit.ConsentNeeded {
		return Rental{}, ErrConsentRequired
	}
	if limit.UnpaidFare {
		return Rental{}, ErrUnpaidFare
	}
	if !limit.Allowed {
		return Rental{}, cooldown(limit.RetryAt)
	}
	// The rental is pinned to the rule applied now; the prepayment is its base fare.
	rule, err := s.Billing.CurrentRule(ctx)
	if err != nil {
		return Rental{}, err
	}
	prepay := rule.Bike.BaseKRW

	id := s.NewID()
	var split billing.PrepaySplit
	err = store.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		q := store.New(tx)
		err := q.InsertRental(ctx, store.InsertRentalParams{
			ID:              id,
			UserID:          userID,
			BikeID:          bikeID,
			PrepayKrw:       prepay,
			FeeRuleVersion:  rule.Number,
			CreatedAt:       now,
			PaymentDeadline: now.Add(s.cfg.PaymentWindow),
		})
		switch c, _ := store.UniqueViolation(err); c {
		case "rentals_one_unsettled_per_user": // also returning, and a fare that became due just now
			return ErrAlreadyRenting
		case "rentals_one_active_per_bike":
			return ErrBikeTaken
		}
		if err != nil {
			return fmt.Errorf("insert rental: %w", err)
		}
		if split, err = s.Billing.UseCredit(ctx, tx, userID, id, prepay, now); err != nil {
			return err
		}
		if split.CardKRW > 0 {
			return nil
		}
		// 적립금으로 전액: 결제창 없이 바로 예약됨 (architecture.md 6.5)
		until := now.Add(rule.Bike.Hold)
		n, err := q.MarkReserved(ctx, store.MarkReservedParams{ID: id, Now: &now, ReservedUntil: &until})
		if err != nil {
			return fmt.Errorf("mark reserved: %w", err)
		}
		if n != 1 {
			return fmt.Errorf("mark reserved: rental %s not in payment_pending", id)
		}
		return nil
	})
	if err != nil {
		return Rental{}, err
	}
	s.refreshList(ctx)

	r, err := s.load(ctx, id)
	if err != nil {
		return Rental{}, err
	}
	if split.CardKRW == 0 {
		return r, nil
	}
	checkout, err := s.Billing.Prepare(ctx, id, split.CardKRW)
	if err != nil {
		// The rental stays payment_pending and expires after 3 minutes; the
		// credit it used is given back then.
		s.Log.Warn("prepare payment failed", "rental", id, "err", err)
		return Rental{}, ErrPaymentUnavailable
	}
	r.Checkout = &checkout
	return r, nil
}

// ConfirmPayment receives the card authentication result and asks for approval.
func (s *Service) ConfirmPayment(ctx context.Context, userID, rentalID, authToken string) (Rental, error) {
	r, err := s.owned(ctx, userID, rentalID)
	if err != nil {
		return Rental{}, err
	}
	switch r.State {
	case PaymentPending:
	case Reserved, Unlocking, InUse:
		return r, nil // already approved: answer the same way again
	default:
		return Rental{}, ErrInvalidState
	}

	now := s.Clock.Now()
	if now.After(r.PaymentDeadline) {
		return Rental{}, ErrPaymentDeadline
	}
	next := now.Add(s.cfg.FirstCheckAfter)
	n, err := s.q.MarkApprovalRequested(ctx, store.MarkApprovalRequestedParams{ID: r.ID, Now: &now, NextCheckAt: &next})
	if err != nil {
		return Rental{}, fmt.Errorf("mark approval requested: %w", err)
	}
	if n == 0 {
		// Cancelled, expired or approved in the meantime.
		r, err := s.load(ctx, r.ID)
		if err != nil {
			return Rental{}, err
		}
		switch r.State {
		case Reserved, Unlocking, InUse:
			return r, nil
		case PaymentPending:
			return Rental{}, ErrPaymentDeadline
		default:
			return Rental{}, ErrInvalidState
		}
	}

	// Only the card part goes to the PG; the credit part is already paid.
	res := s.Billing.Approve(ctx, r.ID, authToken, r.CardKRW)
	switch res.Outcome {
	case billing.Approved:
		if err := s.finalizeApproved(ctx, r, res.ApprovalNo); err != nil {
			return Rental{}, err
		}
	case billing.Declined:
		// The PG answered: no approval is pending any more, so the user may
		// pay again or cancel. The job expires it after the deadline.
		next := r.PaymentDeadline.Add(time.Second)
		if _, err := s.q.ClearApprovalRequest(ctx, store.ClearApprovalRequestParams{
			ID: r.ID, AskedAt: &now, NextCheckAt: &next, Now: now,
		}); err != nil {
			s.Log.Error("clear approval request", "rental", r.ID, "err", err)
		}
		return Rental{}, ErrPaymentDeclined
	case billing.Mismatch:
		// Never treat as paid. Operators see it in step 8; the job re-checks.
		s.Log.Error("approval amount mismatch", "rental", r.ID)
	case billing.Unknown:
		// The periodic job asks the PG after FirstCheckAfter.
	}
	return s.load(ctx, r.ID)
}

// RequestUnlock is the QR scan. The result arrives as a manufacturer notification.
// The reservation must still be held: before reserved_until it is accepted,
// from reserved_until on it is expired here (the credit is given back) and
// refused with RESERVATION_EXPIRED.
func (s *Service) RequestUnlock(ctx context.Context, userID, rentalID, qrBikeID string) (Rental, error) {
	r, err := s.owned(ctx, userID, rentalID)
	if err != nil {
		return Rental{}, err
	}
	if r, done, err := s.unlockAnswer(r); done {
		return r, err
	}
	now := s.Clock.Now()
	if !now.Before(*r.ReservedUntil) {
		if _, err := s.expireHold(ctx, r.ID, now); err != nil {
			return Rental{}, err
		}
		return Rental{}, ErrReservationExpired
	}
	if qrBikeID != r.BikeID {
		return Rental{}, ErrWrongBike
	}

	next := now.Add(s.cfg.FirstCheckAfter)
	n, err := s.q.MarkUnlocking(ctx, store.MarkUnlockingParams{ID: r.ID, Now: &now, NextCheckAt: &next})
	if err != nil {
		return Rental{}, fmt.Errorf("mark unlocking: %w", err)
	}
	if n == 0 {
		// Lost to a cancel, an expiry or another unlock of the same rental.
		r, err := s.load(ctx, r.ID)
		if err != nil {
			return Rental{}, err
		}
		if r, done, err := s.unlockAnswer(r); done {
			return r, err
		}
		return Rental{}, ErrInvalidState
	}
	if err := s.Device.Unlock(ctx, r.BikeID, r.ID); err != nil {
		// The periodic job queries the bike after FirstCheckAfter. If it stays
		// locked the bike is not to blame: it is not suspended (refund.go).
		s.Log.Warn("unlock request failed", "rental", r.ID, "err", err)
	} else {
		s.unlockAccepted(ctx, r.ID, now)
	}
	return s.load(ctx, r.ID)
}

// unlockAccepted records that the manufacturer took the unlock request made
// at askedAt. It only decides whether a bike that stays locked is suspended,
// so failing to record it does not fail the request.
func (s *Service) unlockAccepted(ctx context.Context, id string, askedAt time.Time) {
	now := s.Clock.Now()
	if _, err := s.q.MarkUnlockAccepted(ctx, store.MarkUnlockAcceptedParams{ID: id, AskedAt: &askedAt, Now: &now}); err != nil {
		s.Log.Error("record the accepted unlock request", "rental", id, "err", err)
	}
}

// unlockAnswer answers an unlock request for a rental that is not (or no
// longer) reserved. done is false for a reserved rental, which goes on.
func (s *Service) unlockAnswer(r Rental) (Rental, bool, error) {
	switch r.State {
	case Reserved:
		if r.ReservedUntil == nil {
			return Rental{}, true, ErrInvalidState
		}
		return r, false, nil
	case Unlocking, InUse:
		return r, true, nil // already unlocking: answer the same way again
	case Cancelled:
		if r.EndReason == EndHoldExpired {
			return Rental{}, true, ErrReservationExpired
		}
	}
	return Rental{}, true, ErrInvalidState
}

// Cancel is the user's cancel before the ride (F08). A rental waiting for
// payment with no approval pending, or a reserved one, ends as cancelled and
// everything paid for it (card and credit) is given back as credit, in the
// same transaction. Cancelling a cancelled rental returns it as it is, so the
// credit is given once. A reserved rental whose hold is already over ends as
// expired instead (the same credit). While an approval is pending the answer
// is PAYMENT_IN_PROGRESS; after the unlock request it is INVALID_STATE.
func (s *Service) Cancel(ctx context.Context, userID, rentalID string) (Rental, error) {
	r, err := s.owned(ctx, userID, rentalID)
	if err != nil {
		return Rental{}, err
	}
	// A conditional update that loses a race is judged again on the new state.
	for range 3 {
		now := s.Clock.Now()
		switch r.State {
		case Cancelled:
			return r, nil
		case PaymentPending:
			if r.ApprovalAsked != nil {
				return Rental{}, ErrPaymentInProgress
			}
			_, err = s.end(ctx, r.ID, now, func(q *store.Queries) (int64, error) {
				return q.CancelUnpaid(ctx, store.CancelUnpaidParams{ID: r.ID, Now: now})
			})
		case Reserved:
			if r.ReservedUntil != nil && !now.Before(*r.ReservedUntil) {
				_, err = s.expireHold(ctx, r.ID, now) // the hold is over: it ends as expired
			} else {
				_, err = s.end(ctx, r.ID, now, func(q *store.Queries) (int64, error) {
					return q.CancelReserved(ctx, store.CancelReservedParams{ID: r.ID, Now: now})
				})
			}
		default:
			return Rental{}, ErrInvalidState
		}
		if err != nil {
			return Rental{}, err
		}
		if r, err = s.load(ctx, r.ID); err != nil {
			return Rental{}, err
		}
	}
	if r.State == Cancelled {
		return r, nil
	}
	return Rental{}, ErrInvalidState
}

// HandleVendorNotice is called by the notification boundary after the
// signature is verified. Only the IDs are trusted; the state is re-queried.
// A lock notice may come without a request ID; then the bike's ride is used.
func (s *Service) HandleVendorNotice(ctx context.Context, bikeID, requestID string) error {
	var row store.Rental
	var err error
	if requestID == "" {
		row, err = s.q.GetRidingRentalByBike(ctx, bikeID)
	} else {
		row, err = s.q.GetRental(ctx, requestID)
	}
	if store.IsNotFound(err) {
		s.Log.Warn("vendor notice for unknown rental", "rental", requestID, "bike", bikeID)
		return nil
	}
	if err != nil {
		return fmt.Errorf("get rental: %w", err)
	}
	if row.BikeID != bikeID {
		s.Log.Warn("vendor notice bike mismatch", "rental", requestID, "bike", bikeID)
		return nil
	}
	r, err := s.fromRow(ctx, row)
	if err != nil {
		return err
	}
	switch r.State {
	case Unlocking:
		return s.checkUnlock(ctx, r)
	case InUse:
		return s.checkRide(ctx, r)
	case Returning:
		return s.finishReturn(ctx, r)
	}
	return nil
}

// Current returns the user's rental in progress, or false if none.
// Returning and due rentals count as in progress so the screen can show them.
func (s *Service) Current(ctx context.Context, userID string) (Rental, bool, error) {
	row, err := s.q.GetCurrentRentalByUser(ctx, userID)
	if store.IsNotFound(err) {
		return Rental{}, false, nil
	}
	if err != nil {
		return Rental{}, false, fmt.Errorf("get current rental: %w", err)
	}
	r, err := s.complete(ctx, row)
	if err != nil {
		return Rental{}, false, err
	}
	return s.withExtras(ctx, s.withRunningFare(r)), true, nil
}

// Get returns one of the user's rentals, for the receipt after the return.
func (s *Service) Get(ctx context.Context, userID, rentalID string) (Rental, error) {
	r, err := s.owned(ctx, userID, rentalID)
	if err != nil {
		return Rental{}, err
	}
	return s.withExtras(ctx, s.withRunningFare(r)), nil
}

// CheckDue re-checks rentals whose notification did not come in time.
// The periodic job calls it every second; each rental is checked at its next_check_at.
// The checks that ask nobody outside go first, and the others run CheckWorkers
// at a time, so a manufacturer or PG that answers slowly holds up few of them.
func (s *Service) CheckDue(ctx context.Context) error {
	now := s.Clock.Now()
	rows, err := s.q.ListDueChecks(ctx, &now)
	if err != nil {
		return fmt.Errorf("list due checks: %w", err)
	}
	var wg sync.WaitGroup
	defer wg.Wait()
	free := make(chan struct{}, max(1, s.cfg.CheckWorkers))
	var asking []store.Rental
	for _, row := range rows {
		if asksOutside(row) {
			asking = append(asking, row)
		} else {
			s.checkOne(ctx, row)
		}
	}
	for _, row := range asking {
		free <- struct{}{}
		wg.Go(func() {
			defer func() { <-free }()
			s.checkOne(ctx, row)
		})
	}
	return nil
}

// asksOutside reports whether checking the rental calls the manufacturer or the PG.
func asksOutside(row store.Rental) bool {
	switch State(row.State) {
	case PaymentPending:
		return row.ApprovalRequestedAt != nil
	case Reserved, Returning:
		return false
	}
	return true
}

// checkOne checks one rental whose check time has come.
func (s *Service) checkOne(ctx context.Context, row store.Rental) {
	r, err := s.fromRow(ctx, row)
	if err != nil {
		s.Log.Error("due check failed", "rental", row.ID, "err", err)
		return
	}
	switch r.State {
	case PaymentPending:
		err = s.checkPayment(ctx, r)
	case Reserved:
		err = s.checkHold(ctx, r)
	case Unlocking:
		err = s.checkUnlock(ctx, r)
	case InUse:
		err = s.checkRide(ctx, r)
	case Returning:
		err = s.finishReturn(ctx, r)
	case Due:
		err = s.checkExtraPayment(ctx, r)
	case Cancelled:
		err = s.checkLateApproval(ctx, r)
	case Refunding:
		err = s.checkRefund(ctx, r)
	default:
		s.clearCheck(ctx, r.ID)
	}
	if err != nil {
		s.Log.Error("due check failed", "rental", r.ID, "err", err)
	}
}

// RentalForTest exposes load for tests in other packages.
func (s *Service) RentalForTest(ctx context.Context, id string) (Rental, error) {
	return s.load(ctx, id)
}

// checkPayment asks the PG about an approval whose answer did not come, and
// expires a reservation nobody paid for within the payment window. An
// approval whose result stays unknown keeps the bike for ApprovalWait past
// the deadline at most; then the rental expires too and the PG is asked on,
// so a payment that was approved is cancelled (checkLateApproval).
func (s *Service) checkPayment(ctx context.Context, r Rental) error {
	var askOn *time.Time
	if r.ApprovalAsked != nil {
		res := s.Billing.Status(ctx, r.ID, r.CardKRW)
		switch res.Outcome {
		case billing.Approved:
			return s.finalizeApproved(ctx, r, res.ApprovalNo)
		case billing.Declined:
			// Not paid: the user may try again until the deadline.
		default: // unclear
			now, limit := s.Clock.Now(), s.approvalLimit(r)
			next := now.Add(s.cfg.RecheckEvery)
			if now.Before(limit) {
				if next.After(limit) {
					next = limit
				}
				return s.checkAgainAt(ctx, r, next)
			}
			askOn = &next
		}
	}
	now := s.Clock.Now()
	if !now.After(r.PaymentDeadline) {
		next := r.PaymentDeadline.Add(time.Second)
		return s.checkAgainAt(ctx, r, next)
	}
	// Not paid in time: the credit used for it is given back. An approval
	// asked after this check (approval_requested_at changed) stops the expiry.
	_, err := s.end(ctx, r.ID, now, func(q *store.Queries) (int64, error) {
		return q.ExpireUnpaid(ctx, store.ExpireUnpaidParams{ID: r.ID, Now: now, SeenApprovalRequestedAt: r.ApprovalAsked, NextCheckAt: askOn})
	})
	return err
}

// checkHold expires a reservation whose hold is over (F30). Woken before
// that, e.g. after a restart, it looks again when the hold ends.
func (s *Service) checkHold(ctx context.Context, r Rental) error {
	if r.ReservedUntil == nil {
		s.clearCheck(ctx, r.ID)
		return nil
	}
	now := s.Clock.Now()
	if now.Before(*r.ReservedUntil) {
		return s.checkAgainAt(ctx, r, *r.ReservedUntil)
	}
	_, err := s.expireHold(ctx, r.ID, now)
	return err
}

// expireHold ends a reservation whose hold is over and gives back what was
// paid. It reports whether this call expired it.
func (s *Service) expireHold(ctx context.Context, id string, now time.Time) (bool, error) {
	return s.end(ctx, id, now, func(q *store.Queries) (int64, error) {
		return q.ExpireHold(ctx, store.ExpireHoldParams{ID: id, Now: now})
	})
}

// end moves a rental to cancelled with a conditional update and gives back as
// credit what was paid for it, in one transaction (AD-I002). Of several calls
// racing on one rental, only the one whose update changes the row credits.
// It reports whether this call ended the rental.
func (s *Service) end(ctx context.Context, id string, now time.Time, update func(*store.Queries) (int64, error)) (bool, error) {
	ended := false
	err := store.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		n, err := update(store.New(tx))
		if err != nil {
			return fmt.Errorf("end rental: %w", err)
		}
		if n == 0 {
			return nil
		}
		ended = true
		_, err = s.Billing.CreditBack(ctx, tx, id, now)
		return err
	})
	if err != nil {
		return false, err
	}
	if ended {
		s.refreshList(ctx)
	}
	return ended, nil
}

// checkAgainAt sets the next check, unless the rental left the state it was
// checked in; the new state has set its own check time then.
func (s *Service) checkAgainAt(ctx context.Context, r Rental, at time.Time) error {
	err := s.q.SetNextCheckInState(ctx, store.SetNextCheckInStateParams{ID: r.ID, State: string(r.State), NextCheckAt: &at})
	if err != nil {
		return fmt.Errorf("set next check: %w", err)
	}
	return nil
}

// ResumeAfterRestart makes the periodic job look again at every rental in
// progress whose check time was lost, e.g. after a restart (3.6), and takes
// over an outage that was open.
func (s *Service) ResumeAfterRestart(ctx context.Context) error {
	var errs []error
	if err := s.resumeOutages(ctx); err != nil {
		errs = append(errs, fmt.Errorf("resume outages: %w", err))
	}
	now := s.Clock.Now()
	if _, err := s.q.RecheckInProgress(ctx, &now); err != nil {
		errs = append(errs, fmt.Errorf("recheck in progress: %w", err))
	}
	return errors.Join(errs...)
}

// checkUnlock asks the manufacturer whether the lock opened. A bike that is
// still locked UnlockWait after the request will not open: the payment is
// cancelled (refund.go). Without an answer it is asked again every minute.
func (s *Service) checkUnlock(ctx context.Context, r Rental) error {
	if r.State != Unlocking || r.UnlockAskedAt == nil {
		return nil
	}
	st, err := s.Device.GetStatus(ctx, r.BikeID)
	if err != nil {
		s.recheckLater(ctx, r.ID)
		return fmt.Errorf("get bike status: %w", err)
	}
	if st.Locked {
		if giveUp := r.UnlockAskedAt.Add(s.cfg.UnlockWait); s.Clock.Now().Before(giveUp) {
			return s.checkAgainAt(ctx, r, giveUp)
		}
		return s.unlockFailed(ctx, r)
	}
	now := s.Clock.Now()
	next := now.Add(s.cfg.RecheckEvery)
	if _, err := s.q.MarkInUse(ctx, store.MarkInUseParams{ID: r.ID, Now: &now, NextCheckAt: &next}); err != nil {
		return fmt.Errorf("mark in use: %w", err)
	}
	return nil
}

// checkRide asks the manufacturer whether the bike was locked. A locked bike
// starts the return; the lock time the manufacturer reports fixes the fare.
func (s *Service) checkRide(ctx context.Context, r Rental) error {
	st, err := s.Device.GetStatus(ctx, r.BikeID)
	if err != nil {
		s.recheckLater(ctx, r.ID)
		return fmt.Errorf("get bike status: %w", err)
	}
	if !st.Locked {
		s.recheckLater(ctx, r.ID)
		return nil
	}
	now := s.Clock.Now()
	lockedAt := now
	if st.LockedAt != nil && st.LockedAt.Before(now) {
		lockedAt = *st.LockedAt
	}
	if r.StartedAt != nil && lockedAt.Before(*r.StartedAt) {
		lockedAt = *r.StartedAt
	}
	next := now.Add(s.cfg.FirstCheckAfter)
	n, err := s.q.MarkReturning(ctx, store.MarkReturningParams{ID: r.ID, LockedAt: &lockedAt, NextCheckAt: &next, Now: now})
	if err != nil {
		return fmt.Errorf("mark returning: %w", err)
	}
	if n == 0 {
		return nil
	}
	s.refreshList(ctx)
	r, err = s.load(ctx, r.ID)
	if err != nil {
		return err
	}
	return s.finishReturn(ctx, r)
}

// finishReturn fixes the fare and moves returning → settled (nothing more to
// pay) or due (extra fare owed, recorded as a receivable) in one transaction.
// Paying the extra fare is PayExtraFare (extra.go).
func (s *Service) finishReturn(ctx context.Context, r Rental) error {
	if r.State != Returning || r.StartedAt == nil || r.LockedAt == nil {
		return nil
	}
	now := s.Clock.Now()
	return store.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		res, err := s.Billing.ConfirmFare(ctx, tx, r.ID, r.PrepayKRW, *r.StartedAt, *r.LockedAt)
		if err != nil {
			return err
		}
		next := Settled
		if res.ExtraKRW > 0 {
			next = Due
			if err := s.Billing.RecordReceivable(ctx, tx, r.ID, res.ExtraKRW, now); err != nil {
				return err
			}
		}
		minutes := int32(res.Minutes)
		_, err = store.New(tx).FinishReturn(ctx, store.FinishReturnParams{ID: r.ID, State: string(next), RideMinutes: &minutes, Now: now})
		if err != nil {
			return fmt.Errorf("finish return: %w", err)
		}
		return nil
	})
}

func (s *Service) withRunningFare(r Rental) Rental {
	if r.State == InUse && r.StartedAt != nil {
		fare := s.Billing.Fare(r.FeeRule.Bike, *r.StartedAt, s.Clock.Now())
		r.CurrentFareKRW = &fare
	}
	return r
}

// finalizeApproved moves payment_pending → reserved and records the card
// prepayment in one transaction. Running it twice records the ledger once.
// The hold runs from the approval for as long as the pinned fee rule says
// (5분 today); the job expires it at reserved_until. When the rental ended
// while the PG was answering, the payment is cancelled instead (refund.go).
func (s *Service) finalizeApproved(ctx context.Context, r Rental, approvalNo string) error {
	now := s.Clock.Now()
	until := now.Add(r.FeeRule.Bike.Hold)
	reserved := false
	err := store.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		n, err := store.New(tx).MarkReserved(ctx, store.MarkReservedParams{ID: r.ID, Now: &now, ReservedUntil: &until})
		if err != nil {
			return fmt.Errorf("mark reserved: %w", err)
		}
		if n == 0 {
			return nil // already finalized, or ended
		}
		reserved = true
		return s.Billing.RecordPrepayment(ctx, tx, r.ID, r.CardKRW, approvalNo, now)
	})
	if err != nil {
		return err
	}
	if !reserved {
		return s.refundLateApproval(ctx, r, approvalNo)
	}
	s.refreshList(ctx)
	return nil
}

func (s *Service) owned(ctx context.Context, userID, rentalID string) (Rental, error) {
	r, err := s.load(ctx, rentalID)
	if err != nil {
		return Rental{}, err
	}
	if r.UserID != userID {
		return Rental{}, ErrRentalNotFound // do not reveal other people's rentals
	}
	return r, nil
}

func (s *Service) load(ctx context.Context, id string) (Rental, error) {
	row, err := s.q.GetRental(ctx, id)
	if store.IsNotFound(err) {
		return Rental{}, ErrRentalNotFound
	}
	if err != nil {
		return Rental{}, fmt.Errorf("get rental: %w", err)
	}
	return s.complete(ctx, row)
}

// complete turns a row into a Rental with what other tables say about it:
// its fee rule, what was credited, when the extra fare was paid, its fault
// reports.
func (s *Service) complete(ctx context.Context, row store.Rental) (Rental, error) {
	r, err := s.fromRow(ctx, row)
	if err != nil {
		return Rental{}, err
	}
	if r.ReservedAt != nil { // never reserved: nothing to report
		if r.Faults, err = s.faults(ctx, r.ID); err != nil {
			return Rental{}, err
		}
	}
	if r.State == Cancelled || r.State == Refunding || r.State == Refunded {
		credited, err := s.Billing.Credited(ctx, r.ID)
		if err != nil {
			return Rental{}, err
		}
		r.CreditedKRW = &credited
	}
	// After a ride: settled, or refunded for an accepted fault report.
	if (r.State == Settled || r.State == Refunding || r.State == Refunded) && r.ExtraKRW != nil && *r.ExtraKRW > 0 {
		paid, ok, err := s.Billing.ExtraPaid(ctx, r.ID)
		if err != nil {
			return Rental{}, err
		}
		if ok {
			r.ExtraPaidAt = &paid.PaidAt
		}
	}
	return r, nil
}

func (s *Service) recheckLater(ctx context.Context, id string) {
	next := s.Clock.Now().Add(s.cfg.RecheckEvery)
	if err := s.q.SetNextCheck(ctx, store.SetNextCheckParams{ID: id, NextCheckAt: &next}); err != nil {
		s.Log.Error("set next check", "rental", id, "err", err)
	}
}

func (s *Service) clearCheck(ctx context.Context, id string) {
	if err := s.q.SetNextCheck(ctx, store.SetNextCheckParams{ID: id, NextCheckAt: nil}); err != nil {
		s.Log.Error("clear next check", "rental", id, "err", err)
	}
}

func (s *Service) refreshList(ctx context.Context) {
	if err := s.Discovery.Refresh(ctx); err != nil {
		s.Log.Warn("refresh bike list", "err", err)
	}
}

// fromRow converts a row and attaches the fee rule the rental is pinned to.
// Stored versions never change, so billing reads each one once.
func (s *Service) fromRow(ctx context.Context, row store.Rental) (Rental, error) {
	r := toRental(row)
	rule, err := s.Billing.Rule(ctx, row.FeeRuleVersion)
	if err != nil {
		return Rental{}, err
	}
	r.FeeRule = rule
	return r, nil
}

func toRental(row store.Rental) Rental {
	r := Rental{
		ID:              row.ID,
		UserID:          row.UserID,
		BikeID:          row.BikeID,
		State:           State(row.State),
		CreatedAt:       row.CreatedAt,
		PrepayKRW:       row.PrepayKrw,
		CreditUsedKRW:   row.CreditUsedKrw,
		CardKRW:         row.CardKrw,
		PaymentDeadline: row.PaymentDeadline,
		ApprovalAsked:   row.ApprovalRequestedAt,
		ReservedUntil:   row.ReservedUntil,
		StartedAt:       row.StartedAt,
		LockedAt:        row.LockedAt,
		FareKRW:         row.FareKrw,
		ExtraKRW:        row.ExtraKrw,
		EndedAt:         row.EndedAt,

		ExtraApprovalAsked: row.ExtraApprovalRequestedAt,

		RefundedAt:     row.RefundedAt,
		RefundFailedAt: row.RefundFailedAt,

		OperatorEndedAt: row.OperatorEndedAt,

		ReservedAt:     row.ReservedAt,
		UnlockAskedAt:  row.UnlockRequestedAt,
		unlockAccepted: row.UnlockAcceptedAt,
		RefundAskedAt:  row.RefundRequestedAt,
		RefundAttempts: int(row.RefundAttempts),
	}
	if row.RefundReason != nil {
		r.RefundReason = RefundReason(*row.RefundReason)
	}
	if row.EndReason != nil {
		r.EndReason = EndReason(*row.EndReason)
	}
	if row.RideMinutes != nil {
		m := int(*row.RideMinutes)
		r.RideMinutes = &m
	}
	return r
}

func randomID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = (b[6] & 0x0f) | 0x40 // UUID v4
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b)
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}
