package billing_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"campusmobility/internal/domain/billing"
	"campusmobility/internal/shared/feerule"
	"campusmobility/internal/shared/store"
	"campusmobility/internal/testkit"
)

const person = "p_0000000000000001"

type fixture struct {
	t    *testing.T
	pool *pgxpool.Pool
	bill *billing.Service
	now  time.Time
}

func setup(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, pool: testkit.DB(t), now: testkit.NewClock().Now()}
	f.bill = billing.New(f.pool, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	f.exec(`INSERT INTO people (id, login_id, name, kind, created_at) VALUES ($1, '20260001', '학생', 'student', $2)`, person, f.now)
	return f
}

func (f *fixture) exec(sql string, args ...any) {
	f.t.Helper()
	if _, err := f.pool.Exec(context.Background(), sql, args...); err != nil {
		f.t.Fatalf("%s: %v", sql, err)
	}
}

// rental inserts a rental on its own bike.
func (f *fixture) rental(id, state string, prepay int64) {
	f.t.Helper()
	f.exec(`INSERT INTO bikes (id, name, map_x, map_y, battery_percent) VALUES ($1, $1, 0, 0, 90)`, "bike-"+id)
	f.exec(`INSERT INTO rentals (id, user_id, bike_id, state, prepay_krw, fee_rule_version, created_at, payment_deadline, updated_at)
		VALUES ($1, $2, $3, $4, $5, 1, $6, $6, $6)`, id, person, "bike-"+id, state, prepay, f.now)
}

// earn gives the person credit the way cancel does: a card prepayment of
// amount, cancelled and credited back.
func (f *fixture) earn(id string, amount int64) {
	f.t.Helper()
	f.rental(id, "cancelled", amount)
	f.exec(`UPDATE rentals SET ended_at = $2, end_reason = 'cancelled_by_user' WHERE id = $1`, id, f.now)
	f.exec(`INSERT INTO ledger_entries (rental_id, kind, amount_krw, pg_approval_no, recorded_at)
		VALUES ($1, 'prepay_approved', $2, 'A-1', $3)`, id, amount, f.now)
	f.inTx(func(tx pgx.Tx) error {
		got, err := f.bill.CreditBack(context.Background(), tx, id, f.now)
		if err == nil && got != amount {
			err = fmt.Errorf("credited %d, want %d", got, amount)
		}
		return err
	})
}

func (f *fixture) inTx(fn func(pgx.Tx) error) {
	f.t.Helper()
	if err := store.InTx(context.Background(), f.pool, fn); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) balance() int64 {
	f.t.Helper()
	b, err := f.bill.CreditBalance(context.Background(), person)
	if err != nil {
		f.t.Fatal(err)
	}
	return b
}

// 적립금 잔액은 동시에 써도 음수가 되지 않는다 (AD-I002). 한 사람의 진행 중인 건이 하나라는
// DB 규칙이 지금은 동시 사용을 먼저 막지만, 그 규칙이 없어도 정산 모듈의 사람별 잠금이 막는지 본다.
func TestCreditNeverGoesNegativeUnderConcurrentUse(t *testing.T) {
	f := setup(t)
	f.exec(`DROP INDEX rentals_one_unsettled_per_user`) // 이 테스트의 스키마에서만
	f.earn("earned", 1000)

	const n = 20
	ids := make([]string, n)
	for i := range n {
		ids[i] = fmt.Sprintf("r%02d", i)
		f.rental(ids[i], "payment_pending", 1000)
	}
	// Every transaction stays open after its use until all have used credit
	// (or 50ms pass), so without the lock all 20 would read the same balance
	// of 1,000 before any commits. With the lock each waits for the previous
	// commit and reads the balance it left.
	start := make(chan struct{})
	var usedAll sync.WaitGroup
	usedAll.Add(n)
	allUsed := make(chan struct{})
	go func() { usedAll.Wait(); close(allUsed) }()
	splits := make([]billing.PrepaySplit, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			<-start
			errs[i] = store.InTx(context.Background(), f.pool, func(tx pgx.Tx) error {
				var err error
				splits[i], err = f.bill.UseCredit(context.Background(), tx, person, ids[i], 1000, f.now)
				usedAll.Done()
				select {
				case <-allUsed:
				case <-time.After(50 * time.Millisecond):
				}
				return err
			})
		})
	}
	close(start)
	wg.Wait()

	var used int64
	users := 0
	for i := range n {
		if errs[i] != nil {
			t.Fatalf("use %d: %v", i, errs[i])
		}
		if splits[i].CreditUsedKRW+splits[i].CardKRW != 1000 {
			t.Fatalf("split %d: %+v", i, splits[i])
		}
		used += splits[i].CreditUsedKRW
		if splits[i].CreditUsedKRW > 0 {
			users++
		}
	}
	if used != 1000 || users != 1 {
		t.Fatalf("credit used %d by %d rentals, want 1000 by 1", used, users)
	}
	if b := f.balance(); b != 0 {
		t.Fatalf("balance %d, want 0", b)
	}
}

