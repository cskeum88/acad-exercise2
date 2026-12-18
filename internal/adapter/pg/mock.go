// Package pg holds the PG adapters. Mock is for development and tests only;
// the wiring refuses mock adapters on the production server (step 1).
package pg

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"sync"
	"time"

	"campusmobility/internal/port"
)

// Mock card authentication results that the mock payment window produces.
const (
	MockAuthOK      = "mock-auth-ok"
	MockAuthDecline = "mock-auth-decline"
)

// ErrLostResponse simulates a PG that approved but whose answer never arrived.
var ErrLostResponse = errors.New("mock pg: response lost")

// ErrDown is what every request gets during a simulated outage (SetDown).
var ErrDown = errors.New("mock pg: no answer (simulated outage)")

type order struct {
	amount     int64
	state      port.PaymentState
	approvalNo string
	at         time.Time
}

// Mock is an in-memory PG.
type Mock struct {
	clock port.Clock

	mu     sync.Mutex
	orders map[string]*order
	seq    int
	// LoseNextApproveResponse approves the order but returns ErrLostResponse once.
	LoseNextApproveResponse bool
	down                    bool // a simulated outage: no answers and no changes
}

var _ port.Payment = (*Mock)(nil)

// NewMock creates an empty mock PG.
func NewMock(clock port.Clock) *Mock {
	return &Mock{clock: clock, orders: map[string]*order{}}
}

// SetLoseNextApproveResponse is safe to call while requests run.
func (m *Mock) SetLoseNextApproveResponse(v bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.LoseNextApproveResponse = v
}

// SetDown starts or ends a simulated outage (demos and tests). While down,
// every request gets ErrDown and changes nothing: no card is approved or
// cancelled.
func (m *Mock) SetDown(down bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.down = down
}

// OutageHandler serves POST /dev/pg/outage with the body
// {"down": true|false}. Mock only: never registered with the real PG.
func (m *Mock) OutageHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Down *bool `json:"down"`
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&body); err != nil || body.Down == nil {
			http.Error(w, `body must be {"down": true or false}`, http.StatusBadRequest)
			return
		}
		m.SetDown(*body.Down)
		w.WriteHeader(http.StatusNoContent)
	})
}

// Prepare registers the order and returns a fake payment-window token.
func (m *Mock) Prepare(_ context.Context, orderID string, amountKRW int64) (port.Checkout, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.down {
		return port.Checkout{}, ErrDown
	}
	if _, ok := m.orders[orderID]; !ok {
		m.orders[orderID] = &order{amount: amountKRW, state: port.PaymentNone}
	}
	return port.Checkout{OrderID: orderID, AmountKRW: amountKRW, Token: "mock-checkout-" + orderID}, nil
}

// Approve approves the order unless the card authentication was declined.
// Approving the same order twice returns the first approval.
func (m *Mock) Approve(_ context.Context, orderID, authToken string, amountKRW int64) (port.Approval, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.down {
		return port.Approval{}, ErrDown
	}
	o, ok := m.orders[orderID]
	if !ok || authToken != MockAuthOK || o.amount != amountKRW {
		return port.Approval{Status: port.ApprovalDeclined}, nil
	}
	if o.state == port.PaymentNone {
		m.seq++
		o.state = port.PaymentApproved
		o.approvalNo = fmt.Sprintf("MOCK-%06d", m.seq)
		o.at = m.clock.Now()
	}
	if m.LoseNextApproveResponse {
		m.LoseNextApproveResponse = false
		return port.Approval{}, ErrLostResponse
	}
	return port.Approval{Status: port.ApprovalApproved, ApprovalNo: o.approvalNo, AmountKRW: o.amount}, nil
}

// Get returns the PG-side state of an order.
func (m *Mock) Get(_ context.Context, orderID string) (port.PaymentInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.down {
		return port.PaymentInfo{}, ErrDown
	}
	o, ok := m.orders[orderID]
	if !ok {
		return port.PaymentInfo{State: port.PaymentNone}, nil
	}
	return port.PaymentInfo{State: o.state, AmountKRW: o.amount, ApprovalNo: o.approvalNo}, nil
}

// Cancel cancels an approved order. Cancelling twice is harmless.
func (m *Mock) Cancel(_ context.Context, orderID string, amountKRW int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.down {
		return ErrDown
	}
	o, ok := m.orders[orderID]
	if !ok || o.amount != amountKRW {
		return fmt.Errorf("mock pg: no order %s with amount %d", orderID, amountKRW)
	}
	if o.state == port.PaymentApproved {
		o.state = port.PaymentCancelled
		o.at = m.clock.Now()
	}
	return nil
}

// Ping answers while the mock PG is up.
func (m *Mock) Ping(context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.down {
		return ErrDown
	}
	return nil
}

// ListTransactions returns approved or cancelled orders changed in [from, to).
func (m *Mock) ListTransactions(_ context.Context, from, to time.Time) ([]port.Transaction, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.down {
		return nil, ErrDown
	}
	var out []port.Transaction
	for id, o := range m.orders {
		if o.state == port.PaymentNone || o.at.Before(from) || !o.at.Before(to) {
			continue
		}
		out = append(out, port.Transaction{OrderID: id, State: o.state, AmountKRW: o.amount, ApprovalNo: o.approvalNo, At: o.at})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].At.Before(out[j].At) })
	return out, nil
}
