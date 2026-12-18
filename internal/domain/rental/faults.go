package rental

// 고장 신고 (8-3단계, F15): the rider reports what is wrong with the bike of
// their own rental. A report never changes the rental: the operator decides
// what follows (operator.go, step 8-4). A lock that cannot be closed keeps the
// time it was reported: the operator ends that ride and the fare runs only
// until then (arch-story.md 타다가 고장).
//
// A brake or tire report takes the bike out of service at once, because the
// next rider could get hurt (decided 12-17). A reservation or a ride already
// on it goes on; the operator puts the bike back (관리자 화면 재개).

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"campusmobility/internal/shared/store"
)

// FaultKind says what is wrong with the bike.
type FaultKind string

const (
	FaultTire  FaultKind = "tire"  // 타이어
	FaultBrake FaultKind = "brake" // 브레이크
	FaultChain FaultKind = "chain" // 체인·페달
	FaultLock  FaultKind = "lock"  // 자물쇠가 잠기지 않음
	FaultOther FaultKind = "other" // 그 밖. 설명이 있어야 한다
)

// FaultReportWindow is how long after the ride (or its cancelled payment) a
// fault can still be reported.
const FaultReportWindow = 24 * time.Hour

// suspendedFault is the suspension reason operators see on a bike taken out
// of service by a report. Faults not listed leave the bike rentable until an
// operator decides.
var suspendedFault = map[FaultKind]string{
	FaultBrake: "브레이크 고장 신고 (자동 중지)",
	FaultTire:  "타이어 고장 신고 (자동 중지)",
}

// FaultReport is one reported fault of a rental.
type FaultReport struct {
	ID         int64
	RentalID   string
	BikeID     string
	Kind       FaultKind
	Note       string // the rider's words, may be empty
	ReportedAt time.Time
	// The operator's decision (operator.go). nil: not handled yet.
	ResolvedAt     *time.Time
	ResolvedBy     string // admin ID
	Refunded       bool   // the report was accepted and the payment cancelled
	ResolutionNote string // for operators, never shown to the rider
}

// ReportFault records a fault of the bike of the person's own rental, from
// the reservation until FaultReportWindow after its end. The same kind is
// recorded once per rental: reporting it again returns the first report, with
// created false. A new brake or tire report suspends the bike in the same
// transaction, unless it is suspended already. The caller has checked the
// kind and the length of the note.
func (s *Service) ReportFault(ctx context.Context, userID, rentalID string, kind FaultKind, note string) (report FaultReport, created bool, err error) {
	r, err := s.owned(ctx, userID, rentalID)
	if err != nil {
		return FaultReport{}, false, err
	}
	now := s.Clock.Now()
	if r.ReservedAt == nil { // never paid in time: the person had no bike
		return FaultReport{}, false, ErrInvalidState
	}
	var ended *time.Time // nil: not over yet
	switch r.State {
	case Returning, Due, Settled:
		ended = r.LockedAt
	case Cancelled:
		ended = r.EndedAt
	case Refunding, Refunded:
		ended = r.RefundAskedAt
		if r.LockedAt != nil { // refunded after the ride
			ended = r.LockedAt
		}
	}
	if ended != nil && now.After(ended.Add(FaultReportWindow)) {
		return FaultReport{}, false, ErrFaultReportClosed
	}
	p := store.InsertFaultReportParams{RentalID: r.ID, BikeID: r.BikeID, Kind: string(kind), ReportedAt: now}
	if note = strings.TrimSpace(note); note != "" {
		p.Note = &note
	}
	var suspended int64
	err = store.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		q := store.New(tx)
		n, err := q.InsertFaultReport(ctx, p)
		if err != nil {
			return fmt.Errorf("insert fault report: %w", err)
		}
		created = n == 1
		reason, dangerous := suspendedFault[kind]
		if !created || !dangerous {
			return nil
		}
		if suspended, err = q.SuspendBikeIfInService(ctx, store.SuspendBikeIfInServiceParams{
			ID: r.BikeID, Reason: reason, Now: now, SuspendedBy: suspendedBySystem,
		}); err != nil {
			return fmt.Errorf("suspend bike: %w", err)
		}
		return nil
	})
	if err != nil {
		return FaultReport{}, false, err
	}
	if created {
		s.Log.Warn("fault reported", "rental", r.ID, "bike", r.BikeID, "kind", kind, "suspended", suspended == 1)
	}
	if suspended == 1 {
		s.refreshList(ctx)
	}
	reports, err := s.faults(ctx, r.ID)
	if err != nil {
		return FaultReport{}, false, err
	}
	for _, f := range reports {
		if f.Kind == kind {
			return f, created, nil
		}
	}
	return FaultReport{}, false, fmt.Errorf("fault report of %s is gone", r.ID)
}

func (s *Service) faults(ctx context.Context, rentalID string) ([]FaultReport, error) {
	rows, err := s.q.ListFaultReports(ctx, rentalID)
	if err != nil {
		return nil, fmt.Errorf("list fault reports: %w", err)
	}
	return toFaults(rows), nil
}

func toFaults(rows []store.FaultReport) []FaultReport {
	out := make([]FaultReport, 0, len(rows))
	for _, row := range rows {
		out = append(out, toFault(row))
	}
	return out
}

func toFault(row store.FaultReport) FaultReport {
	f := FaultReport{
		ID: row.ID, RentalID: row.RentalID, BikeID: row.BikeID, Kind: FaultKind(row.Kind),
		ReportedAt: row.ReportedAt, ResolvedAt: row.ResolvedAt,
	}
	if row.Note != nil {
		f.Note = *row.Note
	}
	if row.ResolvedAt != nil { // the other three are set with it (fault_reports_resolution)
		f.ResolvedBy, f.Refunded, f.ResolutionNote = *row.ResolvedBy, *row.RefundAccepted, *row.ResolutionNote
	}
	return f
}
