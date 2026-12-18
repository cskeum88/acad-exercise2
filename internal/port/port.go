// Package port defines what the domain core needs from the outside world
// (docs/implementation-plan.md 3.5). Domain modules depend on these
// interfaces only; adapters implement them (architecture.md 5.3 R1).
package port

import (
	"context"
	"errors"
	"time"
)

// Clock is the only source of business time. Do not call time.Now in the domain.
type Clock interface {
	Now() time.Time
}

// ---- 인증 포트 ----

// ErrAuthFailed means the school rejected the login result.
var ErrAuthFailed = errors.New("authentication failed")

// Identity is what the school authentication returns.
type Identity struct {
	UserID string // 학번·교번
	Name   string
	Role   string // student | staff
}

// Auth is the school login. The browser goes to LoginURL, the school sends it
// back to redirectURI with a one-time code, and Authenticate turns the code
// into the person (implementation-plan.md 3.2 /auth/*).
type Auth interface {
	LoginURL(state, redirectURI string) string
	Authenticate(ctx context.Context, code string) (Identity, error)
}

// ---- 결제 포트 ----

// Checkout holds what the browser needs to open the PG payment window.
type Checkout struct {
	OrderID   string
	AmountKRW int64
	Token     string
}

// ApprovalStatus is the outcome of an approval request.
type ApprovalStatus string

const (
	ApprovalApproved ApprovalStatus = "approved"
	ApprovalDeclined ApprovalStatus = "declined"
	// ApprovalUnknown means the PG did not answer clearly. Confirm with Get.
	ApprovalUnknown ApprovalStatus = "unknown"
)

// Approval is the PG answer to Approve.
type Approval struct {
	Status     ApprovalStatus
	ApprovalNo string
	AmountKRW  int64
}

// PaymentState is the PG-side state of an order.
type PaymentState string

const (
	PaymentNone      PaymentState = "none"
	PaymentApproved  PaymentState = "approved"
	PaymentCancelled PaymentState = "cancelled"
)

// PaymentInfo is the PG answer to Get.
type PaymentInfo struct {
	State      PaymentState
	AmountKRW  int64
	ApprovalNo string
}

// Transaction is one row of the PG transaction list used for reconciliation.
type Transaction struct {
	OrderID    string
	State      PaymentState
	AmountKRW  int64
	ApprovalNo string
	At         time.Time
}

// Payment is the PG. The order ID is the rental ID (idempotency key).
type Payment interface {
	Prepare(ctx context.Context, orderID string, amountKRW int64) (Checkout, error)
	// Approve returns ApprovalUnknown (or an error) when the result is unclear.
	Approve(ctx context.Context, orderID, authToken string, amountKRW int64) (Approval, error)
	Get(ctx context.Context, orderID string) (PaymentInfo, error)
	// Cancel must be preceded by Get to check whether it is already cancelled.
	Cancel(ctx context.Context, orderID string, amountKRW int64) error
	ListTransactions(ctx context.Context, from, to time.Time) ([]Transaction, error)
	// Ping returns nil when the PG answers at all (step 8-2, F43). It changes
	// nothing there. Two failures in a row pause new reservations, so it must
	// not fail while the PG is usable.
	Ping(ctx context.Context) error
}

// ---- 기기 포트 ----

// BikeStatus is what the manufacturer reports for one bike.
type BikeStatus struct {
	BikeID         string
	Locked         bool
	LockedAt       *time.Time
	MapX, MapY     int
	BatteryPercent int
}

// Device is the bike manufacturer. Unlock results arrive as notifications.
type Device interface {
	// Unlock only accepts the request. requestID is the rental ID.
	Unlock(ctx context.Context, bikeID, requestID string) error
	GetStatus(ctx context.Context, bikeID string) (BikeStatus, error)
	ListBikes(ctx context.Context) ([]BikeStatus, error)
	// Ping returns nil when the manufacturer answers at all, like Payment.Ping.
	Ping(ctx context.Context) error
}
