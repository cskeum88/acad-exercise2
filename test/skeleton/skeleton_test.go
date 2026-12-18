// Package skeleton_test checks the Walking Skeleton completion criteria
// (docs/implementation-plan.md 1장) through the real HTTP handler, the real
// modules and a real PostgreSQL schema, with mock adapters only.
package skeleton_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"campusmobility/internal/adapter/pg"
	"campusmobility/internal/domain/rental"
	"campusmobility/internal/entry/public"
	"campusmobility/internal/shared/hooksig"
	"campusmobility/internal/testkit"
	"campusmobility/internal/wiring"
)

const (
	userA        = "20260001"
	userB        = "20260002"
	demoPassword = "test-demo-password"
)

// pgHookSecret signs PG notices in tests.
var pgHookSecret = bytes.Repeat([]byte("g"), 32)

type env struct {
	t      *testing.T
	app    *wiring.App
	srv    *httptest.Server
	clock  *testkit.Clock
	pool   *pgxpool.Pool
	secret []byte
}

func newEnv(t *testing.T) *env {
	t.Helper()
	return newEnvWith(t, nil)
}

// newEnvWith lets a test change the configuration before the app is built.
func newEnvWith(t *testing.T, change func(*wiring.Config)) *env {
	t.Helper()
	pool := testkit.DB(t)
	if err := wiring.SeedDevBikes(context.Background(), pool); err != nil {
		t.Fatalf("seed: %v", err)
	}
	return startApp(t, pool, testkit.NewClock(), change)
}

// startApp builds the app on a database and clock and serves it.
func startApp(t *testing.T, pool *pgxpool.Pool, clk *testkit.Clock, change func(*wiring.Config)) *env {
	t.Helper()
	ctx := context.Background()
	cfg := wiring.DefaultConfig()
	cfg.VendorHookSecret = bytes.Repeat([]byte("s"), 32)
	cfg.PGHookSecret = pgHookSecret
	cfg.VendorNotifyDelay = 20 * time.Millisecond
	cfg.WebFiles = fstest.MapFS{"index.html": {Data: []byte("<html>screen</html>")}}
	cfg.DemoPassword = demoPassword
	cfg.AllowDevHeader = true
	if change != nil {
		change(&cfg)
	}
	app, err := wiring.Build(ctx, pool, clk, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	srv := httptest.NewServer(app.Handler)
	app.MockVendor.SetNotifyURL(srv.URL + "/hooks/vendor")
	t.Cleanup(func() {
		app.MockVendor.Wait()
		srv.Close()
	})
	return &env{t: t, app: app, srv: srv, clock: clk, pool: pool, secret: cfg.VendorHookSecret}
}

type resp struct {
	status int
	header http.Header
	body   []byte
}

func (e *env) call(user, method, path string, body any, header map[string]string) resp {
	e.t.Helper()
	var rd io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		rd = bytes.NewReader(raw)
	}
	req, _ := http.NewRequest(method, e.srv.URL+path, rd)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if user != "" {
		req.Header.Set(public.DevUserHeader, user)
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	return resp{status: res.StatusCode, header: res.Header, body: raw}
}

func decode[T any](t *testing.T, r resp) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(r.body, &v); err != nil {
		t.Fatalf("decode %T from %d %s: %v", v, r.status, r.body, err)
	}
	return v
}

func expect(t *testing.T, r resp, status int, code string) {
	t.Helper()
	if r.status != status {
		t.Fatalf("status = %d, want %d (body %s)", r.status, status, r.body)
	}
	if code != "" {
		if got := decode[public.Error](t, r).Code; got != code {
			t.Fatalf("code = %s, want %s", got, code)
		}
	}
}

func (e *env) reserve(user, bike string) public.Rental {
	e.t.Helper()
	r := e.call(user, "POST", "/api/v1/rentals", public.CreateRentalRequest{BikeId: bike}, nil)
	expect(e.t, r, http.StatusCreated, "")
	return decode[public.Rental](e.t, r)
}

