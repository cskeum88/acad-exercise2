package account_test

import (
	"context"
	"errors"
	"regexp"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"campusmobility/internal/domain/account"
	"campusmobility/internal/port"
	"campusmobility/internal/testkit"
)

// school is a fake school login: one-time code → identity.
type school map[string]port.Identity

func (s school) LoginURL(state, _ string) string { return "/school?state=" + state }

func (s school) Authenticate(_ context.Context, code string) (port.Identity, error) {
	id, ok := s[code]
	if !ok {
		return port.Identity{}, port.ErrAuthFailed
	}
	return id, nil
}

var personIDPattern = regexp.MustCompile(`^p_[0-9a-f]{16}$`)

const ttl = 12 * time.Hour

type fixture struct {
	t     *testing.T
	acct  *account.Service
	clock *testkit.Clock
	pool  *pgxpool.Pool
}

func setup(t *testing.T, codes school) *fixture {
	t.Helper()
	pool := testkit.DB(t)
	clk := testkit.NewClock()
	return &fixture{t: t, acct: account.New(codes, pool, clk, ttl), clock: clk, pool: pool}
}

func (f *fixture) login(code string) (string, account.User) {
	f.t.Helper()
	token, u, err := f.acct.Login(context.Background(), code)
	if err != nil {
		f.t.Fatalf("login %s: %v", code, err)
	}
	return token, u
}

func (f *fixture) count(sql string, args ...any) int {
	f.t.Helper()
	var n int
	if err := f.pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		f.t.Fatalf("%s: %v", sql, err)
	}
	return n
}

// 같은 학번으로 두 번 로그인하면 같은 사람이고, 이름·구분·마지막 로그인 시각은 학교가 알려 준 대로 바뀐다.
func TestLoginKeepsOnePersonPerLoginID(t *testing.T) {
	f := setup(t, school{
		"first":  {UserID: "20260001", Name: "학생 A", Role: "student"},
		"second": {UserID: "20260001", Name: "학생 A (개명)", Role: "staff"},
	})
	ctx := context.Background()
	firstAt := f.clock.Now()
	tok1, u1 := f.login("first")
	if !personIDPattern.MatchString(u1.ID) || u1.LoginID != "20260001" || u1.Name != "학생 A" || u1.Kind != account.Student {
		t.Fatalf("first login: %+v", u1)
	}

	f.clock.Advance(time.Hour)
	tok2, u2 := f.login("second")
	if u2.ID != u1.ID {
		t.Fatalf("second login made another person: %s, first %s", u2.ID, u1.ID)
	}
	if u2.Name != "학생 A (개명)" || u2.Kind != account.Staff || tok2 == tok1 {
		t.Fatalf("second login: %+v", u2)
	}

	if n := f.count(`SELECT count(*) FROM people`); n != 1 {
		t.Fatalf("people rows = %d, want 1", n)
	}
	var name, kind string
	var created, last time.Time
	err := f.pool.QueryRow(ctx, `SELECT name, kind, created_at, last_login_at FROM people WHERE id = $1`, u1.ID).
		Scan(&name, &kind, &created, &last)
	if err != nil {
		t.Fatal(err)
	}
	if name != "학생 A (개명)" || kind != "staff" || !created.Equal(firstAt) || !last.Equal(f.clock.Now()) {
		t.Fatalf("people row: %s %s created %s last %s", name, kind, created, last)
	}

	// The session keeps only the person id; the name comes from people.
	s1, err := f.acct.Session(ctx, tok1)
	if err != nil || s1.ID != u1.ID || s1.LoginID != "20260001" || s1.Name != "학생 A (개명)" || s1.Kind != account.Staff {
		t.Fatalf("old session: %+v %v", s1, err)
	}
}

