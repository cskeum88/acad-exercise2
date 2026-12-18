package skeleton_test

// 2단계 예약 규칙 (docs/implementation-plan.md 2장 2단계, F05·F08·F30).
// 끝났다는 기준: 동시 예약과 만료 경계 테스트 통과.
//
//   - 1인 1대, 자전거당 1건: 진짜 고루틴으로 실제 DB에 동시에 보낸다
//   - 예약됨 5분, 결제 3분, 재예약 제한 5분, 운영 시간(평일 08~22시)의 경계: 시계 포트로 시각을 넣는다
//   - 취소·만료하면 낸 금액(카드 + 적립금)을 모두 적립하고, 다음 선결제에서 적립금을 먼저 쓴다
//   - 이용 건마다 금액 식: 카드 결제 + 적립금 사용 + 미수금 − 적립 = 확정 요금 (취소·만료는 0)
//     (architecture-drivers.md AD-I002. 결제 취소는 refund_test.go, 추가 요금은 extra_fare_test.go)

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"campusmobility/internal/adapter/pg"
	"campusmobility/internal/domain/rental"
	"campusmobility/internal/entry/public"
	"campusmobility/internal/wiring"
)

var kst = time.FixedZone("KST", 9*60*60)

// ---- helpers ----

func (e *env) reserveRaw(user, bike string) resp {
	return e.call(user, "POST", "/api/v1/rentals", public.CreateRentalRequest{BikeId: bike}, nil)
}

func (e *env) cancel(user, id string) resp {
	return e.call(user, "POST", "/api/v1/rentals/"+id+"/cancel", nil, nil)
}

// cancelled cancels and checks the shape every cancelled rental has.
func (e *env) cancelled(user, id string) public.Rental {
	e.t.Helper()
	res := e.cancel(user, id)
	expect(e.t, res, http.StatusOK, "")
	got := decode[public.Rental](e.t, res)
	wantEnded(e.t, got)
	return got
}

// wantEnded checks what the screen relies on for a cancelled rental.
func wantEnded(t *testing.T, r public.Rental) {
	t.Helper()
	if r.State != public.Cancelled || r.EndReason == nil || r.EndedAt == nil || r.CreditedKrw == nil ||
		r.CreditUsedKrw == nil || r.CardKrw == nil {
		t.Fatalf("cancelled rental without its end fields: %+v", r)
	}
}

func (e *env) balance(user string) int64 {
	e.t.Helper()
	res := e.call(user, "GET", "/api/v1/me", nil, nil)
	expect(e.t, res, http.StatusOK, "")
	return decode[public.Me](e.t, res).CreditBalanceKrw
}

func (e *env) checkDue() {
	e.t.Helper()
	if err := e.app.Rentals.CheckDue(context.Background()); err != nil {
		e.t.Fatal(err)
	}
}

// at moves the manual clock forward to t.
func (e *env) at(t time.Time) {
	e.t.Helper()
	d := t.Sub(e.clock.Now())
	if d < 0 {
		e.t.Fatalf("clock cannot go back from %s to %s", e.clock.Now(), t)
	}
	e.clock.Advance(d)
}

func (e *env) noCurrent(user string) {
	e.t.Helper()
	expect(e.t, e.call(user, "GET", "/api/v1/rentals/current", nil, nil), http.StatusNoContent, "")
}

// availableNow reads the shared list as it is right now: a rental that frees
// a bike refreshes the list itself, without waiting for the 1-second sync.
func (e *env) availableNow(bike string) bool {
	e.t.Helper()
	return available(e.t, decode[public.BikeList](e.t, e.call("", "GET", "/api/v1/bikes", nil, nil)), bike)
}

// ledgerOf returns a rental's ledger amounts by kind.
func (e *env) ledgerOf(id string) map[string][]int64 {
	e.t.Helper()
	rows, err := e.pool.Query(context.Background(),
		`SELECT kind, amount_krw FROM ledger_entries WHERE rental_id = $1 ORDER BY id`, id)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	out := map[string][]int64{}
	for rows.Next() {
		var kind string
		var amount int64
		if err := rows.Scan(&kind, &amount); err != nil {
			e.t.Fatal(err)
		}
		out[kind] = append(out[kind], amount)
	}
	return out
}

func sum(v []int64) int64 {
	var s int64
	for _, x := range v {
		s += x
	}
	return s
}