func (e *env) pay(user, id, token string) resp {
	return e.call(user, "POST", "/api/v1/rentals/"+id+"/payment", public.ConfirmPaymentRequest{AuthToken: token}, nil)
}

func (e *env) unlock(user, id, bike string) resp {
	return e.call(user, "POST", "/api/v1/rentals/"+id+"/unlock", public.UnlockRequest{BikeId: bike}, nil)
}

func (e *env) state(id string) rental.State {
	e.t.Helper()
	r, err := e.app.Rentals.RentalForTest(context.Background(), id)
	if err != nil {
		e.t.Fatalf("load rental: %v", err)
	}
	return r.State
}

func (e *env) ledgerCount(id string) (count int, sum int64) {
	e.t.Helper()
	err := e.pool.QueryRow(context.Background(),
		`SELECT count(*), coalesce(sum(amount_krw), 0) FROM ledger_entries WHERE rental_id = $1`, id).Scan(&count, &sum)
	if err != nil {
		e.t.Fatalf("ledger: %v", err)
	}
	return count, sum
}

func available(t *testing.T, list public.BikeList, id string) bool {
	t.Helper()
	for _, b := range list.Bikes {
		if b.Id == id {
			return b.Available
		}
	}
	t.Fatalf("bike %s not in list", id)
	return false
}

// eventually polls cond every 50ms until it holds or the limit passes.
func eventually(t *testing.T, limit time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("not within %s: %s", limit, what)
}

// 완료 기준 1·2: 시나리오 A를 두 이용자로 완주하고, 다른 화면에서 5초 안에 사라진다.
func TestScenarioA(t *testing.T) {
	e := newEnv(t)

	before := e.call(userB, "GET", "/api/v1/bikes", nil, nil)
	expect(t, before, http.StatusOK, "")
	if !available(t, decode[public.BikeList](t, before), "B001") {
		t.Fatal("B001 should be available before the reservation")
	}
	oldETag := before.header.Get("ETag")

	r := e.reserve(userA, "B001")
	if r.State != public.PaymentPending || r.Checkout == nil || r.Checkout.AmountKrw != 1000 || r.Checkout.OrderId != r.Id {
		t.Fatalf("unexpected reservation: %+v", r)
	}
	if want := e.clock.Now().Add(3 * time.Minute); !r.PaymentDeadline.Equal(want) {
		t.Fatalf("payment deadline = %s, want %s", r.PaymentDeadline, want)
	}

	eventually(t, 5*time.Second, "B001 disappears from user B's list", func() bool {
		res := e.call(userB, "GET", "/api/v1/bikes", nil, map[string]string{"If-None-Match": oldETag})
		return res.status == http.StatusOK && !available(t, decode[public.BikeList](t, res), "B001")
	})

	paid := e.pay(userA, r.Id, pg.MockAuthOK)
	expect(t, paid, http.StatusOK, "")
	if got := decode[public.Rental](t, paid); got.State != public.Reserved || got.ReservedUntil == nil {
		t.Fatalf("after payment: %+v", got)
	}

	un := e.unlock(userA, r.Id, "B001")
	expect(t, un, http.StatusAccepted, "")
	if got := decode[public.Rental](t, un); got.State != public.Unlocking {
		t.Fatalf("after unlock request: %+v", got)
	}

	eventually(t, 5*time.Second, "rental becomes in_use by the manufacturer notice", func() bool {
		cur := e.call(userA, "GET", "/api/v1/rentals/current", nil, nil)
		return cur.status == http.StatusOK && decode[public.Rental](t, cur).State == public.InUse
	})

	if n, sum := e.ledgerCount(r.Id); n != 1 || sum != 1000 {
		t.Fatalf("ledger = %d entries, %d won; want 1 entry, 1000 won", n, sum)
	}
	expect(t, e.call(userB, "POST", "/api/v1/rentals", public.CreateRentalRequest{BikeId: "B001"}, nil), http.StatusConflict, "BIKE_TAKEN")
	expect(t, e.call(userB, "GET", "/api/v1/rentals/current", nil, nil), http.StatusNoContent, "")

	// 완료 기준 6: 화면과 API가 같은 실행 파일(같은 핸들러)에서 나온다.
	if screen := e.call("", "GET", "/", nil, nil); screen.status != http.StatusOK || !bytes.Contains(screen.body, []byte("screen")) {
		t.Fatalf("screen: %d %s", screen.status, screen.body)
	}

	latest := e.call(userB, "GET", "/api/v1/bikes", nil, nil)
	expect(t, e.call(userB, "GET", "/api/v1/bikes", nil, map[string]string{"If-None-Match": latest.header.Get("ETag")}), http.StatusNotModified, "")
}

