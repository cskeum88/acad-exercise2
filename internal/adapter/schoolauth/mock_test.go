package schoolauth_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"campusmobility/internal/adapter/schoolauth"
	"campusmobility/internal/testkit"
)

const password = "pw-for-tests"

// limit is a fake login-attempt limit that records what the page reported.
type limit struct {
	lockedUntil time.Time // answer of LockedUntil
	failUntil   time.Time // answer of Failed
	asked       []string
	failed      []string
}

func (l *limit) LockedUntil(_ context.Context, id string) (time.Time, error) {
	l.asked = append(l.asked, id)
	return l.lockedUntil, nil
}

func (l *limit) Failed(_ context.Context, id string) (time.Time, error) {
	l.failed = append(l.failed, id)
	return l.failUntil, nil
}

func newPage(t *testing.T, l schoolauth.Attempts) (*schoolauth.Mock, *testkit.Clock) {
	t.Helper()
	clk := testkit.NewClock() // 2026-12-14 09:00 KST
	m := schoolauth.NewMock(schoolauth.DemoUsers(), password, clk)
	if l != nil {
		m.LimitAttempts(l, slog.New(slog.NewTextHandler(io.Discard, nil)))
	}
	return m, clk
}

func post(m *schoolauth.Mock, id, pw string) *httptest.ResponseRecorder {
	form := url.Values{"state": {"s"}, "redirect_uri": {"/auth/callback"}, "user_id": {id}, "password": {pw}}
	req := httptest.NewRequest(http.MethodPost, schoolauth.LoginPath, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	m.LoginPage().ServeHTTP(rec, req)
	return rec
}

const (
	wrongMsg  = "학번이나 비밀번호가 맞지 않아요."
	lockedMsg = "로그인에 여러 번 실패해 이 학번·교번은 잠시 잠겼어요."
)

func TestRightPasswordIssuesACodeWithoutReportingAFailure(t *testing.T) {
	l := &limit{}
	m, _ := newPage(t, l)
	rec := post(m, " 20260005 ", password)
	if rec.Code != http.StatusFound || !strings.HasPrefix(rec.Header().Get("Location"), "/auth/callback?code=") {
		t.Fatalf("status %d location %q, want a redirect with a code", rec.Code, rec.Header().Get("Location"))
	}
	if len(l.asked) != 1 || l.asked[0] != "20260005" || len(l.failed) != 0 {
		t.Fatalf("asked %q failed %q, want one check of the trimmed ID and no failure", l.asked, l.failed)
	}
}

func TestWrongPasswordIsReportedByTheEnteredID(t *testing.T) {
	for _, id := range []string{"20260005", "19990001"} { // a demo account and nobody's ID
		l := &limit{}
		m, _ := newPage(t, l)
		rec := post(m, id, "wrong")
		if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), wrongMsg) {
			t.Fatalf("%s: status %d, want 401 with %q", id, rec.Code, wrongMsg)
		}
		if strings.Contains(rec.Body.String(), lockedMsg) || rec.Header().Get("Retry-After") != "" {
			t.Fatalf("%s: lock message without a lock", id)
		}
		if len(l.failed) != 1 || l.failed[0] != id {
			t.Fatalf("%s: failures reported %q", id, l.failed)
		}
	}
}

// The failure that reaches the limit already shows when the ID opens again.
func TestFailureThatLocksShowsWhenItOpens(t *testing.T) {
	m, clk := newPage(t, nil)
	l := &limit{failUntil: clk.Now().Add(15 * time.Minute)}
	m.LimitAttempts(l, slog.New(slog.NewTextHandler(io.Discard, nil)))
	rec := post(m, "20260005", "wrong")
	body := rec.Body.String()
	if rec.Code != http.StatusTooManyRequests || !strings.Contains(body, lockedMsg) ||
		!strings.Contains(body, "09:15부터 다시 로그인할 수 있어요.") || strings.Contains(body, wrongMsg) {
		t.Fatalf("status %d body %s", rec.Code, body)
	}
	if got := rec.Header().Get("Retry-After"); got != "900" {
		t.Fatalf("Retry-After %q, want 900 seconds", got)
	}
}