// 다른 두 사람은 세션을 나눠 갖지 않는다. 세션에는 학번이 아니라 사람 id가 남는다.
func TestSessionsBelongToOnePerson(t *testing.T) {
	f := setup(t, school{
		"a": {UserID: "20260001", Name: "학생 A", Role: "student"},
		"b": {UserID: "20260002", Name: "학생 B", Role: "student"},
	})
	ctx := context.Background()
	tokA, a := f.login("a")
	tokB, b := f.login("b")
	if a.ID == b.ID {
		t.Fatalf("two people share person id %s", a.ID)
	}
	for tok, want := range map[string]account.User{tokA: a, tokB: b} {
		got, err := f.acct.Session(ctx, tok)
		if err != nil || got != want {
			t.Fatalf("session = %+v %v, want %+v", got, err, want)
		}
	}
	if n := f.count(`SELECT count(*) FROM sessions WHERE user_id IN ($1, $2)`, a.ID, b.ID); n != 2 {
		t.Fatalf("sessions by person id = %d, want 2", n)
	}
	if n := f.count(`SELECT count(*) FROM sessions WHERE user_id IN ('20260001', '20260002')`); n != 0 {
		t.Fatalf("sessions keyed by 학번: %d", n)
	}

	if err := f.acct.Logout(ctx, tokA); err != nil {
		t.Fatal(err)
	}
	if _, err := f.acct.Session(ctx, tokA); !errors.Is(err, account.ErrUnauthenticated) {
		t.Fatalf("after logout: %v", err)
	}
	if got, err := f.acct.Session(ctx, tokB); err != nil || got.ID != b.ID {
		t.Fatalf("B's session after A's logout: %+v %v", got, err)
	}
	for _, tok := range []string{"", "forged"} {
		if _, err := f.acct.Session(ctx, tok); !errors.Is(err, account.ErrUnauthenticated) {
			t.Fatalf("token %q: %v", tok, err)
		}
	}
	f.clock.Advance(ttl)
	if _, err := f.acct.Session(ctx, tokB); !errors.Is(err, account.ErrUnauthenticated) {
		t.Fatalf("expired session: %v", err)
	}
}

// 학교가 확인하지 못했거나 학번·이름·구분이 빠진 결과로는 사람도 세션도 만들지 않는다.
func TestLoginRejects(t *testing.T) {
	f := setup(t, school{
		"no-name":  {UserID: "20260001", Role: "student"},
		"no-id":    {Name: "학생 A", Role: "student"},
		"bad-role": {UserID: "20260001", Name: "학생 A", Role: "visitor"},
	})
	for _, code := range []string{"", "unknown", "no-name", "no-id", "bad-role"} {
		if _, _, err := f.acct.Login(context.Background(), code); !errors.Is(err, account.ErrUnauthenticated) {
			t.Fatalf("code %q: %v", code, err)
		}
	}
	if n := f.count(`SELECT (SELECT count(*) FROM people) + (SELECT count(*) FROM sessions)`); n != 0 {
		t.Fatalf("rejected logins left %d rows", n)
	}
}

// 테스트용 헤더의 학번도 계정 모듈을 거쳐 사람 id가 된다. 학교가 알려 준 이름은 덮어쓰지 않는다.
func TestDevLogin(t *testing.T) {
	f := setup(t, school{"e": {UserID: "S2026001", Name: "교직원 E", Role: "staff"}})
	ctx := context.Background()

	s1, err := f.acct.DevLogin(ctx, "S2026001")
	if err != nil || !personIDPattern.MatchString(s1.ID) || s1.Kind != account.Staff || s1.Name != "S2026001" {
		t.Fatalf("first dev login: %+v %v", s1, err)
	}
	st, err := f.acct.DevLogin(ctx, "20260001")
	if err != nil || st.Kind != account.Student || st.ID == s1.ID {
		t.Fatalf("student dev login: %+v %v", st, err)
	}
	_, viaSchool := f.login("e")
	again, err := f.acct.DevLogin(ctx, "S2026001")
	if err != nil || again.ID != s1.ID || viaSchool.ID != s1.ID || again.Name != "교직원 E" {
		t.Fatalf("dev login after school login: %+v (school %+v) %v", again, viaSchool, err)
	}
	if _, err := f.acct.DevLogin(ctx, ""); !errors.Is(err, account.ErrUnauthenticated) {
		t.Fatalf("empty header: %v", err)
	}
}