// 완료 기준 3: 같은 자전거를 동시에 예약하면 한 명만 성공한다 (AD-I001).
func TestConcurrentReservations(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()

	t.Run("same bike, many people", func(t *testing.T) {
		const n = 100
		logins, people := make([]string, n), make([]string, n)
		for i := range n {
			logins[i] = fmt.Sprintf("2027%04d", i)
			people[i] = e.person(logins[i])
		}
		errs := make([]error, n)
		start := make(chan struct{})
		var ready, done sync.WaitGroup
		for i := range n {
			ready.Add(1)
			done.Go(func() {
				ready.Done()
				<-start // all 100 are waiting here before the first one reserves
				_, errs[i] = e.app.Rentals.Reserve(ctx, people[i], "B002")
			})
		}
		ready.Wait()
		close(start)
		done.Wait()
		ok, taken, winner := 0, 0, ""
		for i, err := range errs {
			switch {
			case err == nil:
				ok++
				winner = logins[i]
			case errors.Is(err, rental.ErrBikeTaken):
				taken++
			default:
				t.Fatalf("unexpected error: %v", err)
			}
		}
		if ok != 1 || taken != n-1 {
			t.Fatalf("success=%d taken=%d, want 1 and %d", ok, taken, n-1)
		}

		// The 99 refused people left nothing behind: one rental, and no money
		// anywhere until its person pays. Nobody else uses the ledger or the PG here.
		type effects struct{ rentals, active, ledgerRows, ledgerWon, pgTransactions int }
		read := func() (got effects) {
			t.Helper()
			if err := e.pool.QueryRow(ctx, `
				SELECT count(*), count(*) FILTER (WHERE state IN ('payment_pending', 'reserved', 'unlocking', 'in_use')),
				       (SELECT count(*) FROM ledger_entries), (SELECT coalesce(sum(amount_krw), 0) FROM ledger_entries)
				FROM rentals WHERE bike_id = 'B002'`).Scan(&got.rentals, &got.active, &got.ledgerRows, &got.ledgerWon); err != nil {
				t.Fatal(err)
			}
			txs, err := e.app.MockPG.ListTransactions(ctx, time.Time{}, e.clock.Now().Add(time.Hour))
			if err != nil {
				t.Fatal(err)
			}
			got.pgTransactions = len(txs)
			return got
		}
		if got, want := read(), (effects{rentals: 1, active: 1}); got != want {
			t.Fatalf("after reserving: %+v, want %+v", got, want)
		}
		cur := e.call(winner, "GET", "/api/v1/rentals/current", nil, nil)
		expect(t, cur, http.StatusOK, "")
		expect(t, e.pay(winner, decode[public.Rental](t, cur).Id, pg.MockAuthOK), http.StatusOK, "")
		if got, want := read(), (effects{rentals: 1, active: 1, ledgerRows: 1, ledgerWon: 1000, pgTransactions: 1}); got != want {
			t.Fatalf("after paying: %+v, want %+v", got, want)
		}
	})

	t.Run("same person, many bikes", func(t *testing.T) {
		bikes := []string{"B003", "B004", "B005", "B006", "B007"}
		person := e.person("20279999")
		errs := make([]error, len(bikes))
		var wg sync.WaitGroup
		for i, b := range bikes {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, errs[i] = e.app.Rentals.Reserve(ctx, person, b)
			}()
		}
		wg.Wait()
		ok := 0
		for _, err := range errs {
			if err == nil {
				ok++
			} else if !errors.Is(err, rental.ErrAlreadyRenting) {
				t.Fatalf("unexpected error: %v", err)
			}
		}
		if ok != 1 {
			t.Fatalf("success=%d, want 1", ok)
		}
	})
}

