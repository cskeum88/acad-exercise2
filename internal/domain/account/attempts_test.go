package account_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"campusmobility/internal/domain/account"
)

// 로그인 시도 제한 (5단계): 같은 학번·교번으로 15분 안에 5번 틀리면 15분 동안
// 맞는 비밀번호로도 로그인할 수 없다. 성공하면 실패 수가 지워진다.

const studentF = "20260005"

func fSchool() school {
	return school{"f": {UserID: studentF, Name: "학생 F", Role: "student"}}
}

func (f *fixture) fail(id string) account.LoginLock {
	f.t.Helper()
	l, err := f.acct.LoginFailed(context.Background(), id)
	if err != nil {
		f.t.Fatalf("login failed %s: %v", id, err)
	}
	return l
}

func (f *fixture) locked(id string) account.LoginLock {
	f.t.Helper()
	l, err := f.acct.LoginLocked(context.Background(), id)
	if err != nil {
		f.t.Fatalf("login locked %s: %v", id, err)
	}
	return l
}

// 4번 틀려도 잠기지 않고, 5번째에 잠긴다. 잠긴 시각부터 15분.
func TestFifthFailureLocksTheID(t *testing.T) {
	f := setup(t, fSchool())
	for i := 1; i <= account.MaxLoginFailures-1; i++ {
		l := f.fail(studentF)
		if l.Locked() || l.JustLocked || l.Failures != i {
			t.Fatalf("failure %d: %+v, want open with %d failures", i, l, i)
		}
		f.clock.Advance(time.Minute)
	}
	if l := f.locked(studentF); l.Locked() {
		t.Fatalf("after 4 failures: %+v, want open", l)
	}
	lockedAt := f.clock.Now()
	l := f.fail(studentF)
	if !l.JustLocked || !l.Until.Equal(lockedAt.Add(15*time.Minute)) {
		t.Fatalf("5th failure: %+v, want locked until %v", l, lockedAt.Add(15*time.Minute))
	}
	if got := f.locked(studentF); !got.Until.Equal(l.Until) || got.JustLocked {
		t.Fatalf("check after the lock: %+v", got)
	}
}

// 실패는 15분 동안만 센다: 첫 실패에서 14분 59초 뒤의 5번째는 잠그고, 정확히 15분 뒤의 5번째는 잠그지 않는다.
func TestFailuresCountForFifteenMinutes(t *testing.T) {
	for _, tt := range []struct {
		name       string
		fifthAfter time.Duration // from the first failure
		locks      bool
		failures   int
	}{
		{"5th at 14:59", 14*time.Minute + 59*time.Second, true, 0},
		{"5th at exactly 15:00", 15 * time.Minute, false, 4},
		{"5th at 15:01", 15*time.Minute + time.Second, false, 4},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := setup(t, fSchool())
			start := f.clock.Now()
			for range 4 { // failures at 0, 1, 2 and 3 minutes
				f.fail(studentF)
				f.clock.Advance(time.Minute)
			}
			f.clock.Advance(start.Add(tt.fifthAfter).Sub(f.clock.Now()))
			l := f.fail(studentF)
			if l.JustLocked != tt.locks || l.Failures != tt.failures {
				t.Fatalf("5th failure: %+v, want locked=%v failures=%d", l, tt.locks, tt.failures)
			}
		})
	}
}

// 잠금은 정확히 15분 뒤에 풀린다. 잠긴 동안의 시도는 세지 않고, 풀린 뒤에는 처음부터 센다.
func TestLockOpensAtExactlyFifteenMinutes(t *testing.T) {
	f := setup(t, fSchool())
	for range account.MaxLoginFailures {
		f.fail(studentF)
	}
	until := f.clock.Now().Add(account.LoginLockFor)

	f.clock.Advance(account.LoginLockFor - time.Nanosecond)
	if l := f.locked(studentF); !l.Until.Equal(until) {
		t.Fatalf("1ns before: %+v, want locked until %v", l, until)
	}
	// A failure reported while locked is a refusal: not counted, the lock stays.
	if l := f.fail(studentF); !l.Until.Equal(until) || l.JustLocked || l.Failures != 0 {
		t.Fatalf("failure while locked: %+v", l)
	}

	f.clock.Advance(time.Nanosecond)
	if l := f.locked(studentF); l.Locked() {
		t.Fatalf("at exactly 15 minutes: %+v, want open", l)
	}
	if l := f.fail(studentF); l.Locked() || l.Failures != 1 {
		t.Fatalf("first failure after the lock: %+v, want 1 failure", l)
	}
}

