package billing

// 이용 건 하나의 원장 (8-4단계, F23·F24): 관리자 화면이 적힌 순서대로 보인다.

import (
	"context"
	"fmt"
	"time"

	"campusmobility/internal/shared/store/ledger"
)

// Entry is one ledger row of a rental. The amount is always positive; the
// kind says what it was.
type Entry struct {
	Kind       string
	AmountKRW  int64
	ApprovalNo string // PG approval number, card rows only
	RecordedAt time.Time
}

// Entries returns the ledger of one rental in the order it was written.
func (s *Service) Entries(ctx context.Context, rentalID string) ([]Entry, error) {
	rows, err := ledger.New(s.pool).ListEntriesByRental(ctx, rentalID)
	if err != nil {
		return nil, fmt.Errorf("ledger of rental %s: %w", rentalID, err)
	}
	out := make([]Entry, 0, len(rows))
	for _, row := range rows {
		out = append(out, Entry{Kind: row.Kind, AmountKRW: row.AmountKrw, ApprovalNo: text(row.PgApprovalNo), RecordedAt: row.RecordedAt})
	}
	return out, nil
}
