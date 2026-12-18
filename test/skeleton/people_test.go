package skeleton_test

// 1단계 기반: 개인정보와 거래 기록을 나눠 저장한다 (AD-CON006, AD-CON008, F38).
// 학번·이름은 people에만 있고, 이용 건·원장·세션은 뜻 없는 사람 id만 갖는다.

import (
	"bytes"
	"context"
	"net/http"
	"net/url"
	"regexp"
	"testing"
	"time"

	"campusmobility/internal/adapter/pg"
	"campusmobility/internal/domain/account"
	"campusmobility/internal/entry/public"
	"campusmobility/internal/wiring"
)

var personIDPattern = regexp.MustCompile(`^p_[0-9a-f]{16}$`)

// accounts is a second account module on the same database, for setting up
// people and for the destruction rule that no API exposes yet (F38, Phase 2).
func (e *env) accounts() *account.Service {
	return account.New(nil, e.pool, e.clock, time.Hour)
}

// person returns the person id for a 학번·교번, creating the person if needed.
func (e *env) person(loginID string) string {
	e.t.Helper()
	u, err := e.accounts().DevLogin(context.Background(), loginID)
	if err != nil {
		e.t.Fatalf("person %s: %v", loginID, err)
	}
	return u.ID
}

// rentalPerson reads rentals.user_id straight from the database.
func (e *env) rentalPerson(rentalID string) string {
	e.t.Helper()
	var id string
	if err := e.pool.QueryRow(context.Background(), `SELECT user_id FROM rentals WHERE id = $1`, rentalID).Scan(&id); err != nil {
		e.t.Fatalf("rental %s: %v", rentalID, err)
	}
	return id
}