// 완료 기준 4: 서명이 틀린 통보는 거부되고 상태가 바뀌지 않는다 (AD-S001).
func TestVendorNoticeSignature(t *testing.T) {
	e := newEnv(t)
	r := e.reserve(userA, "B003")
	expect(t, e.pay(userA, r.Id, pg.MockAuthOK), http.StatusOK, "")

	body, _ := json.Marshal(map[string]string{"bikeId": "B003", "requestId": r.Id, "event": "unlocked"})
	other, _ := json.Marshal(map[string]string{"bikeId": "B004", "requestId": r.Id, "event": "unlocked"})
	now := e.clock.Now()
	cases := map[string]string{
		"wrong secret":     hooksig.Sign(bytes.Repeat([]byte("x"), 32), now, body),
		"tampered body":    hooksig.Sign(e.secret, now, other),
		"old timestamp":    hooksig.Sign(e.secret, now.Add(-10*time.Minute), body),
		"malformed header": "v1=deadbeef",
		"missing header":   "",
	}
	for name, sig := range cases {
		t.Run(name, func(t *testing.T) {
			req, _ := http.NewRequest("POST", e.srv.URL+"/hooks/vendor", bytes.NewReader(body))
			if sig != "" {
				req.Header.Set(hooksig.Header, sig)
			}
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			if res.StatusCode != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401", res.StatusCode)
			}
			if got := e.state(r.Id); got != rental.Reserved {
				t.Fatalf("state changed to %s", got)
			}
		})
	}

	t.Run("valid signature is re-checked, not trusted", func(t *testing.T) {
		// The notice is genuine, but the rental never asked for an unlock: nothing changes.
		req, _ := http.NewRequest("POST", e.srv.URL+"/hooks/vendor", bytes.NewReader(body))
		req.Header.Set(hooksig.Header, hooksig.Sign(e.secret, now, body))
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("status = %d, want 200", res.StatusCode)
		}
		if got := e.state(r.Id); got != rental.Reserved {
			t.Fatalf("state changed to %s", got)
		}
	})
}

// 완료 기준 5: 통보가 끊겨도 주기 작업이 조회해 이용 중이 된다 (AD-I002 쪽 흐름).
func TestUnlockNoticeLost(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.app.MockVendor.DropNotifications(true)

	r := e.reserve(userA, "B005")
	expect(t, e.pay(userA, r.Id, pg.MockAuthOK), http.StatusOK, "")
	expect(t, e.unlock(userA, r.Id, "B005"), http.StatusAccepted, "")

	if err := e.app.Rentals.CheckDue(ctx); err != nil {
		t.Fatal(err)
	}
	if got := e.state(r.Id); got != rental.Unlocking {
		t.Fatalf("checked before 3 seconds: state %s", got)
	}
	e.clock.Advance(3 * time.Second)
	if err := e.app.Rentals.CheckDue(ctx); err != nil {
		t.Fatal(err)
	}
	if got := e.state(r.Id); got != rental.InUse {
		t.Fatalf("state = %s, want in_use", got)
	}
}

