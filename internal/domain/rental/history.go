package rental

// 이용 내역 (8-3단계, F12)

import (
	"context"
	"fmt"

	"campusmobility/internal/shared/store"
)

// HistoryPage is how many rentals History returns at a time.
const HistoryPage = 20

// History returns the person's rentals, the newest reservation first, as the
// receipt shows them: what was paid, credited and refunded, but no payment
// window and no running fare (Current has those). before is the last rental
// of the previous page, "" for the first page. next is the before of the next
// page, "" when there is none.
func (s *Service) History(ctx context.Context, userID, before string) (rentals []Rental, next string, err error) {
	p := store.ListRentalsByUserParams{UserID: userID, MaxRows: HistoryPage + 1}
	if before != "" {
		last, err := s.owned(ctx, userID, before)
		if err != nil {
			return nil, "", err
		}
		p.BeforeAt, p.BeforeID = &last.CreatedAt, last.ID
	}
	rows, err := s.q.ListRentalsByUser(ctx, p)
	if err != nil {
		return nil, "", fmt.Errorf("list rentals of a person: %w", err)
	}
	if len(rows) > HistoryPage {
		rows = rows[:HistoryPage]
		next = rows[HistoryPage-1].ID
	}
	rentals = make([]Rental, 0, len(rows))
	for _, row := range rows {
		r, err := s.complete(ctx, row)
		if err != nil {
			return nil, "", err
		}
		rentals = append(rentals, r)
	}
	return rentals, next, nil
}
