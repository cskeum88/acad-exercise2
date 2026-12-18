package ops

// 운영자의 일 (8-4단계, F23~F28): 이용 이력, 고장 신고 처리와 이용 종료, 미수금과 결제 불일치, 이상 상황, 요금 규칙.
//
// Nothing here changes a rental, the ledger or a payment itself: the rental
// and billing modules do, by their own rules. The admin listener writes the
// audit log; what shows who a person is (Person) it records before showing.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"campusmobility/internal/domain/account"
	"campusmobility/internal/domain/billing"
	"campusmobility/internal/domain/rental"
	"campusmobility/internal/shared/feerule"
	"campusmobility/internal/shared/store"
)

// How many finished records the desk shows; open ones are all shown.
const (
	ResolvedFaults     = 50
	ResolvedMismatches = 20
	ResolvedAlerts     = 50
	UnpaidRentals      = 100
	FeeRuleHistory     = 20
)

// Modules are the modules the desk asks.
type Modules struct {
	Rentals  *rental.Service
	Billing  *billing.Service
	Accounts *account.Service
	// FeeRules watches the fee rule file; nil when none is configured.
	FeeRules *feerule.Watcher
}

// Connect gives the desk its modules. It is called once, before the admin
// listener serves.
func (s *Service) Connect(m Modules) *Service {
	s.m = m
	return s
}

// refusal turns a refusal of another module into one of this module's, so the
// admin listener handles one kind. Other errors stay as they are.
func refusal(err error) error {
	if e, ok := rental.AsError(err); ok {
		return &Error{Code: e.Code, Message: e.Message}
	}
	switch {
	case errors.Is(err, account.ErrPersonNotFound):
		return ErrPersonNotFound
	case errors.Is(err, billing.ErrMismatchNotFound):
		return ErrMismatchNotFound
	}
	return err
}

// Attention counts what waits for an operator.
type Attention struct {
	OpenFaults          int
	OpenAlerts          int
	UncheckedMismatches int // open, and nobody has noted anything about them
	UnpaidRentals       int
	FeeRuleProblem      bool
}

// Attention returns the counts the menu shows.
func (s *Service) Attention(ctx context.Context) (Attention, error) {
	n, err := s.q.CountAttention(ctx)
	if err != nil {
		return Attention{}, fmt.Errorf("count what needs attention: %w", err)
	}
	unpaid, err := s.q.UnpaidTotal(ctx)
	if err != nil {
		return Attention{}, fmt.Errorf("unpaid total: %w", err)
	}
	open, err := s.m.Billing.OpenMismatches(ctx)
	if err != nil {
		return Attention{}, err
	}
	a := Attention{
		OpenFaults: int(n.OpenFaults), OpenAlerts: int(n.OpenAlerts), UnpaidRentals: int(unpaid.Rentals),
		FeeRuleProblem: s.m.FeeRules.Problem() != "",
	}
	for _, m := range open {
		if m.CheckedAt == nil {
			a.UncheckedMismatches++
		}
	}
	return a, nil
}

// PersonID returns the person id of a 학번·교번, or ErrPersonNotFound.
func (s *Service) PersonID(ctx context.Context, loginID string) (string, error) {
	id, err := s.m.Accounts.PersonID(ctx, loginID)
	return id, refusal(err)
}

// Person returns who a person id is: personal data. The caller records the
// view in the audit log before it calls this. erased: only the kind is left.
func (s *Service) Person(ctx context.Context, personID string) (u account.User, erased bool, err error) {
	u, erased, err = s.m.Accounts.Person(ctx, personID)
	return u, erased, refusal(err)
}

// SearchRentals returns a page of everybody's rentals, the newest first.
func (s *Service) SearchRentals(ctx context.Context, f rental.Filter) (rentals []rental.Rental, next string, err error) {
	rentals, next, err = s.m.Rentals.Search(ctx, f)
	return rentals, next, refusal(err)
}

// RentalDetail is a rental with its ledger.
type RentalDetail struct {
	Rental rental.Rental
	Ledger []billing.Entry
}

// Rental returns one rental and its ledger.
func (s *Service) Rental(ctx context.Context, id string) (RentalDetail, error) {
	r, err := s.m.Rentals.Find(ctx, id)
	if err != nil {
		return RentalDetail{}, refusal(err)
	}
	return s.detail(ctx, r)
}

func (s *Service) detail(ctx context.Context, r rental.Rental) (RentalDetail, error) {
	entries, err := s.m.Billing.Entries(ctx, r.ID)
	if err != nil {
		return RentalDetail{}, err
	}
	return RentalDetail{Rental: r, Ledger: entries}, nil
}

// EndRide ends a ride whose bike cannot be locked (F28). The fare runs until
// the fault report faultID was made, or until now when it is nil. The reason
// becomes the bike's suspension reason.
func (s *Service) EndRide(ctx context.Context, adminID, rentalID, reason string, faultID *int64) (RentalDetail, error) {
	reason, err := checkReason(reason)
	if err != nil {
		return RentalDetail{}, err
	}
	r, err := s.m.Rentals.EndRide(ctx, adminID, rentalID, reason, faultID)
	if err != nil {
		return RentalDetail{}, refusal(err)
	}
	return s.detail(ctx, r)
}