// AD-I002: 승인 응답이 끊겨도 조회로 확인하고, 원장은 한 번만 기록한다.
func TestApproveResponseLost(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.app.MockPG.SetLoseNextApproveResponse(true)

	r := e.reserve(userA, "B006")
	res := e.pay(userA, r.Id, pg.MockAuthOK)
	expect(t, res, http.StatusAccepted, "")
	if n, _ := e.ledgerCount(r.Id); n != 0 {
		t.Fatalf("ledger written before the result was known: %d", n)
	}

	e.clock.Advance(3 * time.Second)
	for range 2 { // running the check twice must not double the ledger
		if err := e.app.Rentals.CheckDue(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if got := e.state(r.Id); got != rental.Reserved {
		t.Fatalf("state = %s, want reserved", got)
	}
	expect(t, e.pay(userA, r.Id, pg.MockAuthOK), http.StatusOK, "") // retry from the screen
	if n, sum := e.ledgerCount(r.Id); n != 1 || sum != 1000 {
		t.Fatalf("ledger = %d entries, %d won; want 1, 1000", n, sum)
	}
}

func TestPaymentRules(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()

	t.Run("declined card leaves the rental waiting", func(t *testing.T) {
		r := e.reserve(userA, "B007")
		expect(t, e.pay(userA, r.Id, pg.MockAuthDecline), http.StatusPaymentRequired, "PAYMENT_DECLINED")
		e.clock.Advance(3 * time.Second)
		if err := e.app.Rentals.CheckDue(ctx); err != nil {
			t.Fatal(err)
		}
		if got := e.state(r.Id); got != rental.PaymentPending {
			t.Fatalf("state = %s", got)
		}
		if n, _ := e.ledgerCount(r.Id); n != 0 {
			t.Fatalf("ledger written for a declined payment")
		}
	})

	t.Run("no approval request after 3 minutes", func(t *testing.T) {
		r := e.reserve(userB, "B008")
		e.clock.Advance(3*time.Minute + time.Second)
		expect(t, e.pay(userB, r.Id, pg.MockAuthOK), http.StatusGone, "PAYMENT_DEADLINE_PASSED")
		if info, _ := e.app.MockPG.Get(ctx, r.Id); info.State != "none" {
			t.Fatalf("PG was asked to approve after the deadline: %s", info.State)
		}
	})
}

func TestRequestRules(t *testing.T) {
	e := newEnv(t)
	r := e.reserve(userA, "B009")

	expect(t, e.call("", "POST", "/api/v1/rentals", public.CreateRentalRequest{BikeId: "B010"}, nil), http.StatusUnauthorized, "UNAUTHENTICATED")
	expect(t, e.call("", "GET", "/api/v1/rentals/current", nil, map[string]string{"Cookie": public.SessionCookie + "=forged"}), http.StatusUnauthorized, "UNAUTHENTICATED")
	expect(t, e.pay(userB, r.Id, pg.MockAuthOK), http.StatusNotFound, "RENTAL_NOT_FOUND")
	expect(t, e.unlock(userA, r.Id, "B009"), http.StatusConflict, "INVALID_STATE") // not paid yet
	expect(t, e.call(userB, "POST", "/api/v1/rentals", public.CreateRentalRequest{BikeId: "B999"}, nil), http.StatusNotFound, "BIKE_NOT_FOUND")

	expect(t, e.pay(userA, r.Id, pg.MockAuthOK), http.StatusOK, "")
	expect(t, e.unlock(userA, r.Id, "B010"), http.StatusConflict, "WRONG_BIKE")
	expect(t, e.unlock(userB, r.Id, "B009"), http.StatusNotFound, "RENTAL_NOT_FOUND")

	cur := e.call(userA, "GET", "/api/v1/rentals/current", nil, nil)
	expect(t, cur, http.StatusOK, "")
	if cur.header.Get("Cache-Control") != "no-store" {
		t.Fatalf("personal response is cacheable: %q", cur.header.Get("Cache-Control"))
	}
}

func TestLedgerIsAppendOnly(t *testing.T) {
	e := newEnv(t)
	r := e.reserve(userA, "B010")
	expect(t, e.pay(userA, r.Id, pg.MockAuthOK), http.StatusOK, "")
	ctx := context.Background()
	if _, err := e.pool.Exec(ctx, `UPDATE ledger_entries SET amount_krw = 0 WHERE rental_id = $1`, r.Id); err == nil {
		t.Fatal("ledger update was allowed")
	}
	if _, err := e.pool.Exec(ctx, `DELETE FROM ledger_entries WHERE rental_id = $1`, r.Id); err == nil {
		t.Fatal("ledger delete was allowed")
	}
}
