package hooks

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"campusmobility/internal/shared/audit"
	"campusmobility/internal/shared/hooksig"
)

type fakeAuditor struct {
	entries []audit.Entry
	err     error
}

func (f *fakeAuditor) Record(_ context.Context, e audit.Entry) error {
	f.entries = append(f.entries, e)
	return f.err
}

type fakeReceiver struct{ calls int }

func (f *fakeReceiver) HandleVendorNotice(context.Context, string, string) error {
	f.calls++
	return nil
}

var (
	secret = bytes.Repeat([]byte("s"), 32)
	now    = time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	body   = []byte(`{"bikeId":"B003","requestId":"R1"}`)
)

func serve(h *Vendor, sig string) int {
	req := httptest.NewRequest("POST", "/hooks/vendor", bytes.NewReader(body))
	req.RemoteAddr = "198.51.100.4:40000"
	if sig != "" {
		req.Header.Set(hooksig.Header, sig)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w.Code
}

func newVendor(a *fakeAuditor, r *fakeReceiver) *Vendor {
	return &Vendor{
		Secret: secret, Tolerance: 5 * time.Minute, Now: func() time.Time { return now },
		Rentals: r, Audit: a, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
}

func TestForgedSignatureIsAudited(t *testing.T) {
	a, r := &fakeAuditor{}, &fakeReceiver{}
	h := newVendor(a, r)
	if code := serve(h, hooksig.Sign(bytes.Repeat([]byte("x"), 32), now, body)); code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", code)
	}
	if r.calls != 0 {
		t.Fatal("a forged notice reached the rental module")
	}
	if len(a.entries) != 1 {
		t.Fatalf("audit entries = %d, want 1", len(a.entries))
	}
	want := audit.Entry{
		Actor: audit.ActorVendor, Action: audit.ActionHookSignatureRejected, Target: "/hooks/vendor",
		Result: audit.ResultRejected, RemoteAddr: "198.51.100.4:40000", Detail: hooksig.ErrMismatch.Error(),
	}
	if a.entries[0] != want {
		t.Fatalf("entry = %+v, want %+v", a.entries[0], want)
	}
}

func TestAuditFailureStillRejects(t *testing.T) {
	a, r := &fakeAuditor{err: errors.New("db down")}, &fakeReceiver{}
	if code := serve(newVendor(a, r), ""); code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401 even when the audit write fails", code)
	}
	if r.calls != 0 || len(a.entries) != 1 {
		t.Fatalf("receiver calls = %d, audit attempts = %d", r.calls, len(a.entries))
	}
}

func TestGenuineNoticeIsNotAudited(t *testing.T) {
	a, r := &fakeAuditor{}, &fakeReceiver{}
	if code := serve(newVendor(a, r), hooksig.Sign(secret, now, body)); code != http.StatusOK {
		t.Fatalf("status = %d, want 200", code)
	}
	if r.calls != 1 || len(a.entries) != 0 {
		t.Fatalf("receiver calls = %d, audit entries = %d", r.calls, len(a.entries))
	}
}
