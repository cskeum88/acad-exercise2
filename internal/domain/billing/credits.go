package billing

// 적립금 잔액과 내역 (8-3단계, F13)

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"campusmobility/internal/shared/store/ledger"
)

// CreditPage is how many entries Credits returns at a time.
const CreditPage = 50

// CreditEntry is one credit movement of a person, read from the ledger.
type CreditEntry struct {
	No         int64 // 1, 2, … in the order the person's credit moved
	Earned     bool  // false: used for a prepayment
	AmountKRW  int64 // always positive
	BalanceKRW int64 // after this entry
	At         time.Time
	RentalID   string
	BikeID     string
	Reason     string // earned: why it was given back (cancelled_by_user, payment_timeout, hold_expired, unlock_failed, fault_accepted)
}

// Credits is a page of a person's credit history, the newest first.
type Credits struct {
	BalanceKRW int64
	Entries    []CreditEntry
	Next       int64 // the before of the next page, 0 when there is none
}

// Credits returns the person's credit balance and the entries before entry
// number before (0: from the newest). Both are read from one snapshot of the
// ledger, so the balance is the sum of the entries whatever happens meanwhile.
func (s *Service) Credits(ctx context.Context, personID string, before int64) (Credits, error) {
	var out Credits
	p := ledger.ListCreditEntriesParams{PersonID: personID, MaxRows: CreditPage + 1}
	if before > 0 {
		p.Before = &before
	}
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		q := ledger.New(tx)
		balance, err := q.CreditBalance(ctx, personID)
		if err != nil {
			return fmt.Errorf("credit balance: %w", err)
		}
		rows, err := q.ListCreditEntries(ctx, p)
		if err != nil {
			return fmt.Errorf("list credit entries: %w", err)
		}
		out = Credits{BalanceKRW: balance, Entries: make([]CreditEntry, 0, len(rows))}
		if len(rows) > CreditPage {
			rows = rows[:CreditPage]
			out.Next = rows[CreditPage-1].No
		}
		for _, r := range rows {
			out.Entries = append(out.Entries, CreditEntry{
				No: r.No, Earned: r.Kind == KindCreditEarned, AmountKRW: r.AmountKrw, BalanceKRW: r.BalanceKrw,
				At: r.RecordedAt, RentalID: r.RentalID, BikeID: r.BikeID, Reason: r.Reason,
			})
		}
		return nil
	})
	if err != nil {
		return Credits{}, err
	}
	return out, nil
}