// 잔액이 선결제보다 적으면 잔액만큼 쓰고 나머지는 카드. 카드 금액은 이용 건에도 그대로 남는다.
func TestUseCreditSplitsThePrepayment(t *testing.T) {
	f := setup(t)
	ctx := context.Background()

	f.rental("none", "payment_pending", 1000)
	f.inTx(func(tx pgx.Tx) error {
		s, err := f.bill.UseCredit(ctx, tx, person, "none", 1000, f.now)
		if err == nil && (s.CreditUsedKRW != 0 || s.CardKRW != 1000) {
			err = fmt.Errorf("no credit: %+v", s)
		}
		return err
	})
	f.exec(`UPDATE rentals SET state = 'cancelled', ended_at = $2, end_reason = 'cancelled_by_user' WHERE id = $1`, "none", f.now)

	f.earn("earned", 300)
	f.rental("partial", "payment_pending", 1000)
	f.inTx(func(tx pgx.Tx) error {
		s, err := f.bill.UseCredit(ctx, tx, person, "partial", 1000, f.now)
		if err == nil && (s.CreditUsedKRW != 300 || s.CardKRW != 700) {
			err = fmt.Errorf("partial: %+v", s)
		}
		return err
	})
	var used, card int64
	if err := f.pool.QueryRow(ctx, `SELECT credit_used_krw, card_krw FROM rentals WHERE id = 'partial'`).Scan(&used, &card); err != nil {
		t.Fatal(err)
	}
	if used != 300 || card != 700 || f.balance() != 0 {
		t.Fatalf("rental credit %d card %d, balance %d", used, card, f.balance())
	}
	// 같은 건에 두 번 쓰지 않는다: 잔액이 다시 생겨도 거절하고, 트랜잭션째 되돌린다.
	f.earn("more", 500)
	err := store.InTx(ctx, f.pool, func(tx pgx.Tx) error {
		_, err := f.bill.UseCredit(ctx, tx, person, "partial", 1000, f.now)
		return err
	})
	if err == nil {
		t.Fatal("credit used twice on one rental")
	}
	if b := f.balance(); b != 500 {
		t.Fatalf("balance %d after the refused second use, want 500", b)
	}
}

