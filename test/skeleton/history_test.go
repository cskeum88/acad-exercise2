package skeleton_test

// 8-3단계 이용 내역과 영수증 (F12), 예약 전에 보는 요금 규칙 (F04)
// (docs/implementation-plan.md 2장 8단계, api/openapi.yaml listRentals·getFeeRule).
//
//   - 내 이용 건을 최근 예약부터 빠짐없이, 한 번씩만 보인다. 남의 건은 보이지 않는다
//   - 금액과 결제 취소 결과는 이용 건 하나를 볼 때와 같다
//   - 예상 요금은 지금 예약하면 적용되는 규칙으로 보인다

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"testing"
	"time"

	"campusmobility/internal/adapter/pg"
	"campusmobility/internal/domain/rental"
	"campusmobility/internal/entry/public"
	"campusmobility/internal/shared/feerule"
	"campusmobility/internal/wiring"
)

func (e *env) history(user, before string) public.RentalList {
	e.t.Helper()
	path := "/api/v1/rentals"
	if before != "" {
		path += "?before=" + before
	}
	res := e.call(user, "GET", path, nil, nil)
	expect(e.t, res, http.StatusOK, "")
	if cc := res.header.Get("Cache-Control"); cc != "no-store" {
		e.t.Fatalf("history may be cached: %q", cc)
	}
	list := decode[public.RentalList](e.t, res)
	if list.Rentals == nil {
		e.t.Fatalf("rentals must be a list, got %s", res.body)
	}
	return list
}

func ids(rentals []public.Rental) []string {
	out := make([]string, 0, len(rentals))
	for _, r := range rentals {
		out = append(out, r.Id)
	}
	return out
}

// 끝난 방법마다 한 건씩 겪고 나면, 내역의 줄마다 이용 건 하나를 볼 때와 같은 영수증이 있다.
func TestHistoryShowsEveryEndingLikeTheReceipt(t *testing.T) {
	e := newEnv(t)
	if l := e.history(userA, ""); len(l.Rentals) != 0 || l.NextBefore != nil {
		t.Fatalf("a new person has a history: %+v", l)
	}
	var want []string // oldest first
	step := func(r public.Rental) {
		want = append(want, r.Id)
		e.clock.Advance(time.Minute)
	}
	step(e.rideFor(userA, "B001", 20*time.Minute)) // settled
	due := e.rideFor(userA, "B002", 47*time.Minute)
	expect(t, e.payExtra(userA, due.Id, pg.MockAuthOK), http.StatusOK, "")
	step(due)                         // settled with an extra fare
	step(e.earnCredit(userA, "B003")) // cancelled, 1,000 won of credit
	held := e.reserve(userA, "B004")  // paid with the credit
	e.clock.Advance(5 * time.Minute)
	e.checkDue()
	step(held) // hold expired
	unpaid := e.reserve(userB, "B005")
	e.clock.Advance(3*time.Minute + time.Second)
	e.checkDue() // somebody else's
	stuck := e.stuckWithCredit(userA, "B006")
	step(stuck) // refunded, the credit given back
	reservedAt := e.clock.Now()
	current := e.payReserved2(userA, "B007")
	want = append(want, current)

	got := e.history(userA, "")
	slices.Reverse(want)
	if !slices.Equal(ids(got.Rentals), want) || got.NextBefore != nil {
		t.Fatalf("history %v (next %v), want %v", ids(got.Rentals), got.NextBefore, want)
	}
	if at := got.Rentals[0].CreatedAt; !at.Equal(reservedAt) {
		t.Fatalf("reserved at %s, want %s", at, reservedAt)
	}
	states := map[public.RentalState]int{}
	for i, r := range got.Rentals {
		states[r.State]++
		one := e.rental(userA, r.Id)
		one.Checkout, one.ExtraCheckout, one.CurrentFareKrw = nil, nil, nil
		if !reflect.DeepEqual(r, one) {
			t.Errorf("%s in the history\n%+v\nalone\n%+v", r.State, r, one)
		}
		if i > 0 && r.CreatedAt.After(got.Rentals[i-1].CreatedAt) {
			t.Errorf("%s reserved at %s comes after an older one", r.Id, r.CreatedAt)
		}
	}
	if w := map[public.RentalState]int{public.Settled: 2, public.Cancelled: 2, public.Refunded: 1, public.Reserved: 1}; !reflect.DeepEqual(states, w) {
		t.Fatalf("states %v, want %v", states, w)
	}
	extra, refunded := got.Rentals[4], got.Rentals[1]
	if extra.ExtraPaidAt == nil || krw(extra.ExtraKrw) != 600 || krw(extra.FareKrw) != 1600 {
		t.Errorf("the extra fare is missing: %+v", extra)
	}
	if refunded.RefundReason == nil || refunded.RefundedAt == nil || krw(refunded.CreditedKrw) != 1000 || krw(refunded.CardKrw) != 0 {
		t.Errorf("the refund is missing: %+v", refunded)
	}
	if other := e.history(userB, ""); !slices.Equal(ids(other.Rentals), []string{unpaid.Id}) {
		t.Fatalf("user B sees %v", ids(other.Rentals))
	}
}

