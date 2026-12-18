package billing_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"campusmobility/internal/domain/billing"
	"campusmobility/internal/port"
)

// silentPayment accepts every call and answers only when the caller gives up.
type silentPayment struct{}

func (silentPayment) Prepare(ctx context.Context, _ string, _ int64) (port.Checkout, error) {
	<-ctx.Done()
	return port.Checkout{}, ctx.Err()
}
func (silentPayment) Approve(ctx context.Context, _, _ string, _ int64) (port.Approval, error) {
	<-ctx.Done()
	return port.Approval{}, ctx.Err()
}
func (silentPayment) Get(ctx context.Context, _ string) (port.PaymentInfo, error) {
	<-ctx.Done()
	return port.PaymentInfo{}, ctx.Err()
}
func (silentPayment) Cancel(ctx context.Context, _ string, _ int64) error {
	<-ctx.Done()
	return ctx.Err()
}
func (silentPayment) ListTransactions(ctx context.Context, _, _ time.Time) ([]port.Transaction, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}
func (silentPayment) Ping(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }

// Each call is cut off at its own limit. The others are an hour, so a call
// under a wrong limit would not end within the test.
func TestLimitCallsCutsEachCallOff(t *testing.T) {
	const short = 20 * time.Millisecond
	long := billing.Limits{Prepare: time.Hour, Approve: time.Hour, Get: time.Hour, Cancel: time.Hour}
	for name, c := range map[string]struct {
		limit *time.Duration
		call  func(port.Payment) error
	}{
		"prepare": {&long.Prepare, func(p port.Payment) error { _, err := p.Prepare(context.Background(), "r", 1000); return err }},
		"approve": {&long.Approve, func(p port.Payment) error { _, err := p.Approve(context.Background(), "r", "t", 1000); return err }},
		"get":     {&long.Get, func(p port.Payment) error { _, err := p.Get(context.Background(), "r"); return err }},
		"cancel":  {&long.Cancel, func(p port.Payment) error { return p.Cancel(context.Background(), "r", 1000) }},
	} {
		*c.limit = short
		limited := billing.LimitCalls(silentPayment{}, long)
		*c.limit = time.Hour
		done := make(chan error, 1)
		go func() { done <- c.call(limited) }()
		select {
		case err := <-done:
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("%s: %v, want the time limit", name, err)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("%s was not cut off at its limit", name)
		}
	}
}

// deadlinePayment notes how long a call was given, and fails it.
type deadlinePayment struct {
	silentPayment
	left time.Duration
}

func (p *deadlinePayment) Prepare(ctx context.Context, _ string, _ int64) (port.Checkout, error) {
	if at, ok := ctx.Deadline(); ok {
		p.left = time.Until(at)
	}
	return port.Checkout{}, errors.New("no answer")
}

func TestServiceCallsThePGWithLimits(t *testing.T) {
	pay := &deadlinePayment{}
	bill := billing.New(nil, pay, slog.New(slog.DiscardHandler))
	if _, err := bill.Prepare(context.Background(), "r", 1000); err == nil {
		t.Fatal("prepared without an answer")
	}
	if limit := billing.DefaultLimits().Prepare; pay.left <= 0 || pay.left > limit {
		t.Fatalf("the PG was given %s, want at most %s", pay.left, limit)
	}
}

// A payment request asks the PG three times at most (prepare, approve,
// prepare again), and the server has 15 seconds to answer (cmd/server).
func TestDefaultLimitsFitAnAnswer(t *testing.T) {
	l := billing.DefaultLimits()
	if sum := 2*l.Prepare + l.Approve; sum >= 15*time.Second {
		t.Fatalf("a payment request may take %s, longer than the server has", sum)
	}
	for name, d := range map[string]time.Duration{"prepare": l.Prepare, "approve": l.Approve, "get": l.Get, "cancel": l.Cancel} {
		if d <= 0 {
			t.Errorf("%s has no time to answer", name)
		}
	}
}
