package skeleton_test

// 4단계 결제 대조 (docs/implementation-plan.md 2장 4단계, F35, AD-I002).
// 끝났다는 기준: 응답 끊김·중복 통보를 겪어도 원장과 PG가 일치.
//
//   - 응답 끊김, 중복 통보(PG·제조사), 3분 지난 결제 요청을 겪은 뒤 원장의 카드 결제와 PG 거래 목록이 한 건도 빠짐없이 같다
//   - 일부러 어긋나게 만든 건은 종류마다 5분 안에 찾고, 맞춰지면 저절로 해결된다
//   - PG가 답하지 않으면 아무것도 표시하거나 해결하지 않고, 돌아오면 그동안의 거래까지 대조한다

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"campusmobility/internal/adapter/pg"
	"campusmobility/internal/domain/billing"
	"campusmobility/internal/domain/rental"
	"campusmobility/internal/entry/public"
	"campusmobility/internal/port"
	"campusmobility/internal/shared/hooksig"
)

// ---- helpers ----

// reconcile runs the app's own reconciliation once.
func (e *env) reconcile() {
	e.t.Helper()
	if err := e.app.Reconciler.Reconcile(context.Background()); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) mismatches() []billing.PaymentMismatch {
	e.t.Helper()
	ms, err := e.app.Billing.OpenMismatches(context.Background())
	if err != nil {
		e.t.Fatal(err)
	}
	return ms
}

func (e *env) wantNoMismatch(when string) {
	e.t.Helper()
	if ms := e.mismatches(); len(ms) != 0 {
		e.t.Fatalf("%s: mismatches %+v", when, ms)
	}
}

// wantMismatch checks that exactly one mismatch is open and returns it.
func (e *env) wantMismatch(kind billing.MismatchKind, order string) billing.PaymentMismatch {
	e.t.Helper()
	ms := e.mismatches()
	if len(ms) != 1 || ms[0].Kind != kind || ms[0].OrderID != order {
		e.t.Fatalf("mismatches %+v, want one %s of %s", ms, kind, order)
	}
	return ms[0]
}

// pgNotice posts a signed PG notice, n times.
func (e *env) pgNotice(order string, n int) {
	e.t.Helper()
	for range n {
		if code := e.postPGNotice(pgHookSecret, order); code != http.StatusOK {
			e.t.Fatalf("pg notice of %s: %d", order, code)
		}
	}
}

func (e *env) postPGNotice(secret []byte, order string) int {
	e.t.Helper()
	body, _ := json.Marshal(map[string]any{"orderId": order, "state": "approved", "amountKrw": 999999})
	return e.postSigned("/hooks/pg", secret, body)
}

func (e *env) postSigned(path string, secret, body []byte) int {
	e.t.Helper()
	req, _ := http.NewRequest("POST", e.srv.URL+path, bytes.NewReader(body))
	req.Header.Set(hooksig.Header, hooksig.Sign(secret, e.clock.Now(), body))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	res.Body.Close()
	return res.StatusCode
}

// payment is one card payment as either side records it.
type payment struct {
	amount     int64
	approvalNo string
}

