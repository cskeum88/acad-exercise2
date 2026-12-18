package skeleton_test

// 8-3단계 적립금 잔액과 내역 (docs/implementation-plan.md 2장 8단계, F13, AD-I002, api/openapi.yaml listCredits).
//
//   - 내역은 원장의 적립과 사용 그대로이고, 잔액은 언제나 내역의 합이다
//   - 왜 적립됐는지 보인다

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"campusmobility/internal/adapter/pg"
	"campusmobility/internal/domain/billing"
	"campusmobility/internal/entry/public"
)

func (e *env) credits(user string, before int64) public.CreditList {
	e.t.Helper()
	path := "/api/v1/credits"
	if before > 0 {
		path += fmt.Sprintf("?before=%d", before)
	}
	res := e.call(user, "GET", path, nil, nil)
	expect(e.t, res, http.StatusOK, "")
	if cc := res.header.Get("Cache-Control"); cc != "no-store" {
		e.t.Fatalf("credit history may be cached: %q", cc)
	}
	list := decode[public.CreditList](e.t, res)
	if list.Entries == nil {
		e.t.Fatalf("entries must be a list, got %s", res.body)
	}
	return list
}

// creditLine is an entry in short: "+1000=1000 B001 hold_expired".
func creditLine(c public.CreditEntry) string {
	s := fmt.Sprintf("+%d=%d %s", c.AmountKrw, c.BalanceKrw, c.BikeId)
	if c.Kind == public.Used {
		s = fmt.Sprintf("-%d=%d %s", c.AmountKrw, c.BalanceKrw, c.BikeId)
	}
	if c.Reason != nil {
		s += " " + string(*c.Reason)
	}
	return s
}

func TestCreditHistoryExplainsTheBalance(t *testing.T) {
	e := newEnv(t)
	if c := e.credits(userA, 0); c.BalanceKrw != 0 || len(c.Entries) != 0 || c.NextBefore != nil {
		t.Fatalf("a new person has credit: %+v", c)
	}
	want := []string{}
	var rentals []string
	var at []time.Time
	step := func(rental string, lines ...string) {
		t.Helper()
		for _, l := range lines {
			want = append([]string{l}, want...)
			rentals = append([]string{rental}, rentals...)
			at = append([]time.Time{e.clock.Now()}, at...)
		}
		c := e.credits(userA, 0)
		got := make([]string, 0, len(c.Entries))
		for i, en := range c.Entries {
			got = append(got, creditLine(en))
			if en.No != int64(len(c.Entries)-i) || i < len(rentals) && en.RentalId != rentals[i] {
				t.Fatalf("entry %d: %+v, want no. %d of rental %s", i, en, len(c.Entries)-i, rentals[i])
			}
		}
		if !slices.Equal(got, want) || c.NextBefore != nil {
			t.Fatalf("history\n%v, want\n%v", got, want)
		}
		if me := e.balance(userA); c.BalanceKrw != me || len(got) > 0 && c.Entries[0].BalanceKrw != me {
			t.Fatalf("balance %d and %+v here, %d in /me", c.BalanceKrw, c.Entries[0], me)
		}
	}
	step(e.earnCredit(userA, "B001").Id, "+1000=1000 B001 cancelled_by_user")
	if en := e.credits(userA, 0).Entries[0]; !en.At.Equal(at[0]) {
		t.Fatalf("recorded at %s, want %s", en.At, at[0])
	}

	// 적립금으로 낸 뒤 예약 시간이 지남: 쓴 것도, 돌려받은 것도 한 줄씩.
	held := e.reserve(userA, "B002")
	step(held.Id, "-1000=0 B002")
	e.clock.Advance(5 * time.Minute)
	e.checkDue()
	step(held.Id, "+1000=1000 B002 hold_expired")

	// 잠금이 풀리지 않음: 적립금으로 낸 몫이 돌아온다.
	stuck := e.stuckWithCredit(userA, "B003")
	step(stuck.Id, "-1000=0 B003", "+1000=1000 B003 unlock_failed")

	// 일부만 적립금으로 내고 카드 결제를 하지 않음. 그 카드가 나중에 승인돼 결제 취소가 돼도 적립한 이유는 그대로다.
	if _, err := e.pool.Exec(context.Background(), `INSERT INTO ledger_entries (rental_id, kind, amount_krw, recorded_at) VALUES ($1, 'credit_used', 600, $2)`,
		e.earnedOnly(userA, "B010"), e.clock.Now()); err != nil {
		t.Fatal(err)
	}
	want, rentals, at = []string{"-600=400 B010"}, nil, nil
	before := e.credits(userA, 0)
	if creditLine(before.Entries[0]) != want[0] || before.BalanceKrw != 400 {
		t.Fatalf("after using 600 won: %+v", before)
	}
	mixed := e.reserve(userA, "B004")
	if *mixed.CreditUsedKrw != 400 || *mixed.CardKrw != 600 {
		t.Fatalf("split %+v", mixed)
	}
	e.clock.Advance(3*time.Minute + time.Second)
	e.checkDue()
	if a, err := e.app.MockPG.Approve(context.Background(), mixed.Id, pg.MockAuthOK, 600); err != nil {
		t.Fatalf("late approval: %+v %v", a, err)
	}
	e.pgNotice(mixed.Id, 1)
	e.checkDue()
	if r := e.rental(userA, mixed.Id); r.State != public.Refunded || *r.RefundReason != public.RentalRefundReasonLateApproval {
		t.Fatalf("late approval: %+v", r)
	}
	last := e.credits(userA, 0)
	if got := []string{creditLine(last.Entries[0]), creditLine(last.Entries[1])}; !slices.Equal(got, []string{"+400=400 B004 payment_timeout", "-400=0 B004"}) || last.BalanceKrw != 400 {
		t.Fatalf("after the late approval: %v, balance %d", got, last.BalanceKrw)
	}

	// 다른 사람의 적립금은 섞이지 않는다.
	e.earnCredit(userB, "B005")
	if c := e.credits(userB, 0); len(c.Entries) != 1 || c.BalanceKrw != 1000 || c.Entries[0].No != 1 {
		t.Fatalf("user B: %+v", c)
	}
	if c := e.credits(userA, 0); len(c.Entries) != len(last.Entries) {
		t.Fatalf("user A sees %d entries, had %d", len(c.Entries), len(last.Entries))
	}
}