// 개인정보 파기 (F38): 학번·이름만 지우고 사람 행과 id는 남긴다. 세션은 끝난다.
func TestErase(t *testing.T) {
	f := setup(t, school{
		"a":     {UserID: "20260001", Name: "학생 A", Role: "student"},
		"again": {UserID: "20260001", Name: "학생 A", Role: "student"},
	})
	ctx := context.Background()
	tok, a := f.login("a")
	f.clock.Advance(time.Hour)
	erasedAt := f.clock.Now()
	if err := f.acct.Erase(ctx, a.ID); err != nil {
		t.Fatal(err)
	}

	var loginID, name *string
	var kind string
	var erased *time.Time
	err := f.pool.QueryRow(ctx, `SELECT login_id, name, kind, erased_at FROM people WHERE id = $1`, a.ID).
		Scan(&loginID, &name, &kind, &erased)
	if err != nil {
		t.Fatal(err)
	}
	if loginID != nil || name != nil || kind != "student" || erased == nil || !erased.Equal(erasedAt) {
		t.Fatalf("erased row: login %v name %v kind %s erased %v", loginID, name, kind, erased)
	}
	if _, err := f.acct.Session(ctx, tok); !errors.Is(err, account.ErrUnauthenticated) {
		t.Fatalf("session after erase: %v", err)
	}
	if n := f.count(`SELECT count(*) FROM sessions WHERE user_id = $1`, a.ID); n != 0 {
		t.Fatalf("sessions left: %d", n)
	}

	// Erasing again keeps the first time.
	f.clock.Advance(time.Hour)
	if err := f.acct.Erase(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.pool.QueryRow(ctx, `SELECT erased_at FROM people WHERE id = $1`, a.ID).Scan(&erased); err != nil || !erased.Equal(erasedAt) {
		t.Fatalf("erased again: %v %v", erased, err)
	}
	if err := f.acct.Erase(ctx, "p_0000000000000000"); !errors.Is(err, account.ErrPersonNotFound) {
		t.Fatalf("unknown person: %v", err)
	}

	// The same 학번 logging in later is a new person, not linked to the erased one.
	_, back := f.login("again")
	if back.ID == a.ID || back.LoginID != "20260001" {
		t.Fatalf("login after erase: %+v", back)
	}
	if n := f.count(`SELECT count(*) FROM people WHERE login_id = '20260001'`); n != 1 {
		t.Fatalf("people with the 학번: %d", n)
	}
}

// 재예약 제한: 같은 사람이 같은 자전거의 이용 건을 취소·만료했으면 끝난 시각부터 5분간 막는다.
// 4분 59.999초까지 막고 다시 예약할 수 있는 시각을 알려 주며, 5분 0초부터 된다.
// 다른 자전거, 다른 사람, 취소·만료가 아니게 끝난 이용 건은 막지 않는다.
func TestReservationLimit(t *testing.T) {
	f := setup(t, school{})
	ctx := context.Background()
	a, err := f.acct.DevLogin(ctx, "20260001")
	if err != nil {
		t.Fatal(err)
	}
	b, err := f.acct.DevLogin(ctx, "20260002")
	if err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := f.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec(`INSERT INTO bikes (id, name, map_x, map_y, battery_percent) VALUES ('B001', 'a', 0, 0, 90), ('B002', 'b', 0, 0, 90)`)
	ended := f.clock.Now()
	insert := `INSERT INTO rentals (id, user_id, bike_id, state, prepay_krw, fee_rule_version, created_at, payment_deadline, updated_at, ended_at, end_reason)
		VALUES ($1, $2, $3, $4, 1000, 1, $5, $5, $5, $6, $7)`
	exec(insert, "r1", a.ID, "B001", "cancelled", ended.Add(-time.Minute), ended, "hold_expired")
	exec(insert, "r2", a.ID, "B002", "settled", ended.Add(-time.Minute), nil, nil) // 타고 반납한 건은 막지 않는다

	limit := func(person, bike string, at time.Time) account.Limit {
		t.Helper()
		l, err := f.acct.ReservationLimit(ctx, person, bike, at)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	retry := ended.Add(account.ReserveCooldown)
	if l := limit(a.ID, "B001", retry.Add(-time.Millisecond)); l.Allowed || !l.RetryAt.Equal(retry) {
		t.Fatalf("at 4:59.999: %+v, want refused until %s", l, retry)
	}
	if l := limit(a.ID, "B001", ended); l.Allowed {
		t.Fatalf("right after the end: %+v", l)
	}
	if l := limit(a.ID, "B001", retry); !l.Allowed {
		t.Fatalf("at 5:00: %+v", l)
	}
	if l := limit(a.ID, "B002", ended); !l.Allowed {
		t.Fatalf("another bike: %+v", l)
	}
	if l := limit(b.ID, "B001", ended); !l.Allowed {
		t.Fatalf("another person: %+v", l)
	}

	// 여러 번 끝냈으면 가장 나중에 끝난 것이 기준이다.
	exec(insert, "r3", a.ID, "B001", "cancelled", ended, ended.Add(2*time.Minute), "cancelled_by_user")
	if l := limit(a.ID, "B001", retry); l.Allowed || !l.RetryAt.Equal(retry.Add(2*time.Minute)) {
		t.Fatalf("latest end: %+v", l)
	}
	if account.ReserveCooldown != 5*time.Minute {
		t.Fatalf("cooldown %s, want 5m", account.ReserveCooldown)
	}
}

// 미수금이 있으면 어느 자전거든 막고, 내면 바로 풀린다 (F36). 다른 사람과 미수금이 아닌 건은 막지 않는다.
func TestUnpaidFareBlocksEveryBike(t *testing.T) {
	f := setup(t, school{})
	ctx := context.Background()
	a, err := f.acct.DevLogin(ctx, "20260001")
	if err != nil {
		t.Fatal(err)
	}
	b, err := f.acct.DevLogin(ctx, "20260002")
	if err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := f.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	now := f.clock.Now()
	exec(`INSERT INTO bikes (id, name, map_x, map_y, battery_percent) VALUES ('B001', 'a', 0, 0, 90), ('B002', 'b', 0, 0, 90)`)
	exec(`INSERT INTO rentals (id, user_id, bike_id, state, prepay_krw, fee_rule_version, created_at, payment_deadline, updated_at)
		VALUES ('r1', $1, 'B001', 'returning', 1000, 1, $2, $2, $2)`, a.ID, now)
	check := func(when, person, bike string, want account.Limit) {
		t.Helper()
		got, err := f.acct.ReservationLimit(ctx, person, bike, now)
		if err != nil || got != want {
			t.Fatalf("%s: %+v %v, want %+v", when, got, err, want)
		}
	}
	check("the fare is not known yet", a.ID, "B002", account.Limit{Allowed: true})
	exec(`UPDATE rentals SET state = 'due' WHERE id = 'r1'`)
	check("owing, the same bike", a.ID, "B001", account.Limit{UnpaidFare: true})
	check("owing, another bike", a.ID, "B002", account.Limit{UnpaidFare: true})
	check("another person", b.ID, "B001", account.Limit{Allowed: true})
	exec(`UPDATE rentals SET state = 'settled' WHERE id = 'r1'`)
	check("paid", a.ID, "B001", account.Limit{Allowed: true})
}

// 관리자 이력 조회 (F23): 학번·교번으로 사람 번호를 찾는다. 앞뒤 빈칸은 보지 않고, 파기한 사람은 찾지 못한다.
func TestPersonID(t *testing.T) {
	f := setup(t, school{
		"a": {UserID: "20260001", Name: "학생 A", Role: "student"},
		"s": {UserID: "S2026001", Name: "교직원 E", Role: "staff"},
	})
	ctx := context.Background()
	_, a := f.login("a")
	_, s := f.login("s")
	for loginID, want := range map[string]string{
		"20260001": a.ID, " 20260001\n": a.ID, "S2026001": s.ID,
		"": "", "  ": "", "2026000": "", "20260001 x": "", "s2026001": "", "학생 A": "", a.ID: "",
	} {
		got, err := f.acct.PersonID(ctx, loginID)
		if got != want || (want == "") != errors.Is(err, account.ErrPersonNotFound) || (want != "" && err != nil) {
			t.Errorf("PersonID(%q) = %q %v, want %q", loginID, got, err, want)
		}
	}

	if err := f.acct.Erase(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	if got, err := f.acct.PersonID(ctx, "20260001"); got != "" || !errors.Is(err, account.ErrPersonNotFound) {
		t.Fatalf("after the erasure: %q %v", got, err)
	}
	_, again := f.login("a") // the same 학번 is a new person from now on
	if got, err := f.acct.PersonID(ctx, "20260001"); err != nil || got != again.ID || got == a.ID {
		t.Fatalf("a new person: %q %v", got, err)
	}
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := f.acct.PersonID(stopped, "20260001"); err == nil || errors.Is(err, account.ErrPersonNotFound) {
		t.Fatalf("without the database: %v, must not look like nobody", err)
	}
}

// 사람 번호로 누구인지 본다. 개인정보를 파기했으면 구분만 남는다 (F38).
func TestPerson(t *testing.T) {
	f := setup(t, school{"s": {UserID: "S2026001", Name: "교직원 E", Role: "staff"}})
	ctx := context.Background()
	_, s := f.login("s")
	got, erased, err := f.acct.Person(ctx, s.ID)
	if err != nil || erased || got != (account.User{ID: s.ID, LoginID: "S2026001", Name: "교직원 E", Kind: account.Staff}) {
		t.Fatalf("person %+v erased %v %v", got, erased, err)
	}
	if err := f.acct.Erase(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	got, erased, err = f.acct.Person(ctx, s.ID)
	if err != nil || !erased || got != (account.User{ID: s.ID, Kind: account.Staff}) {
		t.Fatalf("erased person %+v erased %v %v", got, erased, err)
	}
	for _, id := range []string{"", "p_0000000000000000", "S2026001"} {
		if got, erased, err := f.acct.Person(ctx, id); got != (account.User{}) || erased || !errors.Is(err, account.ErrPersonNotFound) {
			t.Errorf("Person(%q) = %+v %v %v", id, got, erased, err)
		}
	}
}