// stuckWithCredit is stuck paid with credit, and its minute over.
func (e *env) stuckWithCredit(user, bike string) public.Rental {
	e.t.Helper()
	if err := e.app.MockVendor.Jam(bike, true); err != nil {
		e.t.Fatal(err)
	}
	r := e.reserve(user, bike)
	if r.State != public.Reserved {
		e.t.Fatalf("not paid with credit: %+v", r)
	}
	expect(e.t, e.unlock(user, r.Id, bike), http.StatusAccepted, "")
	e.clock.Advance(time.Minute)
	e.checkDue()
	e.wantState("after one minute", r.Id, rental.Refunded)
	return r
}

// payReserved2 reserves with whatever the person has, credit or card.
func (e *env) payReserved2(user, bike string) string {
	e.t.Helper()
	r := e.reserve(user, bike)
	if r.State == public.PaymentPending {
		expect(e.t, e.pay(user, r.Id, pg.MockAuthOK), http.StatusOK, "")
	}
	e.wantState("paid", r.Id, rental.Reserved)
	return r.Id
}

// 내역이 길어도 쪽을 넘기며 모두 한 번씩 본다: 예약한 시각이 같은 건이 쪽 사이에 걸려도, 그사이 새로 예약해도.
func TestHistoryPages(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, b := e.person(userA), e.person(userB)
	var want []string
	for i := range 45 {
		id := fmt.Sprintf("r%02d", i)
		at := e.clock.Now().Add(time.Duration(i/7) * time.Minute) // seven at the same moment
		if _, err := e.pool.Exec(ctx, `INSERT INTO rentals (id, user_id, bike_id, state, prepay_krw, fee_rule_version, created_at, payment_deadline, updated_at, ended_at, end_reason)
			VALUES ($1, $2, 'B001', 'cancelled', 1000, 1, $3, $3, $3, $3, 'payment_timeout'), ($1 || 'b', $4, 'B001', 'cancelled', 1000, 1, $3, $3, $3, $3, 'payment_timeout')`,
			id, a, at, b); err != nil {
			t.Fatal(err)
		}
		want = append(want, id)
	}
	slices.Reverse(want)
	e.clock.Advance(time.Hour)

	first := e.history(userA, "")
	if len(first.Rentals) != rental.HistoryPage || first.NextBefore == nil {
		t.Fatalf("first page: %d rentals, next %v", len(first.Rentals), first.NextBefore)
	}
	e.reserve(userA, "B002") // does not move the next pages
	got, next := ids(first.Rentals), first.NextBefore
	for range 5 {
		if next == nil {
			break
		}
		page := e.history(userA, *next)
		got, next = append(got, ids(page.Rentals)...), page.NextBefore
	}
	if next != nil || !slices.Equal(got, want) {
		t.Fatalf("read %v\nwant %v (next %v)", got, want, next)
	}
	// 꼭 한 쪽이면 다음 쪽이 없다.
	if l := e.history(userA, want[24]); len(l.Rentals) != rental.HistoryPage || l.NextBefore != nil {
		t.Fatalf("the last %d: %d rentals, next %v", rental.HistoryPage, len(l.Rentals), l.NextBefore)
	}
	for _, before := range []string{"r10b", "nothing"} { // somebody else's, nobody's
		expect(t, e.call(userA, "GET", "/api/v1/rentals?before="+before, nil, nil), http.StatusNotFound, rental.ErrRentalNotFound.Code)
	}
}

// 자전거 상세의 예상 요금: 로그인하지 않아도 지금 규칙이 보이고, 파일을 고치면 바로 바뀌며, 예약하면 그 규칙이 고정된다.
func TestFeeRuleOfANewRentalIsPublic(t *testing.T) {
	path := writeFeeRules(t, feeRuleJSON(30, 1000, 10, 300, 20000, 5))
	e := newEnvWith(t, func(c *wiring.Config) { c.FeeRulesFile = path })
	get := func() public.FeeRule {
		t.Helper()
		res := e.call("", "GET", "/api/v1/fee-rule", nil, nil)
		expect(t, res, http.StatusOK, "")
		return decode[public.FeeRule](t, res)
	}
	if got, want := get(), (public.FeeRule{Version: 1, BaseMinutes: 30, BaseKrw: 1000, UnitMinutes: 10, UnitKrw: 300, MaxKrw: 20000, HoldMinutes: 5}); got != want {
		t.Fatalf("rule %+v, want %+v", got, want)
	}
	old := e.reserve(userA, "B001")

	saveFeeRules(t, path, feeRuleJSON(20, 1500, 5, 200, 9000, 7))
	e.pollFeeRules(feerule.Applied)
	want := public.FeeRule{Version: 2, BaseMinutes: 20, BaseKrw: 1500, UnitMinutes: 5, UnitKrw: 200, MaxKrw: 9000, HoldMinutes: 7}
	if got := get(); got != want {
		t.Fatalf("after the change %+v, want %+v", got, want)
	}
	if r := e.reserve(userB, "B002"); r.FeeRule != want || r.PrepayKrw != 1500 {
		t.Fatalf("a new rental has %+v", r)
	}
	if r := e.rental(userA, old.Id); r.FeeRule.Version != 1 || r.FeeRule.HoldMinutes != 5 {
		t.Fatalf("the old rental changed: %+v", r.FeeRule)
	}
}
