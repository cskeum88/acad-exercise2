package skeleton_test

// 3단계 요금 규칙 파일 (docs/implementation-plan.md 2장 3단계, ADR-004, AD-F003·AD-M003):
// 파일을 고치면 검사를 통과한 규칙이 새 예약부터 적용되고, 이미 만든 이용 건은
// 만들 때의 버전(선결제, 결제 뒤 예약 유지 시간, 이용 중 요금, 확정 요금)을 끝까지 따른다.
// 잘못 고친 파일은 반영되지 않고, 다시 켜도 직전 버전이 그대로다.

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"campusmobility/internal/adapter/pg"
	"campusmobility/internal/entry/public"
	"campusmobility/internal/shared/feerule"
	"campusmobility/internal/wiring"
)

// feeRuleJSON is the content of a fee rule file for the bike.
func feeRuleJSON(baseMin, baseKrw, unitMin, unitKrw, maxKrw, holdMin int) string {
	return fmt.Sprintf(`{"bike": {"baseMinutes": %d, "baseKrw": %d, "unitMinutes": %d, "unitKrw": %d, "maxKrw": %d, "holdMinutes": %d}}`,
		baseMin, baseKrw, unitMin, unitKrw, maxKrw, holdMin)
}

// writeFeeRules writes a fee rule file in a new temporary directory and returns its path.
func writeFeeRules(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fee-rules.json")
	saveFeeRules(t, path, content)
	return path
}