// 적립은 이용 건마다 한 번. 다시 불러도 같은 금액을 돌려주고 줄을 더하지 않는다.
// 낸 것이 없으면 적립하지 않는다. 적립하는 금액은 원장에 실제로 낸 것(승인된 카드 + 적립금 사용)이다.
func TestCreditBack(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	f.earn("paid", 1000)
	for range 2 {
		f.inTx(func(tx pgx.Tx) error {
			got, err := f.bill.CreditBack(ctx, tx, "paid", f.now)
			if err == nil && got != 1000 {
				err = fmt.Errorf("again: credited %d", got)
			}
			return err
		})
	}
	f.rental("unpaid", "cancelled", 1000)
	f.inTx(func(tx pgx.Tx) error {
		got, err := f.bill.CreditBack(ctx, tx, "unpaid", f.now)
		if err == nil && got != 0 {
			err = fmt.Errorf("unpaid: credited %d", got)
		}
		return err
	})
	var rows int
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM ledger_entries WHERE kind = 'credit_earned'`).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("credit rows %d (%v), want 1", rows, err)
	}
	if b := f.balance(); b != 1000 {
		t.Fatalf("balance %d", b)
	}
	for id, want := range map[string]int64{"paid": 1000, "unpaid": 0, "unknown": 0} {
		if got, err := f.bill.Credited(ctx, id); err != nil || got != want {
			t.Fatalf("Credited(%s) = %d, %v; want %d", id, got, err, want)
		}
	}
}

// 요금은 이용 건에 고정한 요금 규칙 버전으로 확정한다 (AD-F003). 지금 규칙이 바뀌었어도
// 버전 1로 만든 건은 버전 1로, 버전 2로 만든 건은 버전 2로 계산한다. 47분 기준.
func TestConfirmFareUsesThePinnedRule(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	// 버전 2: 20분 1,500원, 5분마다 500원, 최대 30,000원, 예약 유지 8분 (Watcher가 넣는 모양 그대로)
	f.exec(`INSERT INTO fee_rule_versions (version, rule, content_sha256, applied_at) VALUES (2,
		'{"bike":{"baseMinutes":20,"baseKrw":1500,"unitMinutes":5,"unitKrw":500,"maxKrw":30000,"holdMinutes":8}}', 'x', $1)`, f.now)

	cur, err := f.bill.CurrentRule(ctx)
	if err != nil || cur.Number != 2 || cur.Bike.BaseKRW != 1500 || cur.Bike.Hold != 8*time.Minute {
		t.Fatalf("current rule: %+v, %v", cur, err)
	}
	v1, err := f.bill.Rule(ctx, 1)
	if err != nil || v1.Number != 1 || v1.Bike != feerule.Default() {
		t.Fatalf("version 1: %+v, %v", v1, err)
	}
	start := f.now
	if got := f.bill.Fare(v1.Bike, start, start.Add(47*time.Minute)); got != 1600 {
		t.Fatalf("running fare under version 1: %d", got)
	}
	if got := f.bill.Fare(cur.Bike, start, start.Add(47*time.Minute)); got != 4500 {
		t.Fatalf("running fare under version 2: %d", got)
	}

	cases := []struct {
		id       string
		version  int64
		prepaid  int64
		fare     int64
		extraKRW int64
	}{
		{"v1", 1, 1000, 1600, 600},  // 1,000 + 2×300
		{"v2", 2, 1500, 4500, 3000}, // 1,500 + 6×500
	}
	for _, c := range cases {
		f.rental(c.id, "returning", c.prepaid)
		f.exec(`UPDATE rentals SET fee_rule_version = $2 WHERE id = $1`, c.id, c.version)
		f.inTx(func(tx pgx.Tx) error {
			res, err := f.bill.ConfirmFare(ctx, tx, c.id, c.prepaid, start, start.Add(47*time.Minute))
			if err == nil && (res.FareKRW != c.fare || res.ExtraKRW != c.extraKRW || res.Minutes != 47) {
				err = fmt.Errorf("%s: %+v, want fare %d extra %d", c.id, res, c.fare, c.extraKRW)
			}
			return err
		})
		var fare, extra int64
		if err := f.pool.QueryRow(ctx, `SELECT fare_krw, extra_krw FROM rentals WHERE id = $1`, c.id).Scan(&fare, &extra); err != nil ||
			fare != c.fare || extra != c.extraKRW {
			t.Fatalf("%s stored fare %d extra %d (%v)", c.id, fare, extra, err)
		}
		f.exec(`UPDATE rentals SET state = 'settled' WHERE id = $1`, c.id) // 한 사람은 정산하지 않은 건이 하나뿐이다
	}

	err = store.InTx(ctx, f.pool, func(tx pgx.Tx) error {
		_, err := f.bill.ConfirmFare(ctx, tx, "unknown", 1000, start, start.Add(time.Minute))
		return err
	})
	if err == nil {
		t.Fatal("fare of an unknown rental")
	}
}