// 맞는 비밀번호로 로그인하면 실패 수가 지워진다.
func TestSuccessfulLoginClearsTheFailures(t *testing.T) {
	f := setup(t, fSchool())
	for range 4 {
		f.fail(studentF)
	}
	f.login("f")
	for i := 1; i <= 4; i++ {
		if l := f.fail(studentF); l.Locked() || l.Failures != i {
			t.Fatalf("failure %d after the login: %+v, want the count to start again", i, l)
		}
	}
	if l := f.fail(studentF); !l.JustLocked {
		t.Fatalf("5th failure after the login: %+v, want locked", l)
	}
}

// 잠긴 학번은 학교가 준 코드가 맞아도 로그인되지 않는다 (실패만 알려 주는 실제 어댑터도 같은 규칙).
func TestLoginRefusesALockedIDEvenWithAValidCode(t *testing.T) {
	f := setup(t, fSchool())
	ctx := context.Background()
	for range account.MaxLoginFailures {
		f.fail(studentF)
	}
	until := f.clock.Now().Add(account.LoginLockFor)
	_, _, err := f.acct.Login(ctx, "f")
	var locked *account.LockedError
	if !errors.As(err, &locked) || !errors.Is(err, account.ErrLoginLocked) || !locked.Until.Equal(until) {
		t.Fatalf("login while locked: %v, want LockedError until %v", err, until)
	}
	if errors.Is(err, account.ErrUnauthenticated) {
		t.Fatal("a locked login is its own refusal, not a rejected code")
	}
	if !strings.Contains(err.Error(), until.Format(time.RFC3339)) {
		t.Fatalf("message %q, want the opening time", err)
	}
	if n := f.count(`SELECT count(*) FROM sessions`); n != 0 {
		t.Fatalf("sessions = %d, want none", n)
	}
	if n := f.count(`SELECT count(*) FROM people`); n != 0 {
		t.Fatalf("people = %d: a refused login must not create the person", n)
	}
	f.clock.Advance(account.LoginLockFor)
	if _, u := f.login("f"); u.LoginID != studentF {
		t.Fatalf("after the lock: %+v", u)
	}
}

// 학번마다 따로 센다. 주소는 보지 않는다 (교내 와이파이는 주소를 함께 쓴다).
func TestIDsAreCountedSeparately(t *testing.T) {
	f := setup(t, fSchool())
	for range account.MaxLoginFailures {
		f.fail(studentF)
	}
	if l := f.locked("20260004"); l.Locked() {
		t.Fatalf("another ID is locked: %+v", l)
	}
	if l := f.fail("20260004"); l.Locked() || l.Failures != 1 {
		t.Fatalf("another ID: %+v", l)
	}
}

// 재시작해도 잠금과 실패 수가 남는다 (DB에 둔다).
func TestLockSurvivesARestart(t *testing.T) {
	f := setup(t, fSchool())
	for range account.MaxLoginFailures {
		f.fail(studentF)
	}
	f.fail("19990001")
	restarted := account.New(fSchool(), f.pool, f.clock, ttl)
	l, err := restarted.LoginLocked(context.Background(), studentF)
	if err != nil || !l.Locked() {
		t.Fatalf("after a restart: %+v %v, want still locked", l, err)
	}
	if l, err := restarted.LoginFailed(context.Background(), "19990001"); err != nil || l.Failures != 2 {
		t.Fatalf("after a restart: %+v %v, want the earlier failure still counted", l, err)
	}
}

