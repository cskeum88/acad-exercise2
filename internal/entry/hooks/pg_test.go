package hooks

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"campusmobility/internal/shared/audit"
	"campusmobility/internal/shared/hooksig"
)

type fakePayments struct {
	orders []string
	err    error
}

func (f *fakePayments) HandlePaymentNotice(_ context.Context, orderID string) error {
	f.orders = append(f.orders, orderID)
	return f.err
}

func postPG(a *fakeAuditor, p *fakePayments, secretUsed []byte, notice string) *httptest.ResponseRecorder {
	h := &PG{
		Secret: secret, Tolerance: 5 * time.Minute, Now: func() time.Time { return now },
		Rentals: p, Audit: a, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	req := httptest.NewRequest("POST", "/hooks/pg", strings.NewReader(notice))
	req.RemoteAddr = "198.51.100.9:40000"
	req.Header.Set(hooksig.Header, hooksig.Sign(secretUsed, now, []byte(notice)))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func TestForgedPGNoticeIsAuditedAndStopsThere(t *testing.T) {
	a, p := &fakeAuditor{}, &fakePayments{}
	if w := postPG(a, p, bytes.Repeat([]byte("x"), 32), `{"orderId":"R1"}`); w.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", w.Code)
	}
	if len(p.orders) != 0 {
		t.Fatal("a forged notice reached the rental module")
	}
	want := []audit.Entry{{
		Actor: audit.ActorPG, Action: audit.ActionHookSignatureRejected, Target: "/hooks/pg",
		Result: audit.ResultRejected, RemoteAddr: "198.51.100.9:40000", Detail: hooksig.ErrMismatch.Error(),
	}}
	if !slices.Equal(a.entries, want) {
		t.Fatalf("audit = %+v, want %+v", a.entries, want)
	}
}

// Only the order number is passed on; an amount or state in the notice is not.
func TestPGNoticeAnswers(t *testing.T) {
	tests := []struct {
		name, notice string
		err          error
		status       int
		orders       []string
	}{
		{"genuine", `{"orderId":"R1-x","state":"approved","amountKrw":1}`, nil, http.StatusOK, []string{"R1-x"}},
		{"handling failed: the PG sends it again", `{"orderId":"R1"}`, errors.New("db down"), http.StatusServiceUnavailable, []string{"R1"}},
		{"no order number", `{"state":"approved"}`, nil, http.StatusBadRequest, nil},
		{"not JSON", `approved`, nil, http.StatusBadRequest, nil},
		{"too large", `{"orderId":"` + strings.Repeat("a", maxBody) + `"}`, nil, http.StatusBadRequest, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a, p := &fakeAuditor{}, &fakePayments{err: tt.err}
			if w := postPG(a, p, secret, tt.notice); w.Code != tt.status {
				t.Fatalf("status = %d, want %d", w.Code, tt.status)
			}
			if !slices.Equal(p.orders, tt.orders) || len(a.entries) != 0 {
				t.Fatalf("passed on %v, want %v; audit %+v", p.orders, tt.orders, a.entries)
			}
		})
	}
}