// wantLedgerEqualsPG compares the whole ledger with the whole PG list in the
// test itself, without the reconciliation under test: the payments that stand
// on either side, so a refunded one must stand on neither.
func (e *env) wantLedgerEqualsPG(when string) {
	e.t.Helper()
	ctx := context.Background()
	ours := map[string]payment{}
	rows, err := e.pool.Query(ctx, `SELECT rental_id || CASE kind WHEN 'extra_paid' THEN '-x' ELSE '' END, amount_krw, pg_approval_no
		FROM ledger_entries l WHERE kind IN ('prepay_approved', 'extra_paid')
			AND NOT EXISTS (SELECT 1 FROM ledger_entries x WHERE x.rental_id = l.rental_id
				AND x.kind = CASE l.kind WHEN 'extra_paid' THEN 'extra_refunded' ELSE 'prepay_refunded' END)`)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var order string
		var p payment
		if err := rows.Scan(&order, &p.amount, &p.approvalNo); err != nil {
			e.t.Fatal(err)
		}
		if _, twice := ours[order]; twice {
			e.t.Fatalf("%s: order %s is in the ledger twice", when, order)
		}
		ours[order] = p
	}
	theirs := map[string]payment{}
	txs, err := e.app.MockPG.ListTransactions(ctx, time.Time{}, e.clock.Now().Add(time.Hour))
	if err != nil {
		e.t.Fatal(err)
	}
	for _, tx := range txs {
		if tx.State == port.PaymentApproved {
			theirs[tx.OrderID] = payment{tx.AmountKRW, tx.ApprovalNo}
		}
	}
	if !maps.Equal(ours, theirs) {
		e.t.Fatalf("%s: ledger %v\nPG %v", when, ours, theirs)
	}
}

// reconcilerWith runs the reconciliation against another PG on the same database and clock.
func (e *env) reconcilerWith(pay port.Payment, log io.Writer) *billing.Reconciler {
	s := billing.New(e.pool, pay, slog.New(slog.NewTextHandler(log, nil)))
	return billing.NewReconciler(s, e.clock, billing.DefaultReconcileConfig())
}

// oddPG is the mock PG with its answers changed by a test.
type oddPG struct {
	*pg.Mock
	listErr, getErr error
	change          func(orderID string, i port.PaymentInfo) port.PaymentInfo
	listTwice       bool // each transaction appears twice in the list
	gets            int
}

func (o *oddPG) Get(ctx context.Context, orderID string) (port.PaymentInfo, error) {
	o.gets++
	if o.getErr != nil {
		return port.PaymentInfo{}, o.getErr
	}
	i, err := o.Mock.Get(ctx, orderID)
	if o.change != nil {
		i = o.change(orderID, i)
	}
	return i, err
}

func (o *oddPG) ListTransactions(ctx context.Context, from, to time.Time) ([]port.Transaction, error) {
	if o.listErr != nil {
		return nil, o.listErr
	}
	txs, err := o.Mock.ListTransactions(ctx, from, to)
	var out []port.Transaction
	for _, tx := range txs {
		if o.change != nil {
			i := o.change(tx.OrderID, port.PaymentInfo{State: tx.State, AmountKRW: tx.AmountKRW, ApprovalNo: tx.ApprovalNo})
			tx.State, tx.AmountKRW, tx.ApprovalNo = i.State, i.AmountKRW, i.ApprovalNo
		}
		if tx.State == port.PaymentNone {
			continue
		}
		out = append(out, tx)
		if o.listTwice {
			out = append(out, tx)
		}
	}
	return out, err
}

// lateApproval makes the PG approve a rental's prepayment after our side had
// already ended it: the answer was lost, the PG said "none" when asked, the
// rental expired, and only then the approval went through.
func (e *env) lateApproval(user, bike string) public.Rental {
	e.t.Helper()
	r := e.reserve(user, bike)
	e.clock.Advance(3*time.Minute + time.Second)
	e.checkDue()
	if st := e.state(r.Id); st != rental.Cancelled {
		e.t.Fatalf("unpaid rental after 3 minutes: %s", st)
	}
	a, err := e.app.MockPG.Approve(context.Background(), r.Id, pg.MockAuthOK, 1000)
	if err != nil || a.Status != port.ApprovalApproved {
		e.t.Fatalf("late approval: %+v %v", a, err)
	}
	return r
}

// ---- 완료 기준 ----