// While locked even the right password is refused, without checking it.
func TestLockedIDIsRefusedEvenWithTheRightPassword(t *testing.T) {
	m, clk := newPage(t, nil)
	l := &limit{lockedUntil: clk.Now().Add(7*time.Minute + 30*time.Second)} // 09:07:30
	m.LimitAttempts(l, slog.New(slog.NewTextHandler(io.Discard, nil)))
	rec := post(m, "20260005", password)
	body := rec.Body.String()
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Location") != "" {
		t.Fatalf("status %d location %q, want 429 and no code", rec.Code, rec.Header().Get("Location"))
	}
	// 09:07:30 is shown as 09:08: never a minute at which it is still locked.
	if !strings.Contains(body, lockedMsg) || !strings.Contains(body, "09:08부터 다시 로그인할 수 있어요.") {
		t.Fatalf("body %s", body)
	}
	if got := rec.Header().Get("Retry-After"); got != "450" {
		t.Fatalf("Retry-After %q, want 450", got)
	}
	if len(l.failed) != 0 {
		t.Fatalf("a refused attempt was reported as a failure: %q", l.failed)
	}
	if !strings.Contains(body, `value="20260005"`) {
		t.Fatal("the entered ID is not kept in the form")
	}
}

// The time is shown in Korean time whatever zone the clock gives.
func TestOpeningTimeIsShownInKoreanTime(t *testing.T) {
	m, clk := newPage(t, nil)
	l := &limit{lockedUntil: clk.Now().Add(15 * time.Minute).UTC()} // 00:15 UTC
	m.LimitAttempts(l, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if body := post(m, "20260005", password).Body.String(); !strings.Contains(body, "09:15부터") {
		t.Fatalf("body %s, want 09:15 KST", body)
	}
}

// broken is a login-attempt limit whose check or failure report fails.
type broken struct{ check, report error }

func (b broken) LockedUntil(context.Context, string) (time.Time, error) { return time.Time{}, b.check }
func (b broken) Failed(context.Context, string) (time.Time, error)      { return time.Time{}, b.report }

// When the limit cannot be checked or a failure cannot be recorded, the
// login is refused (not let through unlimited).
func TestLimitFailureRefusesTheLogin(t *testing.T) {
	down := errors.New("db down")
	refused := func(t *testing.T, rec *httptest.ResponseRecorder) {
		t.Helper()
		if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "지금 로그인할 수 없어요") {
			t.Fatalf("status %d body %s, want 500 with the apology", rec.Code, rec.Body)
		}
	}
	t.Run("check fails", func(t *testing.T) {
		m, _ := newPage(t, broken{check: down})
		refused(t, post(m, "20260005", password))
		refused(t, post(m, "20260005", "wrong"))
	})
	t.Run("failure report fails", func(t *testing.T) {
		m, _ := newPage(t, broken{report: down})
		refused(t, post(m, "20260005", "wrong"))
		if rec := post(m, "20260005", password); rec.Code != http.StatusFound {
			t.Fatalf("right password: %d, want a code (nothing to report)", rec.Code)
		}
	})
}

// Without a limit (not wired) the page works as before.
func TestPageWithoutALimit(t *testing.T) {
	m, _ := newPage(t, nil)
	if rec := post(m, "20260005", "wrong"); rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), wrongMsg) {
		t.Fatalf("wrong password: %d", rec.Code)
	}
	if rec := post(m, "20260005", password); rec.Code != http.StatusFound {
		t.Fatalf("right password: %d", rec.Code)
	}
}

func TestDemoUsersIncludeTheLoginLimitAccount(t *testing.T) {
	var found bool
	for _, u := range schoolauth.DemoUsers() {
		if u.UserID == "20260005" && u.Name == "학생 F" && u.Role == "student" {
			found = true
		}
	}
	if !found {
		t.Fatal("demo account 20260005 (학생 F) missing: the browser test of the login limit locks it")
	}
}
