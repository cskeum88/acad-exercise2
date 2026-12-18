package billing

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"campusmobility/internal/shared/feerule"
	"campusmobility/internal/shared/store"
	"campusmobility/internal/shared/store/ledger"
)

// FareIdentity is the money identity of one rental (arch-story.md 품질 목표
// "일관성 — 결제", AD-I002), read from the ledger:
//
//	카드 결제 + 적립금 사용 + 미수금 − 적립 − 결제 취소 = 확정 요금
//	CardKRW  + CreditUsedKRW + OutstandingKRW − CreditedKRW − RefundedKRW = FareKRW
//
// The right side depends on the state:
//   - due, settled: the fare confirmed at the return (fare_krw)
//   - cancelled: 0, since everything paid was given back as credit
//   - refunding: the card payments whose cancel the PG has not confirmed yet;
//     the credit part was given back and an unpaid extra fare waived already
//   - refunded: 0, since the card payments were cancelled too. Also after a
//     ride whose fault report the operator accepted: the fare is not charged
//   - payment_pending: no fare yet; what must be paid so far is the credit part
//   - reserved, unlocking, in_use, returning: no fare yet; the whole prepayment
//
// The step-4 reconciliation compares the card side with the PG transaction
// list; this checks one rental against itself.
type FareIdentity struct {
	RentalID       string
	State          string
	CardKRW        int64 // card approvals: prepayment (prepay_approved) + extra fare (extra_paid)
	CreditUsedKRW  int64 // credit spent on the prepayment (credit_used)
	OutstandingKRW int64 // receivable not paid yet: extra_due − extra_paid − extra_waived
	CreditedKRW    int64 // given back as credit (credit_earned)
	RefundedKRW    int64 // card payments cancelled at the PG (prepay_refunded + extra_refunded, 결제 취소)
	FareKRW        int64 // the right side, see above
	Confirmed      bool  // FareKRW is final: returned (due, settled), cancelled or refunded
	// Problems lists every way the rental breaks the identity or the shape its
	// state requires, in words for the operator. Empty when the identity holds.
	Problems []string
}

// PaidKRW is the left side: card + credit used + outstanding − credited − refunded.
func (f FareIdentity) PaidKRW() int64 {
	return f.CardKRW + f.CreditUsedKRW + f.OutstandingKRW - f.CreditedKRW - f.RefundedKRW
}

// Holds reports whether the identity and the state's shape hold.
func (f FareIdentity) Holds() bool { return len(f.Problems) == 0 }

func (f FareIdentity) String() string {
	return fmt.Sprintf("rental %s (%s): card %d + credit used %d + outstanding %d − credited %d − refunded %d = %d, fare %d; problems: %s",
		f.RentalID, f.State, f.CardKRW, f.CreditUsedKRW, f.OutstandingKRW, f.CreditedKRW, f.RefundedKRW, f.PaidKRW(), f.FareKRW,
		strings.Join(f.Problems, "; "))
}

// ErrUnknownRental means there is no rental with that ID.
var ErrUnknownRental = errors.New("no such rental")

// CheckFareIdentity reads one rental's amounts and ledger and checks its money
// identity. A broken identity is not an error: it is reported in Problems. The
// error is for a missing rental or a database failure.
func (s *Service) CheckFareIdentity(ctx context.Context, rentalID string) (FareIdentity, error) {
	m, err := ledger.New(s.pool).RentalMoney(ctx, rentalID)
	if store.IsNotFound(err) {
		return FareIdentity{}, fmt.Errorf("rental %s: %w", rentalID, ErrUnknownRental)
	}
	if err != nil {
		return FareIdentity{}, fmt.Errorf("rental money: %w", err)
	}
	return fareIdentity(rentalID, m), nil
}

// stateName words a rental's state for the operator, as the screens do.
func stateName(state string) string {
	if name, ok := stateNames[state]; ok {
		return name
	}
	return state
}

var stateNames = map[string]string{
	"payment_pending": "결제 확인 중",
	"reserved":        "예약됨",
	"unlocking":       "해제 요청 중",
	"in_use":          "이용 중",
	"returning":       "반납 처리 중",
	"due":             "미수금",
	"settled":         "정산 완료",
	"cancelled":       "취소·만료",
	"refunding":       "결제 취소 중",
	"refunded":        "결제 취소됨",
}