// 응답 끊김, 중복 통보, 3분 지난 결제 요청, 거절, 취소, 추가 요금을 겪은 뒤에도 원장과 PG 거래 목록이 같다 (AD-I002).
func TestLedgerMatchesPGAfterLostAnswersAndDuplicateNotices(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()

	// 1. 선결제 응답이 끊기고 같은 PG 통보가 세 번 온다. 통보가 1분 확인보다 먼저 마무리한다.
	e.app.MockPG.SetLoseNextApproveResponse(true)
	a := e.reserve(userA, "B001")
	expect(t, e.pay(userA, a.Id, pg.MockAuthOK), http.StatusAccepted, "")
	if st := e.state(a.Id); st != rental.PaymentPending {
		t.Fatalf("answer lost: %s", st)
	}
	e.pgNotice(a.Id, 3)
	if st := e.state(a.Id); st != rental.Reserved {
		t.Fatalf("after the PG notice: %s", st)
	}
	e.checkMoney(a.Id)

	// 2. 잠금 해제·잠금 통보도 두 번씩 오고, 추가 요금 응답도 끊긴 뒤 통보가 두 번 온다.
	expect(t, e.unlock(userA, a.Id, "B001"), http.StatusAccepted, "")
	eventually(t, 5*time.Second, "in use", func() bool { return e.state(a.Id) == rental.InUse })
	notice, _ := json.Marshal(map[string]string{"bikeId": "B001", "requestId": a.Id})
	vendorTwice := func() {
		for range 2 {
			if code := e.postSigned("/hooks/vendor", e.secret, notice); code != http.StatusOK {
				t.Fatalf("vendor notice: %d", code)
			}
		}
	}
	vendorTwice()
	e.clock.Advance(47 * time.Minute)
	if err := e.app.MockVendor.Lock("B001"); err != nil {
		t.Fatal(err)
	}
	vendorTwice()
	e.app.MockVendor.Wait()
	if st := e.state(a.Id); st != rental.Due {
		t.Fatalf("after 47 minutes: %s", st)
	}
	e.app.MockPG.SetLoseNextApproveResponse(true)
	expect(t, e.payExtra(userA, a.Id, pg.MockAuthOK), http.StatusAccepted, "")
	e.pgNotice(a.Id+"-x", 2)
	if st := e.state(a.Id); st != rental.Settled {
		t.Fatalf("after the extra fare notice: %s", st)
	}
	e.checkMoney(a.Id)

	// 3. 응답도 통보도 끊긴 채 3분 마감을 넘긴다: 1분 확인이 승인된 것을 찾아 예약됨으로 만든다.
	e.app.MockPG.SetLoseNextApproveResponse(true)
	b := e.reserve(userB, "B002")
	e.clock.Advance(2*time.Minute + 59*time.Second)
	expect(t, e.pay(userB, b.Id, pg.MockAuthOK), http.StatusAccepted, "")
	e.clock.Advance(4 * time.Second)
	e.checkDue()
	if st := e.state(b.Id); st != rental.Reserved {
		t.Fatalf("approved one second before the deadline: %s", st)
	}
	e.pgNotice(b.Id, 1) // too late to matter
	e.cancelled(userB, b.Id)
	e.pgNotice(b.Id, 1) // nor does a notice wake a cancelled rental
	e.checkMoney(b.Id)

	// 4. 3분이 지난 결제 요청은 PG에 보내지 않고, 거절된 카드는 어느 쪽에도 남지 않는다.
	c := e.reserve("20260003", "B003")
	expect(t, e.pay("20260003", c.Id, pg.MockAuthDecline), http.StatusPaymentRequired, "PAYMENT_DECLINED")
	e.clock.Advance(3*time.Minute + time.Second)
	expect(t, e.pay("20260003", c.Id, pg.MockAuthOK), http.StatusGone, "PAYMENT_DEADLINE_PASSED")
	e.pgNotice(c.Id, 1)
	e.checkDue()
	e.checkMoney(c.Id)

	e.wantLedgerEqualsPG("at the end")
	e.clock.Advance(3 * time.Minute)
	for range 2 {
		e.reconcile()
		e.wantNoMismatch("after the faults")
	}
	var n int
	if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM payment_mismatches`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("%d mismatches were ever recorded (%v), want none", n, err)
	}
}

// 취소된 건에 늦게 승인된 결제는 5분 안에 찾아 표시한다. 대조 자체는 돈·상태·원장을 건드리지 않고,
// 바로 뒤에 도는 대여 모듈이 결제를 취소하면 다음 대조에서 해결된다 (8단계).
func TestLateApprovalIsFoundWithinFiveMinutes(t *testing.T) {
	e := newEnv(t)
	r := e.lateApproval(userA, "B001")
	approvedAt := e.clock.Now()

	// 최악의 때: 승인 직후(유예 1분 안)에 대조가 돌고, 다음 대조는 3분 뒤다.
	e.clock.Advance(59 * time.Second)
	e.reconcile()
	e.wantNoMismatch("the answer may still be on its way")
	e.clock.Advance(3 * time.Minute)
	e.reconcile()
	m := e.wantMismatch(billing.MismatchPGOnly, r.Id)
	if d := m.FirstSeenAt.Sub(approvedAt); d > billing.DetectWithin {
		t.Fatalf("found after %s, want within %s", d, billing.DetectWithin)
	}
	if m.RentalID != r.Id || m.PGKRW == nil || *m.PGKRW != 1000 || m.LedgerKRW != nil || !strings.Contains(m.Detail, "(이용 건 상태: 취소·만료)") {
		t.Fatalf("mismatch %+v", m)
	}
	if st := e.state(r.Id); st != rental.Cancelled || len(e.ledgerOf(r.Id)) != 0 {
		t.Fatalf("the reconciliation changed something: %s %v", st, e.ledgerOf(r.Id))
	}

	// 대조 범위를 벗어난 뒤에도 열린 건은 계속 본다. 줄은 늘지 않고 마지막으로 본 시각만 바뀐다.
	e.clock.Advance(2 * time.Hour)
	e.reconcile()
	e.clock.Advance(time.Hour)
	e.reconcile()
	again := e.wantMismatch(billing.MismatchPGOnly, r.Id)
	if !again.FirstSeenAt.Equal(m.FirstSeenAt) || !again.LastSeenAt.Equal(e.clock.Now()) {
		t.Fatalf("seen again: %+v", again)
	}

	if err := e.app.Rentals.SettleMismatches(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st := e.state(r.Id); st != rental.Refunded {
		t.Fatalf("after settling the mismatch: %s", st)
	}
	e.checkMoney(r.Id)
	e.wantLedgerEqualsPG("after the refund")
	e.clock.Advance(3 * time.Minute)
	e.reconcile()
	e.wantNoMismatch("after the refund")
	var resolved time.Time
	if err := e.pool.QueryRow(context.Background(), `SELECT resolved_at FROM payment_mismatches WHERE order_id = $1`, r.Id).Scan(&resolved); err != nil {
		t.Fatal(err)
	}
	if !resolved.Equal(e.clock.Now()) {
		t.Fatalf("resolved at %s, want %s", resolved, e.clock.Now())
	}
}

// 종류마다: 어긋나면 찾고, 같은 종류로 표시하고, PG 답이 돌아오면 해결한다.
func TestEveryKindOfMismatch(t *testing.T) {
	tests := []struct {
		kind       billing.MismatchKind
		change     func(port.PaymentInfo) port.PaymentInfo
		pg, ledger int64 // 0: none
	}{
		{billing.MismatchAmount, func(i port.PaymentInfo) port.PaymentInfo { i.AmountKRW = 900; return i }, 900, 1000},
		{billing.MismatchApprovalNo, func(i port.PaymentInfo) port.PaymentInfo { i.ApprovalNo = "OTHER"; return i }, 1000, 1000},
		{billing.MismatchPGCancelled, func(i port.PaymentInfo) port.PaymentInfo { i.State = port.PaymentCancelled; return i }, 1000, 1000},
		{billing.MismatchLedgerOnly, func(port.PaymentInfo) port.PaymentInfo { return port.PaymentInfo{State: port.PaymentNone} }, 0, 1000},
	}
	for _, tt := range tests {
		t.Run(string(tt.kind), func(t *testing.T) {
			e := newEnv(t)
			r := e.payReserved(userA, "B001")
			fine := e.payReserved(userB, "B002")
			odd := &oddPG{Mock: e.app.MockPG, change: func(id string, i port.PaymentInfo) port.PaymentInfo {
				if id == r.Id {
					return tt.change(i)
				}
				return i
			}}
			logs := &bytes.Buffer{}
			rec := e.reconcilerWith(odd, logs)
			e.clock.Advance(time.Minute)
			for range 2 {
				if err := rec.Reconcile(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			m := e.wantMismatch(tt.kind, r.Id)
			if got := krw(m.PGKRW); got != tt.pg {
				t.Errorf("PG amount %d, want %d", got, tt.pg)
			}
			if got := krw(m.LedgerKRW); got != tt.ledger {
				t.Errorf("ledger amount %d, want %d", got, tt.ledger)
			}
			if n := strings.Count(logs.String(), "payment mismatch found"); n != 1 || strings.Contains(logs.String(), fine.Id) {
				t.Errorf("logged %d times:\n%s", n, logs)
			}

			odd.change = nil
			if err := rec.Reconcile(context.Background()); err != nil {
				t.Fatal(err)
			}
			e.wantNoMismatch("once the PG agrees")
			if !strings.Contains(logs.String(), "payment mismatch resolved") {
				t.Errorf("resolution not logged:\n%s", logs)
			}
		})
	}
}

func krw(v *int64) int64 {
	if v == nil {
		return 0
	}
	return *v
}

// 이용 건의 금액 식이 깨지면(원장에 없는 돈) PG와 상관없이 찾는다. 추가 요금 주문은 이용 건으로 이어진다.
func TestBrokenFareIdentityAndUnknownOrder(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	r := e.rideFor(userA, "B001", 47*time.Minute)
	e.reconcile()
	e.wantNoMismatch("a due rental")

	if _, err := e.pool.Exec(ctx, `UPDATE rentals SET fare_krw = 1900, updated_at = $2 WHERE id = $1`, r.Id, e.clock.Now()); err != nil {
		t.Fatal(err)
	}
	e.clock.Advance(time.Minute)
	e.reconcile()
	m := e.wantMismatch(billing.MismatchFare, r.Id)
	if m.RentalID != r.Id || m.PGKRW != nil || krw(m.LedgerKRW) != 1600 || m.Detail != "금액 식이 맞지 않음 (이용 건 상태: 미수금): 낸 금액 1,600원, 요금 1,900원" {
		t.Fatalf("mismatch %+v", m)
	}
	if _, err := e.pool.Exec(ctx, `UPDATE rentals SET fare_krw = 1600 WHERE id = $1`, r.Id); err != nil {
		t.Fatal(err)
	}
	e.clock.Advance(time.Hour) // outside the window: it is looked at because it is open
	e.reconcile()
	e.wantNoMismatch("after the fare is right again")

	for _, order := range []string{"not-ours", r.Id + "-x"} { // an order of nobody, and our extra fare approved behind our back
		if _, err := e.app.MockPG.Prepare(ctx, order, 600); err != nil {
			t.Fatal(err)
		}
		if a, err := e.app.MockPG.Approve(ctx, order, pg.MockAuthOK, 600); err != nil || a.Status != port.ApprovalApproved {
			t.Fatalf("%s: %+v %v", order, a, err)
		}
	}
	e.clock.Advance(2 * time.Minute)
	e.reconcile()
	got := map[string]string{}
	for _, m := range e.mismatches() {
		if m.Kind != billing.MismatchPGOnly {
			t.Errorf("kind %s of %s", m.Kind, m.OrderID)
		}
		got[m.OrderID] = m.RentalID
	}
	if want := map[string]string{"not-ours": "", r.Id + "-x": r.Id}; !maps.Equal(got, want) {
		t.Fatalf("mismatches %v, want %v", got, want)
	}

	// 이용자가 추가 요금을 내면 같은 주문이라 다시 승인되지 않고, 원장에 적혀 저절로 해결된다.
	expect(t, e.payExtra(userA, r.Id, pg.MockAuthOK), http.StatusOK, "")
	if n := e.extraApprovals(r.Id); n != 1 {
		t.Fatalf("%d approvals of the extra fare", n)
	}
	e.reconcile()
	e.wantMismatch(billing.MismatchPGOnly, "not-ours")
}

// ---- PG 장애와 대조 범위 ----

// PG가 답하지 않는 동안은 표시도 해결도 하지 않는다. 돌아오면 기본 범위(10분)보다 오래된 거래까지 대조한다.
func TestReconcileAfterPGOutage(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	odd := &oddPG{Mock: e.app.MockPG}
	rec := e.reconcilerWith(odd, io.Discard)
	run := func(want error) {
		t.Helper()
		if err := rec.Reconcile(ctx); !errors.Is(err, want) {
			t.Fatalf("reconcile: %v, want %v", err, want)
		}
	}
	old := e.lateApproval(userA, "B001")
	e.clock.Advance(time.Minute)
	run(nil)
	e.wantMismatch(billing.MismatchPGOnly, old.Id)

	down := errors.New("pg down")
	odd.listErr = down
	during := e.lateApproval(userB, "B002")
	if err := e.app.MockPG.Cancel(ctx, old.Id, 1000); err != nil {
		t.Fatal(err)
	}
	for range 10 {
		e.clock.Advance(3 * time.Minute)
		run(down)
	}
	e.wantMismatch(billing.MismatchPGOnly, old.Id) // neither resolved nor joined by the new one

	// 목록은 돌아왔지만 주문 하나씩은 조회되지 않는다: 목록에 취소로 나온 건은 해결되고, 확인하지 못한 건은 표시하지 않는다.
	odd.listErr, odd.getErr = nil, down
	run(down)
	e.wantNoMismatch("the late approval could not be confirmed")

	odd.getErr = nil
	run(nil)
	e.wantMismatch(billing.MismatchPGOnly, during.Id) // 30 minutes old, and found: the failed runs did not count as covered

	// 목록 범위를 벗어난 열린 건은 조회해야만 안다. 조회가 안 되면 해결로 보지 않는다.
	e.clock.Advance(time.Hour)
	odd.getErr = down
	run(down)
	e.wantMismatch(billing.MismatchPGOnly, during.Id)
}

// PG를 부르지 못해도 이용 건의 금액 식은 확인한다.
func TestFareIdentityIsCheckedWhileThePGIsDown(t *testing.T) {
	e := newEnv(t)
	r := e.payReserved(userA, "B001")
	if _, err := e.pool.Exec(context.Background(), `INSERT INTO ledger_entries (rental_id, kind, amount_krw, recorded_at)
		VALUES ($1, 'credit_earned', 1000, $2)`, r.Id, e.clock.Now()); err != nil {
		t.Fatal(err)
	}
	down := errors.New("pg down")
	if err := e.reconcilerWith(&oddPG{Mock: e.app.MockPG, listErr: down}, io.Discard).Reconcile(context.Background()); !errors.Is(err, down) {
		t.Fatalf("reconcile: %v", err)
	}
	e.wantMismatch(billing.MismatchFare, r.Id)
}

// 목록에 같은 주문이 두 줄이면 어느 줄도 믿지 않고 다시 조회한다. 모르는 상태 값은 어긋남이 아니라 오류다.
func TestReconcileAsksAgainWhenTheListIsUnclear(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	r := e.payReserved(userA, "B001")
	e.clock.Advance(time.Minute)

	odd := &oddPG{Mock: e.app.MockPG}
	rec := e.reconcilerWith(odd, io.Discard)
	if err := rec.Reconcile(ctx); err != nil || odd.gets != 0 {
		t.Fatalf("one agreeing row: %v, asked %d times, want 0", err, odd.gets)
	}
	odd.listTwice = true
	if err := rec.Reconcile(ctx); err != nil || odd.gets != 1 {
		t.Fatalf("two rows: %v, asked %d times, want 1", err, odd.gets)
	}
	e.wantNoMismatch("two rows of one order")

	odd.change = func(_ string, i port.PaymentInfo) port.PaymentInfo { i.State = "partially_cancelled"; return i }
	for _, twice := range []bool{true, false} {
		odd.listTwice = twice
		if err := rec.Reconcile(ctx); err == nil || !strings.Contains(err.Error(), r.Id) || !strings.Contains(err.Error(), "partially_cancelled") {
			t.Fatalf("unknown state: %v", err)
		}
	}
	e.wantNoMismatch("an unknown state")
}

// 모의 PG는 앱을 다시 켜면 주문을 잊는다. 그 전의 원장은 대조하지 않아 거짓 경보가 없고, 켠 뒤의 결제는 대조한다.
func TestReconcileAfterARestartWithTheMockPG(t *testing.T) {
	e := newEnv(t)
	e.payReserved(userA, "B001")
	e.clock.Advance(time.Minute)
	e2 := startApp(t, e.pool, e.clock, nil) // a fresh mock PG
	e2.reconcile()
	e2.wantNoMismatch("payments from before the restart")

	r := e2.lateApproval(userB, "B002")
	e2.clock.Advance(time.Minute)
	e2.reconcile()
	e2.wantMismatch(billing.MismatchPGOnly, r.Id)
}

// 시계가 뒤로 가도(개발용 시계 되돌리기) 대조가 멈추지 않는다.
func TestReconcileAfterTheClockWentBack(t *testing.T) {
	e := newEnv(t)
	if _, err := e.pool.Exec(context.Background(), `INSERT INTO payment_reconcile_state (covered_until) VALUES ($1)`,
		e.clock.Now().Add(5*time.Hour)); err != nil {
		t.Fatal(err)
	}
	r := e.lateApproval(userA, "B001")
	e.clock.Advance(time.Minute)
	e.reconcile()
	e.wantMismatch(billing.MismatchPGOnly, r.Id)
}

// ---- PG 통보 (AD-S001) ----

// 서명이 틀린 통보는 거절되고, 감사 기록에 남고, 상태가 바뀌지 않는다.
func TestForgedPGNoticeChangesNothing(t *testing.T) {
	e := newEnv(t)
	e.app.MockPG.SetLoseNextApproveResponse(true)
	r := e.reserve(userA, "B001")
	expect(t, e.pay(userA, r.Id, pg.MockAuthOK), http.StatusAccepted, "")

	if code := e.postPGNotice(e.secret, r.Id); code != http.StatusUnauthorized { // the manufacturer's secret
		t.Fatalf("forged notice: %d, want 401", code)
	}
	if st := e.state(r.Id); st != rental.PaymentPending {
		t.Fatalf("state changed to %s", st)
	}
	var n int
	if err := e.pool.QueryRow(context.Background(), `SELECT count(*) FROM audit_log
		WHERE actor = 'pg' AND action = 'hook.signature_rejected' AND target = '/hooks/pg'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("audit rows %d (%v), want 1", n, err)
	}
}