// earnedOnly makes a finished rental of the person with no credit of its own.
func (e *env) earnedOnly(user, bike string) string {
	e.t.Helper()
	id := "x-" + bike
	if _, err := e.pool.Exec(context.Background(), `INSERT INTO rentals (id, user_id, bike_id, state, prepay_krw, fee_rule_version, created_at, payment_deadline, updated_at)
		VALUES ($1, $2, $3, 'settled', 1000, 1, $4, $4, $4)`, id, e.person(user), bike, e.clock.Now()); err != nil {
		e.t.Fatal(err)
	}
	return id
}

// 내역이 길면 쪽을 넘기고, 줄마다 그때의 잔액이 맞다.
func TestCreditHistoryPages(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	const n = 130 // 50 + 50 + 30
	var want []string
	balance := int64(0)
	for i := range n {
		id := e.earnedOnly(userA, fmt.Sprintf("B%03d", i%10+1)) // the rental row is renamed below
		row := fmt.Sprintf("c%03d", i)
		kind, amount, line := "credit_earned", int64(100+i), "+"
		if i%3 == 2 {
			kind, amount, line = "credit_used", 50, "-"
		}
		if kind == "credit_used" {
			balance -= amount
		} else {
			balance += amount
		}
		want = append(want, fmt.Sprintf("%d:%s%d=%d", i+1, line, amount, balance))
		if _, err := e.pool.Exec(ctx, `UPDATE rentals SET id = $2 WHERE id = $1`, id, row); err != nil {
			t.Fatal(err)
		}
		if _, err := e.pool.Exec(ctx, `INSERT INTO ledger_entries (rental_id, kind, amount_krw, recorded_at) VALUES ($1, $2, $3, $4)`, row, kind, amount, e.clock.Now()); err != nil {
			t.Fatal(err)
		}
	}
	slices.Reverse(want)
	var got []string
	before := int64(0)
	for page, size := range []int{billing.CreditPage, billing.CreditPage, 30} {
		c := e.credits(userA, before)
		if len(c.Entries) != size || c.BalanceKrw != balance || (c.NextBefore == nil) != (page == 2) {
			t.Fatalf("page %d: %d entries, balance %d, next %v", page, len(c.Entries), c.BalanceKrw, c.NextBefore)
		}
		for _, en := range c.Entries {
			sign := "+"
			if en.Kind == public.Used {
				sign = "-"
			}
			got = append(got, fmt.Sprintf("%d:%s%d=%d", en.No, sign, en.AmountKrw, en.BalanceKrw))
		}
		if c.NextBefore != nil {
			before = *c.NextBefore
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("read %v\nwant %v", got, want)
	}
	// 꼭 한 쪽이면 다음 쪽이 없다.
	if c := e.credits(userA, billing.CreditPage+1); len(c.Entries) != billing.CreditPage || c.NextBefore != nil {
		t.Fatalf("the first %d: %d entries, next %v", billing.CreditPage, len(c.Entries), c.NextBefore)
	}
	if c := e.credits(userA, 1); len(c.Entries) != 0 || c.BalanceKrw != balance || c.NextBefore != nil {
		t.Fatalf("before the first: %+v", c)
	}
	expect(t, e.call(userA, "GET", "/api/v1/credits?before=x", nil, nil), http.StatusBadRequest, "BAD_REQUEST")
}

// 적립과 사용이 이어지는 동안 읽어도 잔액과 내역은 같은 순간의 것이다.
func TestCreditHistoryIsReadAtOneMoment(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	person := e.person(userA)
	const n = 300
	if _, err := e.pool.Exec(ctx, `INSERT INTO rentals (id, user_id, bike_id, state, prepay_krw, fee_rule_version, created_at, payment_deadline, updated_at)
		SELECT 'c' || i, $1, 'B001', 'settled', 1000, 1, $2, $2, $2 FROM generate_series(1, $3::int) i`, person, e.clock.Now(), n); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		for i := range n {
			if _, err := e.pool.Exec(ctx, `INSERT INTO ledger_entries (rental_id, kind, amount_krw, recorded_at) VALUES ('c' || $1::int, 'credit_earned', 10, $2)`, i+1, e.clock.Now()); err != nil {
				t.Error(err)
				return
			}
		}
	})
	seen := map[int64]bool{}
	for {
		c, err := e.app.Billing.Credits(ctx, person, 0)
		if err != nil {
			t.Fatal(err)
		}
		if len(c.Entries) > 0 && c.Entries[0].BalanceKRW != c.BalanceKRW {
			t.Fatalf("balance %d, but the newest entry leaves %d", c.BalanceKRW, c.Entries[0].BalanceKRW)
		}
		seen[c.BalanceKRW] = true
		if c.BalanceKRW == 10*n {
			break
		}
		if t.Failed() {
			return
		}
	}
	wg.Wait()
	if len(seen) < 3 {
		t.Fatalf("only read %d different balances: nothing was written meanwhile", len(seen))
	}
}