// RetryRefund starts the attempts of a stuck card cancel again (F24).
func (s *Service) RetryRefund(ctx context.Context, rentalID string) (RentalDetail, error) {
	r, err := s.m.Rentals.RetryRefund(ctx, rentalID)
	if err != nil {
		return RentalDetail{}, refusal(err)
	}
	return s.detail(ctx, r)
}

// Faults returns every undecided fault report and the ones decided last.
func (s *Service) Faults(ctx context.Context) (open, resolved []rental.Fault, err error) {
	if open, err = s.m.Rentals.OpenFaults(ctx); err != nil {
		return nil, nil, err
	}
	if resolved, err = s.m.Rentals.ResolvedFaults(ctx, ResolvedFaults); err != nil {
		return nil, nil, err
	}
	return open, resolved, nil
}

// ResolveFault closes a fault report; refund accepts it and cancels the
// payment of its rental (F28).
func (s *Service) ResolveFault(ctx context.Context, adminID string, id int64, refund bool, note string) (rental.Fault, error) {
	note, err := checkReason(note)
	if err != nil {
		return rental.Fault{}, err
	}
	f, err := s.m.Rentals.ResolveFault(ctx, adminID, id, refund, note)
	return f, refusal(err)
}

// Unpaid returns the extra fares riders still owe (F24).
func (s *Service) Unpaid(ctx context.Context) (rental.Unpaid, error) {
	return s.m.Rentals.Unpaid(ctx, UnpaidRentals)
}

// Mismatches returns every open payment mismatch and the ones that resolved
// last (F24).
func (s *Service) Mismatches(ctx context.Context) (open, resolved []billing.PaymentMismatch, err error) {
	if open, err = s.m.Billing.OpenMismatches(ctx); err != nil {
		return nil, nil, err
	}
	if resolved, err = s.m.Billing.ResolvedMismatches(ctx, ResolvedMismatches); err != nil {
		return nil, nil, err
	}
	return open, resolved, nil
}

// CheckMismatch notes what an operator found out about a mismatch.
func (s *Service) CheckMismatch(ctx context.Context, adminID string, id int64, note string) (billing.PaymentMismatch, error) {
	note, err := checkReason(note)
	if err != nil {
		return billing.PaymentMismatch{}, err
	}
	m, err := s.m.Billing.CheckMismatch(ctx, adminID, id, note, s.clock.Now())
	return m, refusal(err)
}

// Alert is an abnormal situation the rental module recorded (F27).
type Alert struct {
	ID         int64
	Kind       rental.AlertKind
	RentalID   string // empty: not about a rental
	BikeID     string // empty: not about a bike
	Detail     string
	DetectedAt time.Time
	ResolvedAt *time.Time // nil: still so
}

// Alerts returns every situation that holds now, the oldest first, and the
// ones that ended last.
func (s *Service) Alerts(ctx context.Context) (open, resolved []Alert, err error) {
	rows, err := s.q.ListOpenAlerts(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("open alerts: %w", err)
	}
	ended, err := s.q.ListResolvedAlerts(ctx, ResolvedAlerts)
	if err != nil {
		return nil, nil, fmt.Errorf("resolved alerts: %w", err)
	}
	return alertsOf(rows), alertsOf(ended), nil
}

func alertsOf(rows []store.Alert) []Alert {
	out := make([]Alert, 0, len(rows))
	for _, row := range rows {
		a := Alert{ID: row.ID, Kind: rental.AlertKind(row.Kind), Detail: row.Detail, DetectedAt: row.DetectedAt, ResolvedAt: row.ResolvedAt}
		if row.RentalID != nil {
			a.RentalID = *row.RentalID
		}
		if row.BikeID != nil {
			a.BikeID = *row.BikeID
		}
		out = append(out, a)
	}
	return out
}

// FeeRules is the fee rule in use, its history and the file's problems (F25).
type FeeRules struct {
	Current  feerule.Version
	Problem  string // what is wrong with the file now; empty: the file is in use
	Versions []feerule.Version
	Errors   []feerule.FileError
}

// FeeRules returns the fee rule view.
func (s *Service) FeeRules(ctx context.Context) (FeeRules, error) {
	versions, err := s.book.Versions(ctx, FeeRuleHistory)
	if err != nil {
		return FeeRules{}, err
	}
	if len(versions) == 0 { // version 1 comes with the database (0007_fee_rules.sql)
		return FeeRules{}, errors.New("no fee rule version")
	}
	problems, err := s.book.FileErrors(ctx, FeeRuleHistory)
	if err != nil {
		return FeeRules{}, err
	}
	return FeeRules{Current: versions[0], Problem: strings.TrimSpace(s.m.FeeRules.Problem()), Versions: versions, Errors: problems}, nil
}