// mentions counts the rows of a table whose text contains s.
func (e *env) mentions(table, s string) int {
	e.t.Helper()
	var n int
	err := e.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM `+table+` t WHERE row_to_json(t)::text LIKE '%' || $1 || '%'`, s).Scan(&n)
	if err != nil {
		e.t.Fatalf("%s: %v", table, err)
	}
	return n
}

func (b *browser) session() string {
	b.t.Helper()
	base, _ := url.Parse(b.base)
	for _, c := range b.client.Jar.Cookies(base) {
		if c.Name == public.SessionCookie {
			return c.Value
		}
	}
	b.t.Fatal("no session cookie")
	return ""
}

// 학교 로그인 → 예약 → 결제: 이용 건·원장·세션에는 학번 대신 사람 id가 남고,
// 화면에는 학번만 보이며 사람 id는 서버 밖으로 나가지 않는다.
func TestTransactionRecordsHoldPersonID(t *testing.T) {
	e := newEnvWith(t, func(c *wiring.Config) { c.AllowDevHeader = false })
	c := newBrowser(t, e)
	c.login("20260003", demoPassword)
	asC := map[string]string{"Cookie": public.SessionCookie + "=" + c.session()}
	s := newBrowser(t, e)
	s.login("S2026001", demoPassword)
	asS := map[string]string{"Cookie": public.SessionCookie + "=" + s.session()}

	me := e.call("", "GET", "/api/v1/me", nil, asC)
	expect(t, me, http.StatusOK, "")
	if m := decode[public.Me](t, me); m.UserId != "20260003" || m.Name != "학생 C" {
		t.Fatalf("me: %+v", m)
	}
	if m := decode[public.Me](t, e.call("", "GET", "/api/v1/me", nil, asS)); m.UserId != "S2026001" || m.Name != "교직원 E" {
		t.Fatalf("staff me: %+v", m)
	}

	res := e.call("", "POST", "/api/v1/rentals", public.CreateRentalRequest{BikeId: "B004"}, asC)
	expect(t, res, http.StatusCreated, "")
	r := decode[public.Rental](t, res)
	paid := e.call("", "POST", "/api/v1/rentals/"+r.Id+"/payment", public.ConfirmPaymentRequest{AuthToken: pg.MockAuthOK}, asC)
	expect(t, paid, http.StatusOK, "")
	if n, _ := e.ledgerCount(r.Id); n != 1 {
		t.Fatalf("ledger entries = %d", n)
	}

	pid := e.rentalPerson(r.Id)
	if !personIDPattern.MatchString(pid) {
		t.Fatalf("rentals.user_id = %q, want an opaque person id", pid)
	}
	var loginID, name, kind string
	if err := e.pool.QueryRow(context.Background(),
		`SELECT login_id, name, kind FROM people WHERE id = $1`, pid).Scan(&loginID, &name, &kind); err != nil {
		t.Fatal(err)
	}
	if loginID != "20260003" || name != "학생 C" || kind != "student" {
		t.Fatalf("people: %s %s %s", loginID, name, kind)
	}
	var staffKind string
	if err := e.pool.QueryRow(context.Background(),
		`SELECT kind FROM people WHERE login_id = 'S2026001'`).Scan(&staffKind); err != nil || staffKind != "staff" {
		t.Fatalf("staff kind: %q %v", staffKind, err)
	}

	// No transaction record or session holds the 학번 or the name.
	for _, table := range []string{"rentals", "ledger_entries", "sessions"} {
		for _, personal := range []string{"20260003", "학생 C", "S2026001"} {
			if n := e.mentions(table, personal); n != 0 {
				t.Fatalf("%s has %d rows with %q", table, n, personal)
			}
		}
	}
	// The two people each have their own session, by person id.
	if n := e.mentions("sessions", pid); n != 1 {
		t.Fatalf("sessions of %s = %d, want 1", pid, n)
	}
	// The person id never leaves the server.
	for _, body := range [][]byte{me.body, res.body, paid.body, e.call("", "GET", "/api/v1/rentals/current", nil, asC).body} {
		if bytes.Contains(body, []byte(pid)) {
			t.Fatalf("response carries the person id: %s", body)
		}
	}
	// The other person does not see C's rental.
	expect(t, e.call("", "GET", "/api/v1/rentals/"+r.Id, nil, asS), http.StatusNotFound, "RENTAL_NOT_FOUND")
}

// 개인정보를 파기해도 거래 기록(이용 건, 원장)은 한 글자도 바뀌지 않는다 (F38, AD-CON008).
func TestEraseKeepsTransactionRecords(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	r := e.ride(userA, "B003")
	e.clock.Advance(12 * time.Minute)
	if err := e.app.MockVendor.Lock("B003"); err != nil {
		t.Fatal(err)
	}
	eventually(t, 5*time.Second, "settled", func() bool { return e.rental(userA, r.Id).State == public.Settled })
	e.app.MockVendor.Wait()

	pid := e.rentalPerson(r.Id)
	snapshot := func() string {
		var rental, ledger string
		err := e.pool.QueryRow(ctx, `SELECT
			(SELECT row_to_json(r)::text FROM rentals r WHERE id = $1),
			(SELECT coalesce(json_agg(l ORDER BY l.id)::text, '[]') FROM ledger_entries l WHERE rental_id = $1)`,
			r.Id).Scan(&rental, &ledger)
		if err != nil {
			t.Fatal(err)
		}
		return rental + "\n" + ledger
	}
	before := snapshot()
	if n, sum := e.ledgerCount(r.Id); n != 1 || sum != 1000 {
		t.Fatalf("ledger before: %d entries, %d won", n, sum)
	}

	e.clock.Advance(time.Hour)
	if err := e.accounts().Erase(ctx, pid); err != nil {
		t.Fatal(err)
	}
	if after := snapshot(); after != before {
		t.Fatalf("transaction records changed:\nbefore %s\nafter  %s", before, after)
	}
	var personal int
	if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM people
		WHERE id = $1 AND (login_id IS NOT NULL OR name IS NOT NULL OR erased_at IS NULL)`, pid).Scan(&personal); err != nil || personal != 0 {
		t.Fatalf("personal data left: %d %v", personal, err)
	}
	// Deleting the person instead of erasing is refused while records point at it.
	if _, err := e.pool.Exec(ctx, `DELETE FROM people WHERE id = $1`, pid); err == nil {
		t.Fatal("deleting a person with transaction records was allowed")
	}

	// The 학번 now belongs to a new person, who is not linked to the old records.
	if again := e.person(userA); again == pid {
		t.Fatal("erased person came back")
	}
	expect(t, e.call(userA, "GET", "/api/v1/rentals/"+r.Id, nil, nil), http.StatusNotFound, "RENTAL_NOT_FOUND")
}