// 없는 학번도 같게 센다 (있는지 알려 주지 않는다). 빈 값과 너무 긴 값은 아무의 학번도 아니라 남기지 않는다.
func TestUnknownAndImpossibleIDs(t *testing.T) {
	f := setup(t, fSchool())
	for range account.MaxLoginFailures {
		f.fail("19990001")
	}
	if l := f.locked("19990001"); !l.Locked() || l.PersonID != "" {
		t.Fatalf("unknown ID: %+v, want locked like any other", l)
	}
	before := f.count(`SELECT count(*) FROM login_failures`) + f.count(`SELECT count(*) FROM login_locks`)
	for _, id := range []string{"", strings.Repeat("9", 65)} {
		for range account.MaxLoginFailures + 1 {
			if l := f.fail(id); l != (account.LoginLock{}) {
				t.Fatalf("%q: %+v, want nothing", id, l)
			}
		}
		if l := f.locked(id); l != (account.LoginLock{}) {
			t.Fatalf("%q: %+v", id, l)
		}
	}
	if after := f.count(`SELECT count(*) FROM login_failures`) + f.count(`SELECT count(*) FROM login_locks`); after != before {
		t.Fatalf("rows %d → %d: impossible IDs were stored", before, after)
	}
}

// 감사 기록에 학번 대신 남길 사람 번호: 로그인한 적이 있는 학번이면 그 사람, 아니면 없음.
func TestLockNamesThePersonOfTheID(t *testing.T) {
	f := setup(t, fSchool())
	if l := f.fail(studentF); l.PersonID != "" {
		t.Fatalf("before any login: person %q, want none", l.PersonID)
	}
	_, u := f.login("f")
	if l := f.fail(studentF); l.PersonID != u.ID {
		t.Fatalf("failure: person %q, want %q", l.PersonID, u.ID)
	}
	for range account.MaxLoginFailures {
		f.fail(studentF)
	}
	if l := f.locked(studentF); l.PersonID != u.ID || !l.Locked() {
		t.Fatalf("check: %+v, want person %q", l, u.ID)
	}
}

// 입력한 학번은 세는 동안만 둔다: 15분 지난 실패와 끝난 잠금은 다음 로그인 처리 때 지운다.
func TestOldAttemptsAreDeleted(t *testing.T) {
	f := setup(t, fSchool())
	f.fail("19990001")
	for range account.MaxLoginFailures {
		f.fail("19990002")
	}
	f.clock.Advance(account.LoginLockFor)
	f.fail("19990003")
	if n := f.count(`SELECT count(*) FROM login_failures WHERE login_id <> '19990003'`); n != 0 {
		t.Fatalf("old failures left: %d", n)
	}
	if n := f.count(`SELECT count(*) FROM login_locks`); n != 0 {
		t.Fatalf("ended locks left: %d", n)
	}
	// A successful login prunes too.
	f.clock.Advance(account.LoginFailureWindow)
	f.login("f")
	if n := f.count(`SELECT count(*) FROM login_failures`); n != 0 {
		t.Fatalf("failures left after a login: %d", n)
	}
}

// 같은 학번의 실패가 한꺼번에 와도 한 번만 잠그고, 잠긴 뒤의 것은 세지 않는다.
func TestConcurrentFailuresLockOnce(t *testing.T) {
	f := setup(t, fSchool())
	const n = 12
	locks := make([]account.LoginLock, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() { locks[i], errs[i] = f.acct.LoginFailed(context.Background(), studentF) })
	}
	wg.Wait()
	just, counted := 0, 0
	for i := range n {
		if errs[i] != nil {
			t.Fatalf("failure %d: %v", i, errs[i])
		}
		if locks[i].JustLocked {
			just++
		}
		if !locks[i].Locked() {
			counted++
		}
	}
	if just != 1 || counted != account.MaxLoginFailures-1 {
		t.Fatalf("locked %d times, %d open answers; want 1 lock after %d open failures", just, counted, account.MaxLoginFailures-1)
	}
}

func TestLoginLimitReportsDatabaseErrors(t *testing.T) {
	f := setup(t, fSchool())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := f.acct.LoginFailed(ctx, studentF); err == nil {
		t.Error("LoginFailed with a dead context: want an error")
	}
	if _, err := f.acct.LoginLocked(ctx, studentF); err == nil {
		t.Error("LoginLocked with a dead context: want an error")
	}
}
