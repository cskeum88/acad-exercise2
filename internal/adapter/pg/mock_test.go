package pg_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"campusmobility/internal/adapter/pg"
	"campusmobility/internal/port"
	"campusmobility/internal/testkit"
)

// newMock has order R1 (1000, waiting for its approval) and R2 (500, approved).
func newMock(t *testing.T) (*pg.Mock, *testkit.Clock) {
	t.Helper()
	clk := testkit.NewClock()
	m := pg.NewMock(clk)
	ctx := context.Background()
	for id, amount := range map[string]int64{"R1": 1000, "R2": 500} {
		if _, err := m.Prepare(ctx, id, amount); err != nil {
			t.Fatal(err)
		}
	}
	if a, err := m.Approve(ctx, "R2", pg.MockAuthOK, 500); err != nil || a.Status != port.ApprovalApproved {
		t.Fatalf("approve R2: %+v, %v", a, err)
	}
	return m, clk
}

// books is everything the PG knows about R1 to R3.
type books struct {
	orders       map[string]port.PaymentInfo
	transactions []port.Transaction
}

func read(t *testing.T, m *pg.Mock, clk *testkit.Clock) books {
	t.Helper()
	ctx := context.Background()
	b := books{orders: map[string]port.PaymentInfo{}}
	var err error
	for _, id := range []string{"R1", "R2", "R3"} {
		if b.orders[id], err = m.Get(ctx, id); err != nil {
			t.Fatalf("get %s: %v", id, err)
		}
	}
	if b.transactions, err = m.ListTransactions(ctx, clk.Now().Add(-time.Hour), clk.Now().Add(time.Hour)); err != nil {
		t.Fatalf("list: %v", err)
	}
	return b
}

// During an outage no request is answered, and none changes an order.
func TestDownAnswersNothing(t *testing.T) {
	ctx := context.Background()
	requests := []struct {
		name string
		send func(*pg.Mock) (any, error) // any: the answer, zero during an outage
	}{
		{"prepare", func(m *pg.Mock) (any, error) { return m.Prepare(ctx, "R3", 700) }},
		{"approve", func(m *pg.Mock) (any, error) { return m.Approve(ctx, "R1", pg.MockAuthOK, 1000) }},
		{"approve a declined card", func(m *pg.Mock) (any, error) { return m.Approve(ctx, "R1", pg.MockAuthDecline, 1000) }},
		{"get", func(m *pg.Mock) (any, error) { return m.Get(ctx, "R2") }},
		{"cancel", func(m *pg.Mock) (any, error) { return nil, m.Cancel(ctx, "R2", 500) }},
		{"list transactions", func(m *pg.Mock) (any, error) { return m.ListTransactions(ctx, time.Time{}, time.Now()) }},
		{"ping", func(m *pg.Mock) (any, error) { return nil, m.Ping(ctx) }},
	}
	for _, tt := range requests {
		t.Run(tt.name, func(t *testing.T) {
			m, clk := newMock(t)
			if _, err := tt.send(m); err != nil {
				t.Fatalf("before the outage: %v", err)
			}

			m, clk = newMock(t)
			before := read(t, m, clk)
			m.SetDown(true)
			got, err := tt.send(m)
			if !errors.Is(err, pg.ErrDown) {
				t.Fatalf("during the outage: %v, want ErrDown", err)
			}
			if got != nil && !reflect.ValueOf(got).IsZero() {
				t.Errorf("during the outage the answer is %+v, want none", got)
			}
			m.SetDown(false)
			if err := m.Ping(ctx); err != nil {
				t.Fatalf("after the outage: %v", err)
			}
			if after := read(t, m, clk); !reflect.DeepEqual(after, before) {
				t.Errorf("the outage changed the orders: %+v, want %+v", after, before)
			}
			// An order not registered cannot be approved.
			if a, err := m.Approve(ctx, "R3", pg.MockAuthOK, 700); err != nil || a.Status != port.ApprovalDeclined {
				t.Errorf("R3 was registered during the outage: %+v, %v", a, err)
			}
		})
	}
}

// An approval tried during an outage can be tried again afterwards, and is
// the first one: its number is the next, and a lost answer is still to come.
func TestApproveAfterAnOutage(t *testing.T) {
	m, clk := newMock(t)
	ctx := context.Background()
	m.SetLoseNextApproveResponse(true)
	m.SetDown(true)
	if _, err := m.Approve(ctx, "R1", pg.MockAuthOK, 1000); !errors.Is(err, pg.ErrDown) {
		t.Fatalf("during the outage: %v, want ErrDown", err)
	}
	m.SetDown(false)
	clk.Advance(time.Minute)
	if _, err := m.Approve(ctx, "R1", pg.MockAuthOK, 1000); !errors.Is(err, pg.ErrLostResponse) {
		t.Fatalf("first approval after the outage: %v, want its answer lost", err)
	}
	want := port.PaymentInfo{State: port.PaymentApproved, AmountKRW: 1000, ApprovalNo: "MOCK-000002"}
	if got, err := m.Get(ctx, "R1"); err != nil || got != want {
		t.Fatalf("R1 %+v, %v; want %+v", got, err, want)
	}
}

func TestOutageHandler(t *testing.T) {
	tests := []struct {
		name, body string
		before     bool // down before the request
		status     int
		after      bool
	}{
		{"starts an outage", `{"down": true}`, false, http.StatusNoContent, true},
		{"ends an outage", `{"down": false}`, true, http.StatusNoContent, false},
		{"starts twice", `{"down": true}`, true, http.StatusNoContent, true},
		{"missing down", `{}`, true, http.StatusBadRequest, true},
		{"null", `{"down": null}`, true, http.StatusBadRequest, true},
		{"not true or false", `{"down": 1}`, false, http.StatusBadRequest, false},
		{"unknown field", `{"down": true, "why": "storm"}`, false, http.StatusBadRequest, false},
		{"not JSON", `down`, false, http.StatusBadRequest, false},
		{"too large a body", `{"down": true, "x": "` + strings.Repeat("a", 2000) + `"}`, false, http.StatusBadRequest, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m, _ := newMock(t)
			m.SetDown(tt.before)
			rec := httptest.NewRecorder()
			m.OutageHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/dev/pg/outage", strings.NewReader(tt.body)))
			if rec.Code != tt.status {
				t.Fatalf("status %d, want %d (%s)", rec.Code, tt.status, rec.Body)
			}
			if got := errors.Is(m.Ping(context.Background()), pg.ErrDown); got != tt.after {
				t.Fatalf("down %v afterwards, want %v", got, tt.after)
			}
		})
	}
}