// saveFeeRules is the operator saving the fee rule file.
func saveFeeRules(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// pollFeeRules makes the watcher read the file now instead of in 2 seconds.
func (e *env) pollFeeRules(want feerule.Outcome) feerule.Result {
	e.t.Helper()
	res, err := e.app.FeeRules.Poll(context.Background())
	if err != nil {
		e.t.Fatal(err)
	}
	if res.Outcome != want {
		e.t.Fatalf("fee rule poll: %+v, want outcome %d", res, want)
	}
	return res
}

func (e *env) count(table string) int {
	e.t.Helper()
	var n int
	if err := e.pool.QueryRow(context.Background(), `SELECT count(*) FROM `+table).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func (e *env) current(user string) public.Rental {
	e.t.Helper()
	res := e.call(user, "GET", "/api/v1/rentals/current", nil, nil)
	expect(e.t, res, http.StatusOK, "")
	return decode[public.Rental](e.t, res)
}

func TestFeeRuleFileChangeAppliesToNewRentalsOnly(t *testing.T) {
	path := writeFeeRules(t, feeRuleJSON(30, 1000, 10, 300, 20000, 5)) // config/fee-rules.json as shipped
	e := newEnvWith(t, func(c *wiring.Config) { c.FeeRulesFile = path })
	ctx := context.Background()
	v1 := public.FeeRule{Version: 1, BaseMinutes: 30, BaseKrw: 1000, UnitMinutes: 10, UnitKrw: 300, MaxKrw: 20000, HoldMinutes: 5}
	v2 := public.FeeRule{Version: 2, BaseMinutes: 20, BaseKrw: 1500, UnitMinutes: 5, UnitKrw: 500, MaxKrw: 30000, HoldMinutes: 8}

	// 앱이 켜질 때 파일을 읽었다. 값이 버전 1과 같으니 새 버전은 없다.
	if n := e.count("fee_rule_versions"); n != 1 {
		t.Fatalf("%d versions after reading the shipped file, want 1", n)
	}
	first := e.reserve(userA, "B001")
	if first.PrepayKrw != 1000 || first.Checkout == nil || first.Checkout.AmountKrw != 1000 || first.FeeRule != v1 {
		t.Fatalf("reserved under version 1: %+v", first)
	}

	// 운영자가 파일을 고쳐 저장한다: 기본 20분 1,500원, 5분마다 500원, 최대 30,000원, 예약 유지 8분.
	saveFeeRules(t, path, feeRuleJSON(20, 1500, 5, 500, 30000, 8))
	if res := e.pollFeeRules(feerule.Applied); res.Version != 2 {
		t.Fatalf("applied %+v, want version 2", res)
	}

	// 새 예약부터 버전 2: 선결제와 결제창 금액이 1,500원이다.
	second := e.reserve(userB, "B002")
	if second.PrepayKrw != 1500 || second.Checkout == nil || second.Checkout.AmountKrw != 1500 || second.FeeRule != v2 {
		t.Fatalf("reserved under version 2: %+v", second)
	}
	// 먼저 만든 건은 고친 뒤에 결제해도 버전 1: 1,000원을 결제하고 예약은 5분(버전 2라면 8분) 유지된다.
	paidAt := e.clock.Now()
	res := e.pay(userA, first.Id, pg.MockAuthOK)
	expect(t, res, http.StatusOK, "")
	if got := decode[public.Rental](t, res); got.ReservedUntil == nil || !got.ReservedUntil.Equal(paidAt.Add(5*time.Minute)) || got.FeeRule != v1 {
		t.Fatalf("version-1 rental paid after the change: %+v", got)
	}
	if info, _ := e.app.MockPG.Get(ctx, first.Id); info.AmountKRW != 1000 {
		t.Fatalf("PG approved %d for the version-1 rental, want 1000", info.AmountKRW)
	}
	res = e.pay(userB, second.Id, pg.MockAuthOK)
	expect(t, res, http.StatusOK, "")
	if got := decode[public.Rental](t, res); got.ReservedUntil == nil || !got.ReservedUntil.Equal(paidAt.Add(8*time.Minute)) {
		t.Fatalf("version-2 hold: %+v", got.ReservedUntil)
	}

	// 둘 다 탄다.
	for _, r := range []struct{ user, id, bike string }{{userA, first.Id, "B001"}, {userB, second.Id, "B002"}} {
		expect(t, e.unlock(r.user, r.id, r.bike), http.StatusAccepted, "")
		eventually(t, 5*time.Second, r.id+" in_use", func() bool { return e.rental(r.user, r.id).State == public.InUse })
	}

	// 25분: 이용 중 요금도 고정한 버전으로 계산한다.
	e.clock.Advance(25 * time.Minute)
	if cur := e.current(userA); cur.CurrentFareKrw == nil || *cur.CurrentFareKrw != 1000 || cur.FeeRule != v1 {
		t.Fatalf("running fare under version 1: %+v", cur)
	}
	if cur := e.current(userB); cur.CurrentFareKrw == nil || *cur.CurrentFareKrw != 2000 || cur.FeeRule != v2 {
		t.Fatalf("running fare under version 2 (1,500 + 500): %+v", cur)
	}

	// 26분에 B가 잠근다: 20분 초과 6분 → 5분 단위 2개 → 1,500 + 1,000 = 2,500원.
	e.clock.Advance(time.Minute)
	if err := e.app.MockVendor.Lock("B002"); err != nil {
		t.Fatal(err)
	}
	eventually(t, 5*time.Second, "B due", func() bool { return e.rental(userB, second.Id).State == public.Due })
	if got := e.rental(userB, second.Id); *got.FareKrw != 2500 || *got.ExtraKrw != 1000 || *got.RideMinutes != 26 || got.FeeRule != v2 {
		t.Fatalf("version-2 receipt: %+v", got)
	}

	// 47분에 A가 잠근다: 버전 1로 1,600원 (버전 2라면 최대 4,500원).
	e.clock.Advance(21 * time.Minute)
	if err := e.app.MockVendor.Lock("B001"); err != nil {
		t.Fatal(err)
	}
	eventually(t, 5*time.Second, "A due", func() bool { return e.rental(userA, first.Id).State == public.Due })
	if got := e.rental(userA, first.Id); *got.FareKrw != 1600 || *got.ExtraKrw != 600 || *got.RideMinutes != 47 || got.FeeRule != v1 {
		t.Fatalf("version-1 receipt: %+v", got)
	}
	e.checkMoney(first.Id)
	e.checkMoney(second.Id)

	// 잘못 고친 파일(기본 요금 0원)은 반영하지 않는다. 같은 내용은 한 번만 기록한다.
	saveFeeRules(t, path, feeRuleJSON(20, 0, 5, 500, 30000, 8))
	if res := e.pollFeeRules(feerule.Rejected); res.Version != 2 {
		t.Fatalf("rejected %+v, want version 2 kept", res)
	}
	e.pollFeeRules(feerule.Unchanged)

	// 다시 켜도 파일 때문에 멈추지 않고 버전 2를 그대로 쓴다.
	const userC = "20260003"
	restarted := e.restart(func(c *wiring.Config) { c.FeeRulesFile = path })
	if third := restarted.reserve(userC, "B003"); third.PrepayKrw != 1500 || third.FeeRule != v2 {
		t.Fatalf("after a restart with a wrong file: %+v", third)
	}
	if n := e.count("fee_rule_errors"); n != 1 {
		t.Fatalf("%d fee rule errors for one wrong content, want 1", n)
	}
	if n := e.count("fee_rule_versions"); n != 2 {
		t.Fatalf("%d versions, want 2", n)
	}
}

// 적립금으로 전액 내는 예약도 고정한 버전의 예약 유지 시간을 따른다.
func TestCreditOnlyReservationUsesThePinnedHold(t *testing.T) {
	path := writeFeeRules(t, feeRuleJSON(30, 1000, 10, 300, 20000, 3))
	e := newEnvWith(t, func(c *wiring.Config) { c.FeeRulesFile = path })
	if res := e.pollFeeRules(feerule.Unchanged); res.Version != 0 {
		t.Fatalf("poll right after the start: %+v", res)
	}
	e.earnCredit(userA, "B001")
	r := e.reserve(userA, "B002")
	if r.State != public.Reserved || r.FeeRule.Version != 2 || r.ReservedUntil == nil ||
		!r.ReservedUntil.Equal(e.clock.Now().Add(3*time.Minute)) {
		t.Fatalf("credit-only reservation under a 3-minute hold: %+v", r)
	}
	e.at(*r.ReservedUntil)
	e.checkDue()
	if got := e.rental(userA, r.Id); got.State != public.Cancelled || *got.EndReason != public.RentalEndReasonHoldExpired {
		t.Fatalf("hold over after 3 minutes: %+v", got)
	}
}

// 파일이 없어도 앱은 켜지고, 저장된 마지막 버전(여기서는 버전 1)을 쓴다.
func TestMissingFeeRuleFileKeepsTheStoredVersion(t *testing.T) {
	e := newEnvWith(t, func(c *wiring.Config) { c.FeeRulesFile = filepath.Join(t.TempDir(), "none.json") })
	if r := e.reserve(userA, "B001"); r.PrepayKrw != 1000 || r.FeeRule.Version != 1 {
		t.Fatalf("without a file: %+v", r)
	}
	var msg string
	if err := e.pool.QueryRow(context.Background(), `SELECT message FROM fee_rule_errors`).Scan(&msg); err != nil {
		t.Fatal(err)
	}
	if want := "요금 규칙 파일이 없습니다"; len(msg) < len(want) || msg[:len(want)] != want {
		t.Fatalf("recorded %q", msg)
	}
}