// 서명이 맞아도 통보 내용은 믿지 않는다: 승인을 요청하지 않았거나 PG가 승인하지 않은 건은 그대로다.
func TestPGNoticeIsReCheckedNotTrusted(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	waiting := e.reserve(userA, "B001")
	e.pgNotice(waiting.Id, 1) // nobody asked for an approval
	if st := e.state(waiting.Id); st != rental.PaymentPending {
		t.Fatalf("not asked: %s", st)
	}
	now := e.clock.Now()
	if _, err := e.pool.Exec(ctx, `UPDATE rentals SET approval_requested_at = $2, next_check_at = $3 WHERE id = $1`,
		waiting.Id, now, now.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	e.pgNotice(waiting.Id, 1) // asked, but the PG has not approved it
	if st, n := e.state(waiting.Id), len(e.ledgerOf(waiting.Id)); st != rental.PaymentPending || n != 0 {
		t.Fatalf("not approved at the PG: %s, %d ledger rows", st, n)
	}
	var next time.Time
	if err := e.pool.QueryRow(ctx, `SELECT next_check_at FROM rentals WHERE id = $1`, waiting.Id).Scan(&next); err != nil {
		t.Fatal(err)
	}
	if !next.Equal(now.Add(3 * time.Second)) {
		t.Fatalf("the notice moved the job's check to %s", next)
	}
	e.pgNotice("not-ours", 1)

	due := e.rideFor(userB, "B002", 47*time.Minute)
	e.pgNotice(due.Id+"-x", 1) // the extra fare was not asked for
	if st := e.state(due.Id); st != rental.Due {
		t.Fatalf("extra fare not paid: %s", st)
	}
	e.markExtraAsked(due.Id)
	e.pgNotice(due.Id+"-x", 1)
	e.pgNotice(due.Id, 1) // the prepayment's order, recorded long ago
	if st := e.state(due.Id); st != rental.Due {
		t.Fatalf("extra fare not approved at the PG: %s", st)
	}
	e.checkMoney(due.Id)
}

// 우리가 요청하지 않은 승인은 PG가 승인했다고 해도 통보로 받아들이지 않는다. 대조가 찾아 표시한다.
func TestPGNoticeOfAnApprovalNobodyAskedFor(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	due := e.rideFor(userB, "B002", 47*time.Minute)
	waiting := e.reserve(userA, "B001")
	before := map[string]rental.State{waiting.Id: rental.PaymentPending, due.Id: rental.Due}
	for order, amount := range map[string]int64{waiting.Id: 1000, due.Id + "-x": 600} {
		if _, err := e.app.MockPG.Prepare(ctx, order, amount); err != nil {
			t.Fatal(err)
		}
		if a, err := e.app.MockPG.Approve(ctx, order, pg.MockAuthOK, amount); err != nil || a.Status != port.ApprovalApproved {
			t.Fatalf("%s: %+v %v", order, a, err)
		}
		e.pgNotice(order, 2)
	}
	for id, want := range before {
		if st := e.state(id); st != want {
			t.Errorf("%s became %s, want %s", id, st, want)
		}
	}
	if n := len(e.ledgerOf(waiting.Id)); n != 0 {
		t.Errorf("%d ledger rows for a payment nobody asked for", n)
	}
	e.clock.Advance(time.Minute)
	e.reconcile()
	if ms := e.mismatches(); len(ms) != 2 || ms[0].Kind != billing.MismatchPGOnly || ms[1].Kind != billing.MismatchPGOnly {
		t.Fatalf("mismatches %+v, want both approvals", ms)
	}
}

// ---- 주기 작업 연결 ----

// 앱이 켜지면 주기 작업이 설정한 간격으로 대조하고, 늦게 승인된 결제를 찾으면 취소한다.
func TestTheJobReconciles(t *testing.T) {
	e := newEnv(t)
	r := e.lateApproval(userA, "B001")
	e.clock.Advance(time.Minute)
	if d := e.app.Jobs.ReconcileEvery; d != 3*time.Minute {
		t.Fatalf("reconciles every %s, want 3 minutes", d)
	}
	e.app.Jobs.ReconcileEvery = 10 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { e.app.Jobs.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	found := func() (n int) {
		if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM payment_mismatches
			WHERE order_id = $1 AND kind = 'pg_only' AND resolved_at IS NOT NULL`, r.Id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	eventually(t, 5*time.Second, "the job finds and refunds the late approval", func() bool { return found() == 1 })
	if st := e.state(r.Id); st != rental.Refunded {
		t.Fatalf("state %s, want refunded", st)
	}
	e.checkMoney(r.Id)
}