// checkMoney checks the money formula of one rental (AD-I002):
// card (prepayment + extra fare) + credit used + outstanding − credited − refunded = confirmed fare,
// where outstanding is the receivable not paid yet (extra_due − extra_paid − extra_waived).
// The fare of a cancelled or refunded rental is 0, and while a refund goes on
// the card payments still stand; a returned one owes its extra fare as
// a receivable, outstanding while due and paid once settled. A rental still
// in progress has paid exactly its prepayment once past payment, and has no
// credit given back. Every kind appears at most once. The billing module's
// own check (billing.CheckFareIdentity, used by the step-4 reconciliation)
// must agree.
func (e *env) checkMoney(id string) {
	e.t.Helper()
	var state string
	var fare, extra *int64
	var creditUsed, card, prepay int64
	if err := e.pool.QueryRow(context.Background(),
		`SELECT state, fare_krw, extra_krw, credit_used_krw, card_krw, prepay_krw FROM rentals WHERE id = $1`, id).
		Scan(&state, &fare, &extra, &creditUsed, &card, &prepay); err != nil {
		e.t.Fatal(err)
	}
	l := e.ledgerOf(id)
	for kind, rows := range l {
		if len(rows) > 1 {
			e.t.Fatalf("rental %s: %s recorded %d times: %v", id, kind, len(rows), rows)
		}
	}
	if creditUsed+card != prepay || sum(l["credit_used"]) != creditUsed {
		e.t.Fatalf("rental %s: prepay %d = credit %d + card %d, ledger credit_used %v", id, prepay, creditUsed, card, l["credit_used"])
	}
	if approved := sum(l["prepay_approved"]); approved != 0 && approved != card {
		e.t.Fatalf("rental %s: card approved %d, card part %d", id, approved, card)
	}
	outstanding := sum(l["extra_due"]) - sum(l["extra_paid"]) - sum(l["extra_waived"])
	paid := sum(l["prepay_approved"]) + sum(l["extra_paid"]) + sum(l["credit_used"]) + outstanding -
		sum(l["credit_earned"]) - sum(l["prepay_refunded"]) - sum(l["extra_refunded"])
	if state != "refunded" && len(l["prepay_refunded"])+len(l["extra_refunded"]) != 0 {
		e.t.Fatalf("rental %s (%s) has a refunded card payment: %v", id, state, l)
	}
	if state != "refunding" && state != "refunded" && len(l["extra_waived"]) != 0 {
		e.t.Fatalf("rental %s (%s) has a waived extra fare: %v", id, state, l)
	}
	switch state {
	case "cancelled":
		if paid != 0 || len(l["extra_due"]) != 0 {
			e.t.Fatalf("rental %s cancelled: card + credit used − credited = %d, want 0; ledger %v", id, paid, l)
		}
	case "settled", "due":
		if fare == nil || extra == nil || paid != *fare || sum(l["extra_due"]) != *extra {
			e.t.Fatalf("rental %s (%s): card + credit used + outstanding − credited ≠ fare (%v, extra %v); ledger %v", id, state, fare, extra, l)
		}
		if (state == "due") != (outstanding > 0) || outstanding < 0 {
			e.t.Fatalf("rental %s (%s): outstanding %d; ledger %v", id, state, outstanding, l)
		}
	case "refunding", "refunded":
		want := card + sum(l["extra_paid"])
		if state == "refunded" {
			want = 0
		}
		if paid != want || sum(l["credit_earned"]) != creditUsed || outstanding != 0 {
			e.t.Fatalf("rental %s (%s): still paid %d, want %d; ledger %v", id, state, paid, want, l)
		}
	case "payment_pending":
		if len(l["prepay_approved"]) != 0 || len(l["credit_earned"]) != 0 {
			e.t.Fatalf("rental %s waiting for payment has %v", id, l)
		}
	default: // reserved, unlocking, in_use, returning
		if len(l["credit_earned"]) != 0 || paid != prepay {
			e.t.Fatalf("rental %s (%s): paid %d, prepay %d; ledger %v", id, state, paid, prepay, l)
		}
	}
	got, err := e.app.Billing.CheckFareIdentity(context.Background(), id)
	if err != nil {
		e.t.Fatal(err)
	}
	if !got.Holds() || got.PaidKRW() != paid {
		e.t.Fatalf("billing identity disagrees (paid %d here): %s", paid, got)
	}
}

// earnCredit gives the user 1,000 won of credit the way users get it:
// reserve, pay by card, cancel. The user may not reserve that bike for 5 minutes.
func (e *env) earnCredit(user, bike string) public.Rental {
	e.t.Helper()
	r := e.reserve(user, bike)
	expect(e.t, e.pay(user, r.Id, pg.MockAuthOK), http.StatusOK, "")
	return e.cancelled(user, r.Id)
}

// payReserved reserves and pays by card, returning the reserved rental.
func (e *env) payReserved(user, bike string) public.Rental {
	e.t.Helper()
	r := e.reserve(user, bike)
	res := e.pay(user, r.Id, pg.MockAuthOK)
	expect(e.t, res, http.StatusOK, "")
	got := decode[public.Rental](e.t, res)
	if got.State != public.Reserved || got.ReservedUntil == nil {
		e.t.Fatalf("not reserved: %+v", got)
	}
	return got
}

// restart builds a second app on the same database and clock, as after a
// restart with a changed configuration (e.g. another fee rule file).
func (e *env) restart(change func(*wiring.Config)) *env {
	e.t.Helper()
	return startApp(e.t, e.pool, e.clock, change)
}