func fareIdentity(rentalID string, m ledger.RentalMoneyRow) FareIdentity {
	won := feerule.Won
	f := FareIdentity{
		RentalID:       rentalID,
		State:          m.State,
		CardKRW:        m.PrepayApprovedKrw + m.ExtraPaidKrw,
		CreditUsedKRW:  m.LedgerCreditUsedKrw,
		OutstandingKRW: m.ExtraDueKrw - m.ExtraPaidKrw - m.ExtraWaivedKrw,
		CreditedKRW:    m.CreditEarnedKrw,
		RefundedKRW:    m.PrepayRefundedKrw + m.ExtraRefundedKrw,
	}
	problem := func(format string, args ...any) { f.Problems = append(f.Problems, fmt.Sprintf(format, args...)) }

	if m.LedgerCreditUsedKrw != m.CreditUsedKrw {
		problem("쓴 적립금이 원장 %s, 이용 건 %s", won(m.LedgerCreditUsedKrw), won(m.CreditUsedKrw))
	}
	if m.PrepayApprovedKrw != 0 && m.PrepayApprovedKrw != m.CardKrw {
		problem("선결제 카드 승인 %s, 카드로 낼 몫 %s", won(m.PrepayApprovedKrw), won(m.CardKrw))
	}
	if m.ExtraPaidKrw > m.ExtraDueKrw {
		problem("낸 추가 요금 %s이 받을 금액 %s보다 많음", won(m.ExtraPaidKrw), won(m.ExtraDueKrw))
	}

	if f.RefundedKRW != 0 && m.State != "refunded" {
		problem("%s 상태인데 원장에 카드 결제 취소가 있음", stateName(m.State))
	}
	ridden := m.RefundReason != nil && *m.RefundReason == "fault_accepted" // refunded after the ride
	if m.ExtraWaivedKrw != 0 && !ridden {
		problem("인정한 고장 신고 없이 추가 요금 %s을 받지 않음", won(m.ExtraWaivedKrw))
	}

	switch m.State {
	case "due", "settled":
		f.Confirmed = true
		if m.FareKrw == nil || m.ExtraKrw == nil {
			problem("반납했는데 정해진 요금이 없음")
			break
		}
		f.FareKRW = *m.FareKrw
		if m.ExtraDueKrw != *m.ExtraKrw {
			problem("원장의 받을 금액 %s, 이용 건의 추가 요금 %s", won(m.ExtraDueKrw), won(*m.ExtraKrw))
		}
		if m.State == "due" && f.OutstandingKRW <= 0 {
			problem("미수금인데 받을 금액이 없음")
		}
		if m.State == "settled" && f.OutstandingKRW != 0 {
			problem("정산 완료인데 받을 금액이 %s 남음", won(f.OutstandingKRW))
		}
	case "cancelled":
		f.Confirmed = true // nothing was ridden: the fare is 0
		if m.ExtraDueKrw != 0 || m.ExtraPaidKrw != 0 {
			problem("타지 않고 취소됐는데 추가 요금이 있음")
		}
	case "payment_pending":
		f.FareKRW = m.CreditUsedKrw // the card part is not approved yet
		if m.PrepayApprovedKrw != 0 {
			problem("결제 확인 중인데 원장에 카드 승인이 있음")
		}
	case "reserved", "unlocking", "in_use", "returning":
		f.FareKRW = m.PrepayKrw
	case "refunding", "refunded":
		f.Confirmed = m.State == "refunded" // nothing is charged: the fare is 0
		if f.Confirmed {
			if m.PrepayRefundedKrw != m.PrepayApprovedKrw || m.ExtraRefundedKrw != m.ExtraPaidKrw {
				problem("카드로 낸 금액 %s + %s, 취소한 금액 %s + %s",
					won(m.PrepayApprovedKrw), won(m.ExtraPaidKrw), won(m.PrepayRefundedKrw), won(m.ExtraRefundedKrw))
			}
		} else {
			f.FareKRW = f.CardKRW
			if f.CardKRW == 0 {
				problem("결제 취소 중인데 카드로 낸 돈이 없음")
			}
		}
		if m.CreditEarnedKrw != m.LedgerCreditUsedKrw {
			problem("돌려준 적립금 %s, 쓴 적립금 %s", won(m.CreditEarnedKrw), won(m.LedgerCreditUsedKrw))
		}
		if !ridden && (m.ExtraDueKrw != 0 || m.ExtraPaidKrw != 0) {
			problem("타지 않고 결제를 취소했는데 추가 요금이 있음")
		}
		if f.OutstandingKRW != 0 {
			problem("결제를 취소했는데 받을 금액이 %s 남음", won(f.OutstandingKRW))
		}
	default:
		problem("모르는 상태 %s", m.State)
		return f
	}
	if f.PaidKRW() != f.FareKRW {
		problem("낸 금액 %s, 요금 %s", won(f.PaidKRW()), won(f.FareKRW))
	}
	return f
}
