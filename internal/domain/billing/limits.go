package billing

import (
	"context"
	"time"

	"campusmobility/internal/port"
)

// Limits is how long each call to the PG may take (implementation-plan.md
// 3.1: 외부 호출에는 모두 시간 제한을 둔다). A call cut off is an unclear
// answer: the approval or the cancel is asked again with Get. ListTransactions
// and Ping have the limits of their callers.
type Limits struct {
	Prepare, Approve, Get, Cancel time.Duration
}

// DefaultLimits keeps a payment request, which prepares, approves and
// prepares again at most, within the 15 seconds the server has for an answer.
func DefaultLimits() Limits {
	return Limits{Prepare: 3 * time.Second, Approve: 8 * time.Second, Get: 5 * time.Second, Cancel: 8 * time.Second}
}

// LimitCalls gives the calls to pay the limits l.
func LimitCalls(pay port.Payment, l Limits) port.Payment { return limitedPayment{pay, l} }

type limitedPayment struct {
	port.Payment
	limit Limits
}

func (p limitedPayment) Prepare(ctx context.Context, orderID string, amountKRW int64) (port.Checkout, error) {
	ctx, cancel := context.WithTimeout(ctx, p.limit.Prepare)
	defer cancel()
	return p.Payment.Prepare(ctx, orderID, amountKRW)
}

func (p limitedPayment) Approve(ctx context.Context, orderID, authToken string, amountKRW int64) (port.Approval, error) {
	ctx, cancel := context.WithTimeout(ctx, p.limit.Approve)
	defer cancel()
	return p.Payment.Approve(ctx, orderID, authToken, amountKRW)
}

func (p limitedPayment) Get(ctx context.Context, orderID string) (port.PaymentInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, p.limit.Get)
	defer cancel()
	return p.Payment.Get(ctx, orderID)
}

func (p limitedPayment) Cancel(ctx context.Context, orderID string, amountKRW int64) error {
	ctx, cancel := context.WithTimeout(ctx, p.limit.Cancel)
	defer cancel()
	return p.Payment.Cancel(ctx, orderID, amountKRW)
}