// post sends a request from a goroutine other than the test's: it reports
// errors instead of failing the test.
func (e *env) post(user, path string, body any) (resp, error) {
	var rd io.Reader = http.NoBody
	if body != nil {
		raw, _ := json.Marshal(body)
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequest("POST", e.srv.URL+path, rd)
	if err != nil {
		return resp{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(public.DevUserHeader, user)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return resp{}, err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	return resp{status: res.StatusCode, header: res.Header, body: raw}, err
}

func codeOf(t *testing.T, r resp) string {
	t.Helper()
	return decode[public.Error](t, r).Code
}

// ---- 동시 예약 (AD-I001) ----

// 적립금이 있는 20명이 같은 자전거를 동시에 예약하면 한 명만 예약되고 나머지는 BIKE_TAKEN.
// 예약과 적립금 사용이 한 트랜잭션이므로 진 사람의 적립금은 그대로 남는다.
func TestConcurrentReservationsWithCredit(t *testing.T) {
	e := newEnv(t)
	const n = 20
	users := make([]string, n)
	for i := range n {
		users[i] = fmt.Sprintf("2028%04d", i)
		e.earnCredit(users[i], "B010") // 한 사람씩: 취소하면 B010이 다시 풀린다
		if got := e.balance(users[i]); got != 1000 {
			t.Fatalf("%s balance %d, want 1000", users[i], got)
		}
	}

	start := make(chan struct{})
	results := make([]resp, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			<-start
			results[i], errs[i] = e.post(users[i], "/api/v1/rentals", public.CreateRentalRequest{BikeId: "B002"})
		})
	}
	close(start)
	wg.Wait()

	winner := -1
	for i, res := range results {
		if errs[i] != nil {
			t.Fatalf("request %d: %v", i, errs[i])
		}
		switch res.status {
		case http.StatusCreated:
			if winner >= 0 {
				t.Fatalf("two reservations of B002: %d and %d", winner, i)
			}
			winner = i
			r := decode[public.Rental](t, res)
			if r.State != public.Reserved || r.Checkout != nil || *r.CreditUsedKrw != 1000 || *r.CardKrw != 0 {
				t.Fatalf("winner should be reserved by credit alone: %+v", r)
			}
			if info, _ := e.app.MockPG.Get(context.Background(), r.Id); info.State != "none" {
				t.Fatalf("PG order for a credit-only reservation: %+v", info)
			}
			e.checkMoney(r.Id)
		case http.StatusConflict:
			if c := codeOf(t, res); c != "BIKE_TAKEN" {
				t.Fatalf("loser %d: %s", i, c)
			}
		default:
			t.Fatalf("request %d: %d %s", i, res.status, res.body)
		}
	}
	if winner < 0 {
		t.Fatal("nobody reserved B002")
	}
	for i, u := range users {
		want := int64(1000)
		if i == winner {
			want = 0
		}
		if got := e.balance(u); got != want {
			t.Fatalf("%s balance %d, want %d", u, got, want)
		}
	}
	var rentals, used int
	if err := e.pool.QueryRow(context.Background(), `SELECT
		(SELECT count(*) FROM rentals WHERE bike_id = 'B002'),
		(SELECT count(*) FROM ledger_entries WHERE kind = 'credit_used')`).Scan(&rentals, &used); err != nil {
		t.Fatal(err)
	}
	if rentals != 1 || used != 1 {
		t.Fatalf("B002 rentals %d, credit_used rows %d; want 1 and 1 (losers leave nothing)", rentals, used)
	}
	if e.availableNow("B002") {
		t.Fatal("B002 still on the list")
	}
}

// 한 사람이 10대를 동시에 예약하면 한 건만 된다. 적립금은 그 한 건에만 쓰인다.
func TestConcurrentReservationsOnePerson(t *testing.T) {
	e := newEnv(t)
	e.earnCredit(userA, "B010")
	e.clock.Advance(5 * time.Minute) // B010의 재예약 제한이 끝난다

	bikes := []string{"B001", "B002", "B003", "B004", "B005", "B006", "B007", "B008", "B009", "B010"}
	start := make(chan struct{})
	results := make([]resp, len(bikes))
	errs := make([]error, len(bikes))
	var wg sync.WaitGroup
	for i, b := range bikes {
		wg.Go(func() {
			<-start
			results[i], errs[i] = e.post(userA, "/api/v1/rentals", public.CreateRentalRequest{BikeId: b})
		})
	}
	close(start)
	wg.Wait()

	ok := 0
	for i, res := range results {
		if errs[i] != nil {
			t.Fatal(errs[i])
		}
		switch {
		case res.status == http.StatusCreated:
			ok++
			e.checkMoney(decode[public.Rental](t, res).Id)
		case res.status == http.StatusConflict && codeOf(t, res) == "ALREADY_RENTING":
		default:
			t.Fatalf("%s: %d %s", bikes[i], res.status, res.body)
		}
	}
	if ok != 1 {
		t.Fatalf("reservations %d, want 1", ok)
	}
	if got := e.balance(userA); got != 0 {
		t.Fatalf("balance %d, want 0", got)
	}
	// 진행 중인 건이 있는 사람이 다른 자전거를 예약해도 적립금은 쓰이지 않는다.
	expect(t, e.reserveRaw(userA, "B001"), http.StatusConflict, "")
	var used int
	if err := e.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM ledger_entries WHERE kind = 'credit_used'`).Scan(&used); err != nil || used != 1 {
		t.Fatalf("credit_used rows %d (%v), want 1", used, err)
	}
}

// 다른 사람이 잡은 자전거를 예약하려다 실패하면 적립금 사용도 함께 되돌린다.
func TestRefusedReservationUsesNoCredit(t *testing.T) {
	e := newEnv(t)
	e.earnCredit(userA, "B001")
	e.reserve(userB, "B005")
	expect(t, e.reserveRaw(userA, "B005"), http.StatusConflict, "BIKE_TAKEN")
	if got := e.balance(userA); got != 1000 {
		t.Fatalf("balance %d after a refused reservation, want 1000", got)
	}
}

// 잠금 해제, 취소, 만료 작업이 같은 예약에 같은 순간 몰려도 결과는 하나이고 적립은 많아야 한 번이다.
func TestUnlockCancelExpiryRace(t *testing.T) {
	const rounds = 20
	race := func(t *testing.T, offset time.Duration, judge func(t *testing.T, e *env, r rental.Rental, unlockErr, cancelErr error)) {
		e := newEnv(t)
		ctx := context.Background()
		for i := range rounds { // 매 판 새 자전거 (제조사 모의에는 없는 자전거: 해제 요청은 접수 실패로 남고 상태만 본다)
			if _, err := e.pool.Exec(ctx, `INSERT INTO bikes (id, name, map_x, map_y, battery_percent) VALUES ($1, $1, 0, 0, 90)`,
				fmt.Sprintf("R%02d", i)); err != nil {
				t.Fatal(err)
			}
		}
		for i := range rounds {
			login, bike := fmt.Sprintf("2029%04d", i), fmt.Sprintf("R%02d", i)
			person := e.person(login)
			r := e.payReserved(login, bike)
			e.at(r.ReservedUntil.Add(offset))

			start := make(chan struct{})
			var unlockErr, cancelErr, jobErr error
			var wg sync.WaitGroup
			wg.Go(func() {
				<-start
				if i%2 == 1 {
					// 해제 요청은 트랜잭션을 열지 않아 같이 출발하면 늘 먼저 닿는다.
					// 홀수 판은 취소에 앞을 내줘 두 결과가 모두 나오게 한다.
					time.Sleep(20 * time.Millisecond)
				}
				_, unlockErr = e.app.Rentals.RequestUnlock(ctx, person, r.Id, bike)
			})
			wg.Go(func() { <-start; _, cancelErr = e.app.Rentals.Cancel(ctx, person, r.Id) })
			wg.Go(func() { <-start; jobErr = e.app.Rentals.CheckDue(ctx) })
			close(start)
			wg.Wait()
			if jobErr != nil {
				t.Fatal(jobErr)
			}

			got, err := e.app.Rentals.RentalForTest(ctx, r.Id)
			if err != nil {
				t.Fatal(err)
			}
			judge(t, e, got, unlockErr, cancelErr)
			e.checkMoney(r.Id)
			want := int64(0)
			if got.State == rental.Cancelled {
				want = 1000
			}
			if b := e.balance(login); b != want {
				t.Fatalf("round %d: balance %d, want %d", i, b, want)
			}
		}
	}

	// 4분 59.999초: 해제와 취소 가운데 먼저 바꾼 쪽 하나만. 만료 작업은 아직 할 일이 없다.
	t.Run("just before the hold ends", func(t *testing.T) {
		var unlocked, cancelled int
		race(t, -time.Millisecond, func(t *testing.T, e *env, r rental.Rental, unlockErr, cancelErr error) {
			credits := len(e.ledgerOf(r.ID)["credit_earned"])
			switch r.State {
			case rental.Unlocking:
				unlocked++
				if unlockErr != nil || !errorsIs(cancelErr, rental.ErrInvalidState) || credits != 0 {
					t.Fatalf("unlock won: unlock %v, cancel %v, credits %d", unlockErr, cancelErr, credits)
				}
			case rental.Cancelled:
				cancelled++
				if r.EndReason != rental.EndCancelledByUser || cancelErr != nil ||
					!errorsIs(unlockErr, rental.ErrInvalidState) || credits != 1 || *r.CreditedKRW != 1000 {
					t.Fatalf("cancel won: %+v, unlock %v, cancel %v, credits %d", r, unlockErr, cancelErr, credits)
				}
			default:
				t.Fatalf("state %s", r.State)
			}
		})
		t.Logf("unlock won %d, cancel won %d of %d", unlocked, cancelled, rounds)
		if unlocked == 0 || cancelled == 0 {
			t.Fatalf("each side should win some rounds: unlock %d, cancel %d", unlocked, cancelled)
		}
	})

	// 5분 0초: 셋 다 만료로 끝낸다. 누가 바꿨든 만료 한 번, 적립 한 번.
	t.Run("at the end of the hold", func(t *testing.T) {
		race(t, 0, func(t *testing.T, e *env, r rental.Rental, unlockErr, cancelErr error) {
			credits := e.ledgerOf(r.ID)["credit_earned"]
			if r.State != rental.Cancelled || r.EndReason != rental.EndHoldExpired || len(credits) != 1 || credits[0] != 1000 {
				t.Fatalf("want one hold expiry with one credit: %+v, credits %v", r, credits)
			}
			if !errorsIs(unlockErr, rental.ErrReservationExpired) || cancelErr != nil {
				t.Fatalf("unlock %v (want RESERVATION_EXPIRED), cancel %v (want the expired rental)", unlockErr, cancelErr)
			}
		})
	})
}

// ---- 시간 경계 (시계 포트) ----

// 예약됨은 5분 동안: 4분 59.999초에는 잠금을 풀 수 있고, 5분 0초부터는 만료다.
// 만료는 해제 요청이 그 자리에서 하거나 주기 작업이 한다. 어느 쪽이든 낸 금액을 적립하고 자전거가 풀린다.
func TestReservationHoldBoundary(t *testing.T) {
	e := newEnv(t)

	t.Run("4:59.999 unlocks", func(t *testing.T) {
		r := e.payReserved(userA, "B001")
		if want := e.clock.Now().Add(5 * time.Minute); !r.ReservedUntil.Equal(want) {
			t.Fatalf("reserved until %s, want %s", r.ReservedUntil, want)
		}
		e.at(r.ReservedUntil.Add(-time.Millisecond))
		e.checkDue()
		if st := e.state(r.Id); st != rental.Reserved {
			t.Fatalf("expired early: %s", st)
		}
		expect(t, e.unlock(userA, r.Id, "B001"), http.StatusAccepted, "")
		e.checkMoney(r.Id)
	})

	t.Run("5:00.000 unlock is refused and expires it", func(t *testing.T) {
		r := e.payReserved(userB, "B002")
		e.at(*r.ReservedUntil)
		expect(t, e.unlock(userB, r.Id, "B002"), http.StatusConflict, "RESERVATION_EXPIRED")
		got := e.rental(userB, r.Id)
		wantEnded(t, got)
		if *got.EndReason != public.RentalEndReasonHoldExpired || !got.EndedAt.Equal(*r.ReservedUntil) || *got.CreditedKrw != 1000 {
			t.Fatalf("after the refused unlock: %+v", got)
		}
		expect(t, e.unlock(userB, r.Id, "B002"), http.StatusConflict, "RESERVATION_EXPIRED") // 다시 찍어도 같다
		e.noCurrent(userB)
		if !e.availableNow("B002") {
			t.Fatal("B002 not freed")
		}
		if b := e.balance(userB); b != 1000 {
			t.Fatalf("balance %d, want 1000", b)
		}
		e.checkMoney(r.Id)
		// 만료한 자전거는 5분간 다시 예약할 수 없다.
		res := e.reserveRaw(userB, "B002")
		expect(t, res, http.StatusConflict, "RESERVE_COOLDOWN")
		if ra := decode[public.Error](t, res).RetryAt; ra == nil || !ra.Equal(r.ReservedUntil.Add(5*time.Minute)) {
			t.Fatalf("retryAt %v", ra)
		}
	})

	t.Run("the job expires at 5:00.000", func(t *testing.T) {
		const userC = "20260003"
		r := e.payReserved(userC, "B003")
		e.at(r.ReservedUntil.Add(-time.Millisecond))
		e.checkDue()
		if st := e.state(r.Id); st != rental.Reserved {
			t.Fatalf("expired early: %s", st)
		}
		e.at(*r.ReservedUntil)
		e.checkDue()
		got := e.rental(userC, r.Id)
		wantEnded(t, got)
		if *got.EndReason != public.RentalEndReasonHoldExpired || *got.CreditedKrw != 1000 {
			t.Fatalf("after the job: %+v", got)
		}
		e.noCurrent(userC)
		if !e.availableNow("B003") {
			t.Fatal("B003 not freed")
		}
		e.checkDue() // 다시 돌아도 적립은 한 번
		if c := e.ledgerOf(r.Id)["credit_earned"]; len(c) != 1 {
			t.Fatalf("credits %v", c)
		}
		e.checkMoney(r.Id)
	})
}

// 결제는 3분 0초까지 받는다. 그 뒤에는 PG에 승인을 요청하지 않고, 주기 작업이 취소·만료한다.
func TestPaymentWindowBoundary(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()

	r := e.reserve(userA, "B001")
	e.at(r.PaymentDeadline)
	expect(t, e.pay(userA, r.Id, pg.MockAuthOK), http.StatusOK, "")

	late := e.reserve(userB, "B002")
	e.at(late.PaymentDeadline.Add(time.Millisecond))
	expect(t, e.pay(userB, late.Id, pg.MockAuthOK), http.StatusGone, "PAYMENT_DEADLINE_PASSED")
	if info, _ := e.app.MockPG.Get(ctx, late.Id); info.State != "none" {
		t.Fatalf("approval asked after the deadline: %+v", info)
	}
	e.checkDue()
	got := e.rental(userB, late.Id)
	wantEnded(t, got)
	if *got.EndReason != public.RentalEndReasonPaymentTimeout || *got.CreditedKrw != 0 || !got.EndedAt.Equal(e.clock.Now()) {
		t.Fatalf("unpaid: %+v", got)
	}
	e.noCurrent(userB)
	if !e.availableNow("B002") {
		t.Fatal("B002 not freed")
	}
	// 결제하지 못한 사람도 그 자전거를 5분간 다시 잡을 수 없다 (architecture.md 6.5 빈틈을 막는 규칙).
	res := e.reserveRaw(userB, "B002")
	expect(t, res, http.StatusConflict, "RESERVE_COOLDOWN")
	if ra := decode[public.Error](t, res).RetryAt; ra == nil || !ra.Equal(got.EndedAt.Add(5*time.Minute)) {
		t.Fatalf("retryAt %v", ra)
	}

	const userC = "20260003"
	edge := e.reserve(userC, "B003")
	e.at(edge.PaymentDeadline)
	e.checkDue()
	if st := e.state(edge.Id); st != rental.PaymentPending {
		t.Fatalf("expired at the deadline itself: %s", st)
	}
	e.at(edge.PaymentDeadline.Add(time.Second))
	e.checkDue()
	if st := e.state(edge.Id); st != rental.Cancelled {
		t.Fatalf("after the deadline: %s", st)
	}
	e.checkMoney(edge.Id)
}

// 취소·만료한 사람은 그 자전거를 끝난 시각부터 5분간 다시 예약할 수 없다. 다른 자전거, 다른 사람은 된다.
func TestReserveCooldownBoundary(t *testing.T) {
	e := newEnv(t)
	r := e.reserve(userA, "B001")
	ended := *e.cancelled(userA, r.Id).EndedAt
	if !ended.Equal(e.clock.Now()) {
		t.Fatalf("ended at %s, want now %s", ended, e.clock.Now())
	}

	e.at(ended.Add(5*time.Minute - time.Millisecond))
	res := e.reserveRaw(userA, "B001")
	expect(t, res, http.StatusConflict, "RESERVE_COOLDOWN")
	if ra := decode[public.Error](t, res).RetryAt; ra == nil || !ra.Equal(ended.Add(5*time.Minute)) {
		t.Fatalf("retryAt %v, want %s", ra, ended.Add(5*time.Minute))
	}
	other := e.reserve(userA, "B002") // 다른 자전거는 된다
	e.cancelled(userA, other.Id)
	someoneElse := e.reserve(userB, "B001") // 다른 사람은 된다
	e.cancelled(userB, someoneElse.Id)

	e.at(ended.Add(5 * time.Minute))
	again := e.reserve(userA, "B001")
	if again.State != public.PaymentPending {
		t.Fatalf("after the limit: %+v", again)
	}
}

// 예약은 평일 08~22시(한국 시각)에만. 반납·결제·잠금 해제는 시간과 상관없다.
func TestOperatingHours(t *testing.T) {
	e := newEnv(t)
	if want := time.Date(2026, 12, 14, 9, 0, 0, 0, kst); !e.clock.Now().Equal(want) || want.Weekday() != time.Monday {
		t.Fatalf("test clock starts at %s, want Monday 09:00 KST", e.clock.Now())
	}
	type step struct {
		name string
		at   time.Time
		ok   bool
	}
	steps := []step{
		{"Fri 21:59:59", time.Date(2026, 12, 18, 21, 59, 59, 0, kst), true},
		{"Fri 22:00:00", time.Date(2026, 12, 18, 22, 0, 0, 0, kst), false},
		{"Sat 12:00", time.Date(2026, 12, 19, 12, 0, 0, 0, kst), false},
		{"Sun 12:00", time.Date(2026, 12, 20, 12, 0, 0, 0, kst), false},
		{"Mon 07:59:59", time.Date(2026, 12, 21, 7, 59, 59, 0, kst), false},
		{"Mon 08:00:00", time.Date(2026, 12, 21, 8, 0, 0, 0, kst), true},
	}
	var lateRide public.Rental
	for i, s := range steps {
		e.at(s.at)
		user, bike := fmt.Sprintf("2030%04d", i), fmt.Sprintf("B%03d", i+1)
		res := e.reserveRaw(user, bike)
		if s.ok {
			expect(t, res, http.StatusCreated, "")
		} else {
			expect(t, res, http.StatusForbidden, "OUTSIDE_HOURS")
		}
		if i == 0 {
			lateRide = decode[public.Rental](t, res)
		}
		if i == 1 {
			// 21:59:59에 예약한 건은 22시가 지나도 결제하고 타고 반납한다.
			const user0 = "20300000"
			expect(t, e.pay(user0, lateRide.Id, pg.MockAuthOK), http.StatusOK, "")
			expect(t, e.unlock(user0, lateRide.Id, "B001"), http.StatusAccepted, "")
			eventually(t, 5*time.Second, "in_use after 22:00", func() bool {
				return e.rental(user0, lateRide.Id).State == public.InUse
			})
			e.clock.Advance(20 * time.Minute)
			if err := e.app.MockVendor.Lock("B001"); err != nil {
				t.Fatal(err)
			}
			eventually(t, 5*time.Second, "returned after 22:00", func() bool {
				return e.rental(user0, lateRide.Id).State == public.Settled
			})
			e.checkMoney(lateRide.Id)
		}
	}
}

// 공휴일에는 평일이어도 예약을 받지 않는다 (사용자 결정 12-15). 전날 밤에 예약한 건은 공휴일이 되어도 타고 반납한다.
func TestNoReservationsOnHolidays(t *testing.T) {
	e := newEnvWith(t, func(c *wiring.Config) { c.HolidaysFile = "../../config/holidays.json" })
	e.at(time.Date(2026, 12, 24, 21, 58, 0, 0, kst)) // 목요일 밤
	r := e.payReserved(userA, "B001")
	expect(t, e.unlock(userA, r.Id, "B001"), http.StatusAccepted, "")
	eventually(t, 5*time.Second, "in use", func() bool { return e.rental(userA, r.Id).State == public.InUse })

	e.at(time.Date(2026, 12, 25, 10, 0, 0, 0, kst)) // 금요일, 기독탄신일
	expect(t, e.reserveRaw(userB, "B002"), http.StatusForbidden, "OUTSIDE_HOURS")
	if err := e.app.MockVendor.Lock("B001"); err != nil {
		t.Fatal(err)
	}
	eventually(t, 5*time.Second, "returned on the holiday", func() bool { return e.rental(userA, r.Id).State == public.Due })
	expect(t, e.payExtra(userA, r.Id, pg.MockAuthOK), http.StatusOK, "")
	e.checkMoney(r.Id)

	e.at(time.Date(2026, 12, 28, 8, 0, 0, 0, kst)) // 다음 월요일
	expect(t, e.reserveRaw(userB, "B002"), http.StatusCreated, "")
}

// 목록이 60일 안에 끝나면 앱을 켤 때 경고한다. 다음 해 공휴일을 넣지 않으면 그날 예약이 되기 때문이다.
func TestHolidayListEndingSoonIsLogged(t *testing.T) {
	e := newEnv(t)
	for _, tt := range []struct {
		at   time.Time
		want bool
	}{
		{time.Date(2027, 10, 1, 9, 0, 0, 0, kst), false},
		{time.Date(2027, 12, 1, 9, 0, 0, 0, kst), true},
	} {
		e.at(tt.at)
		logs := &bytes.Buffer{}
		cfg := wiring.DefaultConfig()
		cfg.HolidaysFile = "../../config/holidays.json"
		cfg.VendorHookSecret, cfg.PGHookSecret = e.secret, pgHookSecret
		cfg.DemoPassword = demoPassword
		if _, err := wiring.Build(context.Background(), e.pool, e.clock, cfg, slog.New(slog.NewTextHandler(logs, nil))); err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(logs.String(), "holiday list ends soon"); got != tt.want {
			t.Errorf("started on %s: warned %v, want %v\n%s", tt.at.Format(time.DateOnly), got, tt.want, logs)
		}
	}
}

// RESERVE_ANYTIME(개발 전용)이면 주말 밤에도 예약된다. 화면 시험이 아무 때나 돌기 때문이다.
func TestReserveAnytimeForDevelopment(t *testing.T) {
	e := newEnvWith(t, func(c *wiring.Config) { c.Rental.Hours.Anytime = true })
	e.at(time.Date(2026, 12, 19, 3, 0, 0, 0, kst)) // 토요일 새벽 3시
	e.reserve(userA, "B001")
}

// ---- 취소와 적립금 (F08) ----

// 결제 뒤 취소하면 1,000원이 적립되고, 다음 예약은 적립금으로 바로 예약된다 (결제창 없음, PG 주문 없음).
func TestCancelCreditsAndNextReservationUsesCredit(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	if b := e.balance(userA); b != 0 {
		t.Fatalf("new person balance %d", b)
	}

	r := e.reserve(userA, "B001")
	if *r.CreditUsedKrw != 0 || *r.CardKrw != 1000 || r.Checkout == nil || r.Checkout.AmountKrw != 1000 {
		t.Fatalf("without credit the card pays all: %+v", r)
	}
	expect(t, e.pay(userA, r.Id, pg.MockAuthOK), http.StatusOK, "")
	c := e.cancelled(userA, r.Id)
	if *c.EndReason != public.RentalEndReasonCancelledByUser || !c.EndedAt.Equal(e.clock.Now()) || *c.CreditedKrw != 1000 {
		t.Fatalf("cancel: %+v", c)
	}
	if l := e.ledgerOf(r.Id); len(l) != 2 || sum(l["prepay_approved"]) != 1000 || sum(l["credit_earned"]) != 1000 {
		t.Fatalf("ledger %v", l)
	}
	if b := e.balance(userA); b != 1000 {
		t.Fatalf("balance %d, want 1000", b)
	}
	if !e.availableNow("B001") {
		t.Fatal("B001 not freed")
	}
	e.noCurrent(userA)
	e.checkMoney(r.Id)

	// 다시 취소해도 같은 답이고 적립은 한 번이다.
	if again := e.cancelled(userA, r.Id); *again.CreditedKrw != 1000 || !again.EndedAt.Equal(*c.EndedAt) {
		t.Fatalf("second cancel: %+v", again)
	}
	if b := e.balance(userA); b != 1000 {
		t.Fatalf("balance %d after a second cancel", b)
	}

	n := e.reserve(userA, "B002")
	if n.State != public.Reserved || n.Checkout != nil || *n.CreditUsedKrw != 1000 || *n.CardKrw != 0 || n.PrepayKrw != 1000 ||
		n.ReservedUntil == nil || !n.ReservedUntil.Equal(e.clock.Now().Add(5*time.Minute)) {
		t.Fatalf("credit-only reservation: %+v", n)
	}
	if info, _ := e.app.MockPG.Get(ctx, n.Id); info.State != "none" || info.AmountKRW != 0 {
		t.Fatalf("PG order for a credit-only reservation: %+v", info)
	}
	if b := e.balance(userA); b != 0 {
		t.Fatalf("balance %d after using it", b)
	}
	expect(t, e.pay(userA, n.Id, pg.MockAuthOK), http.StatusOK, "") // 이미 예약됨: 같은 답, PG는 부르지 않는다
	if info, _ := e.app.MockPG.Get(ctx, n.Id); info.State != "none" {
		t.Fatalf("PG asked: %+v", info)
	}

	// 적립금으로 낸 건도 그대로 타고 반납한다: 적립금 사용 1,000 = 요금 1,000.
	expect(t, e.unlock(userA, n.Id, "B002"), http.StatusAccepted, "")
	eventually(t, 5*time.Second, "in_use", func() bool { return e.rental(userA, n.Id).State == public.InUse })
	e.clock.Advance(10 * time.Minute)
	if err := e.app.MockVendor.Lock("B002"); err != nil {
		t.Fatal(err)
	}
	eventually(t, 5*time.Second, "settled", func() bool { return e.rental(userA, n.Id).State == public.Settled })
	receipt := e.rental(userA, n.Id)
	if receipt.CreditUsedKrw == nil || *receipt.CreditUsedKrw != 1000 || receipt.CardKrw == nil || *receipt.CardKrw != 0 ||
		receipt.EndReason != nil || receipt.CreditedKrw != nil {
		t.Fatalf("receipt: %+v", receipt)
	}
	e.checkMoney(n.Id)
}

// 선결제 1,500원, 적립금 1,000원: 적립금 1,000원을 먼저 쓰고 카드로 500원만 낸다.
// 결제하지 못하고 3분이 지나면 쓴 적립금만 돌려준다. 결제 뒤 취소하면 1,500원 모두 적립한다.
func TestPartialCredit(t *testing.T) {
	first := newEnv(t)
	first.earnCredit(userA, "B001")
	// 선결제는 요금 규칙 파일의 기본 요금이다 (3단계). 다시 켜면서 1,500원으로 바꾼다.
	rules := writeFeeRules(t, feeRuleJSON(30, 1500, 10, 300, 20000, 5))
	e := first.restart(func(c *wiring.Config) { c.FeeRulesFile = rules })
	ctx := context.Background()

	unpaid := e.reserve(userA, "B002")
	if unpaid.State != public.PaymentPending || unpaid.PrepayKrw != 1500 || *unpaid.CreditUsedKrw != 1000 ||
		*unpaid.CardKrw != 500 || unpaid.Checkout == nil || unpaid.Checkout.AmountKrw != 500 {
		t.Fatalf("partial credit: %+v", unpaid)
	}
	if info, _ := e.app.MockPG.Get(ctx, unpaid.Id); info.AmountKRW != 500 {
		t.Fatalf("PG order for %d, want 500", info.AmountKRW)
	}
	if b := e.balance(userA); b != 0 {
		t.Fatalf("balance %d while the credit is in use", b)
	}
	e.at(unpaid.PaymentDeadline.Add(time.Second))
	e.checkDue()
	got := e.rental(userA, unpaid.Id)
	wantEnded(t, got)
	if *got.EndReason != public.RentalEndReasonPaymentTimeout || *got.CreditedKrw != 1000 {
		t.Fatalf("unpaid timeout gives back the credit used only: %+v", got)
	}
	if b := e.balance(userA); b != 1000 {
		t.Fatalf("balance %d after the timeout, want 1000", b)
	}
	e.checkMoney(unpaid.Id)

	// 결제 확인 중(승인 요청 전)에 취소하면 쓴 적립금만 돌려준다. 카드는 낸 것이 없다.
	pending := e.reserve(userA, "B005")
	c := e.cancelled(userA, pending.Id)
	if *c.EndReason != public.RentalEndReasonCancelledByUser || *c.CreditedKrw != *pending.CreditUsedKrw || *c.CreditedKrw != 1000 {
		t.Fatalf("cancel while waiting for the card: %+v", c)
	}
	if b := e.balance(userA); b != 1000 {
		t.Fatalf("balance %d after the cancel, want 1000", b)
	}
	e.checkMoney(pending.Id)

	paid := e.reserve(userA, "B003")
	if *paid.CreditUsedKrw != 1000 || *paid.CardKrw != 500 {
		t.Fatalf("partial credit again: %+v", paid)
	}
	expect(t, e.pay(userA, paid.Id, pg.MockAuthOK), http.StatusOK, "")
	if info, _ := e.app.MockPG.Get(ctx, paid.Id); info.State != "approved" || info.AmountKRW != 500 {
		t.Fatalf("PG approved %+v, want 500", info)
	}
	if l := e.ledgerOf(paid.Id); sum(l["prepay_approved"]) != 500 || sum(l["credit_used"]) != 1000 {
		t.Fatalf("ledger %v", l)
	}
	if c := e.cancelled(userA, paid.Id); *c.CreditedKrw != 1500 {
		t.Fatalf("cancel credits card and credit: %+v", c)
	}
	if b := e.balance(userA); b != 1500 {
		t.Fatalf("balance %d, want 1500", b)
	}
	e.checkMoney(paid.Id)

	full := e.reserve(userA, "B004")
	if full.State != public.Reserved || *full.CreditUsedKrw != 1500 || *full.CardKrw != 0 || full.Checkout != nil {
		t.Fatalf("1,500 credit pays all: %+v", full)
	}
	e.checkMoney(full.Id)
}

// 취소할 수 있는 때와 없는 때.
func TestCancelRules(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()

	r := e.reserve(userA, "B001")
	expect(t, e.cancel(userB, r.Id), http.StatusNotFound, "RENTAL_NOT_FOUND") // 남의 건은 없음
	expect(t, e.cancel(userA, "no-such-rental"), http.StatusNotFound, "RENTAL_NOT_FOUND")
	expect(t, e.cancel("", r.Id), http.StatusUnauthorized, "UNAUTHENTICATED")

	// 승인 결과를 기다리는 동안은 취소할 수 없다 (승인되면 돈이 빠져나간다).
	e.app.MockPG.SetLoseNextApproveResponse(true)
	expect(t, e.pay(userA, r.Id, pg.MockAuthOK), http.StatusAccepted, "")
	expect(t, e.cancel(userA, r.Id), http.StatusConflict, "PAYMENT_IN_PROGRESS")
	e.clock.Advance(3 * time.Second)
	e.checkDue()
	if st := e.state(r.Id); st != rental.Reserved {
		t.Fatalf("after the PG check: %s", st)
	}
	// 잠금 해제를 요청한 뒤에는 취소할 수 없다.
	expect(t, e.unlock(userA, r.Id, "B001"), http.StatusAccepted, "")
	expect(t, e.cancel(userA, r.Id), http.StatusConflict, "INVALID_STATE")
	eventually(t, 5*time.Second, "in_use", func() bool { return e.state(r.Id) == rental.InUse })
	expect(t, e.cancel(userA, r.Id), http.StatusConflict, "INVALID_STATE")
	if n := len(e.ledgerOf(r.Id)["credit_earned"]); n != 0 {
		t.Fatalf("credited a ride: %d", n)
	}

	// 카드가 거절되면 기다리는 승인이 없으므로 바로 취소할 수 있다. 낸 것이 없으니 적립 0.
	d := e.reserve(userB, "B002")
	expect(t, e.pay(userB, d.Id, pg.MockAuthDecline), http.StatusPaymentRequired, "PAYMENT_DECLINED")
	c := e.cancelled(userB, d.Id)
	if *c.EndReason != public.RentalEndReasonCancelledByUser || *c.CreditedKrw != 0 || *c.CreditUsedKrw != 0 {
		t.Fatalf("cancel after decline: %+v", c)
	}
	if l := e.ledgerOf(d.Id); len(l) != 0 {
		t.Fatalf("ledger for an unpaid cancel: %v", l)
	}
	e.noCurrent(userB)
	e.checkMoney(d.Id)

	// 같은 예약을 동시에 10번 취소해도 모두 같은 답이고 적립은 한 번이다.
	const userC = "20260003"
	p := e.payReserved(userC, "B003")
	person := e.person(userC)
	start := make(chan struct{})
	got := make([]rental.Rental, 10)
	errs := make([]error, 10)
	var wg sync.WaitGroup
	for i := range 10 {
		wg.Go(func() { <-start; got[i], errs[i] = e.app.Rentals.Cancel(ctx, person, p.Id) })
	}
	close(start)
	wg.Wait()
	for i := range 10 {
		if errs[i] != nil || got[i].State != rental.Cancelled || *got[i].CreditedKRW != 1000 {
			t.Fatalf("cancel %d: %+v %v", i, got[i], errs[i])
		}
	}
	if b := e.balance(userC); b != 1000 {
		t.Fatalf("balance %d, want 1000", b)
	}
	e.checkMoney(p.Id)
}

// 재시작으로 확인 시각을 잃은 예약도 만료된다. 아직 5분이 안 됐으면 끝나는 시각에 다시 본다.
func TestReservedHoldSurvivesRestart(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	lose := func(id string) {
		t.Helper()
		if _, err := e.pool.Exec(ctx, `UPDATE rentals SET next_check_at = NULL WHERE id = $1`, id); err != nil {
			t.Fatal(err)
		}
	}

	early := e.payReserved(userB, "B005")
	lose(early.Id)
	if err := e.app.Rentals.ResumeAfterRestart(ctx); err != nil {
		t.Fatal(err)
	}
	e.checkDue()
	var next *time.Time
	if err := e.pool.QueryRow(ctx, `SELECT next_check_at FROM rentals WHERE id = $1`, early.Id).Scan(&next); err != nil {
		t.Fatal(err)
	}
	if st := e.state(early.Id); st != rental.Reserved || next == nil || !next.Equal(*early.ReservedUntil) {
		t.Fatalf("resumed before the end: %s, next check %v, want %s", st, next, early.ReservedUntil)
	}

	r := e.payReserved(userA, "B004")
	lose(r.Id)
	e.at(r.ReservedUntil.Add(time.Minute))
	e.checkDue() // 앞의 건은 끝나는 시각에 만료된다. 이 건은 아무도 보지 않는다
	if st := e.state(early.Id); st != rental.Cancelled {
		t.Fatalf("re-armed hold did not expire: %s", st)
	}
	if st := e.state(r.Id); st != rental.Reserved {
		t.Fatalf("lost check time: %s", st)
	}
	if err := e.app.Rentals.ResumeAfterRestart(ctx); err != nil {
		t.Fatal(err)
	}
	e.checkDue()
	got := e.rental(userA, r.Id)
	wantEnded(t, got)
	if *got.EndReason != public.RentalEndReasonHoldExpired || *got.CreditedKrw != 1000 {
		t.Fatalf("after resume: %+v", got)
	}
	e.checkMoney(r.Id)
	e.checkMoney(early.Id)
}

// 2단계 이전에 만든 이용 건도 응답에 적립금 사용 0, 카드 = 선결제가 들어간다 (화면이 늘 기대한다).
func TestOldRentalsShowThePrepaySplit(t *testing.T) {
	e := newEnv(t)
	person := e.person(userA)
	now := e.clock.Now()
	if _, err := e.pool.Exec(context.Background(), `INSERT INTO rentals
		(id, user_id, bike_id, state, prepay_krw, fee_rule_version, created_at, payment_deadline, updated_at)
		VALUES ('old-1', $1, 'B001', 'settled', 1000, 1, $2, $2, $2)`, person, now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	got := e.rental(userA, "old-1")
	if got.CreditUsedKrw == nil || *got.CreditUsedKrw != 0 || got.CardKrw == nil || *got.CardKrw != 1000 {
		t.Fatalf("old rental: %+v", got)
	}
}

func errorsIs(err error, target *rental.Error) bool {
	e, ok := rental.AsError(err)
	return ok && e.Code == target.Code
}
