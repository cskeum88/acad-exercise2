package billing_test

// 탄 뒤의 결제 취소 (8-4단계, F28): 운영자가 고장 신고를 인정하면 선결제와 추가 요금을 모두 되돌린다.
// 카드로 낸 것은 PG 주문 둘(<이용 건 번호>, <이용 건 번호>-x)을 취소하고, 아직 내지 않은 추가 요금은 받지 않는다.

import (
	"context"
	"io"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"campusmobility/internal/adapter/pg"
	"campusmobility/internal/domain/billing"
	"campusmobility/internal/port"
	"campusmobility/internal/shared/store"
	"campusmobility/internal/testkit"
)

// entry appends one ledger row.
func (f *fixture) entry(id, kind string, amount int64, approvalNo *string) {
	f.t.Helper()
	f.exec(`INSERT INTO ledger_entries (rental_id, kind, amount_krw, pg_approval_no, recorded_at) VALUES ($1, $2, $3, $4, $5)`,
		id, kind, amount, approvalNo, f.now)
}

// ride inserts a ride that was returned: a prepayment of 1,000 won, credit of
// it paid with credit, and the extra fare. paidExtra: the card paid it too.
func (f *fixture) ride(id string, credit, extra int64, paidExtra bool) {
	f.t.Helper()
	f.rideWith(id, credit, extra, paidExtra, "A-"+id, "X-"+id)
}

// rideWith is ride with the PG's approval numbers of the prepayment and the extra fare.
func (f *fixture) rideWith(id string, credit, extra int64, paidExtra bool, prepayNo, extraNo string) {
	f.t.Helper()
	state := "settled"
	if extra > 0 && !paidExtra {
		state = "due"
	}
	f.rental(id, state, 1000)
	f.exec(`UPDATE rentals SET credit_used_krw = $2, fare_krw = $3, extra_krw = $4, ride_minutes = 47, locked_at = $5 WHERE id = $1`,
		id, credit, 1000+extra, extra, f.now)
	if credit > 0 {
		f.entry(id, "credit_used", credit, nil)
	}
	if credit < 1000 {
		f.entry(id, "prepay_approved", 1000-credit, &prepayNo)
	}
	if extra > 0 {
		f.entry(id, "extra_due", extra, nil)
	}
	if paidExtra {
		f.entry(id, "extra_paid", extra, &extraNo)
	}
}

// accept moves a ride to refunding or refunded, as the rental module does when
// the operator accepts its fault report.
func (f *fixture) accept(id, state string) {
	f.t.Helper()
	f.exec(`UPDATE rentals SET state = $2, refund_reason = 'fault_accepted', refund_requested_at = $3,
		refunded_at = CASE WHEN $2 = 'refunded' THEN $3::timestamptz END WHERE id = $1`, id, state, f.now)
}

func (f *fixture) startRefund(id string) {
	f.t.Helper()
	f.inTx(func(tx pgx.Tx) error { return f.bill.StartRefund(context.Background(), tx, id, f.now) })
}

func (f *fixture) recordRefund(id string) {
	f.t.Helper()
	f.inTx(func(tx pgx.Tx) error { return f.bill.RecordRefund(context.Background(), tx, id, f.now) })
}

// entries reads the ledger of a rental, with its times in UTC to compare them.
func (f *fixture) entries(id string) []billing.Entry {
	f.t.Helper()
	out, err := f.bill.Entries(context.Background(), id)
	if err != nil {
		f.t.Fatal(err)
	}
	for i := range out {
		out[i].RecordedAt = out[i].RecordedAt.UTC()
	}
	return out
}

func (f *fixture) wantEntries(id string, want ...billing.Entry) {
	f.t.Helper()
	if got := f.entries(id); !slices.Equal(got, want) {
		f.t.Fatalf("ledger of %s:\ngot  %+v\nwant %+v", id, got, want)
	}
}

// 내지 않은 추가 요금은 한 번만 면제하고 적립금 몫은 한 번만 돌려준다. 카드로 낸 것은 여기서 건드리지 않는다.
func TestStartRefundAfterARide(t *testing.T) {
	f := setup(t)
	ridden := f.now.UTC()

	f.ride("owed", 400, 600, false)
	f.now = f.now.Add(time.Hour)
	f.accept("owed", "refunding")
	for range 2 {
		f.startRefund("owed")
	}
	f.wantEntries("owed",
		billing.Entry{Kind: "credit_used", AmountKRW: 400, RecordedAt: ridden},
		billing.Entry{Kind: "prepay_approved", AmountKRW: 600, ApprovalNo: "A-owed", RecordedAt: ridden},
		billing.Entry{Kind: "extra_due", AmountKRW: 600, RecordedAt: ridden},
		billing.Entry{Kind: "credit_earned", AmountKRW: 400, RecordedAt: f.now.UTC()},
		billing.Entry{Kind: "extra_waived", AmountKRW: 600, RecordedAt: f.now.UTC()})
	// 적립금 내역에는 고장 신고를 인정한 것이 이유로 남는다.
	c, err := f.bill.Credits(context.Background(), person, 0)
	if err != nil || c.BalanceKRW != 0 || len(c.Entries) != 2 {
		t.Fatalf("credits %+v %v", c, err)
	}
	if e := c.Entries[0]; !e.Earned || e.AmountKRW != 400 || e.Reason != "fault_accepted" || e.RentalID != "owed" {
		t.Fatalf("the credit given back: %+v", e)
	}

	for _, r := range []struct {
		id        string
		extra     int64
		paidExtra bool
	}{
		{"paid", 600, true}, // the card payment is cancelled at the PG instead
		{"short", 0, false}, // within the base time: no extra fare
	} {
		f.ride(r.id, 0, r.extra, r.paidExtra)
		f.accept(r.id, "refunding")
		before := f.entries(r.id)
		f.startRefund(r.id)
		f.wantEntries(r.id, before...)
	}
}

// ---- PG 주문 둘을 취소하기 ----

// orderPG is the mock PG with single orders it does not answer about. It
// keeps the order numbers asked for, in order.
type orderPG struct {
	*pg.Mock
	silent  map[string]bool
	gets    []string
	cancels []string
}

func (p *orderPG) Get(ctx context.Context, orderID string) (port.PaymentInfo, error) {
	p.gets = append(p.gets, orderID)
	if p.silent[orderID] {
		return port.PaymentInfo{}, pg.ErrDown
	}
	return p.Mock.Get(ctx, orderID)
}

func (p *orderPG) Cancel(ctx context.Context, orderID string, amountKRW int64) error {
	p.cancels = append(p.cancels, orderID)
	return p.Mock.Cancel(ctx, orderID, amountKRW)
}

// withPG connects the billing module to a mock PG that answers on clk.
func (f *fixture) withPG(clk port.Clock) *orderPG {
	p := &orderPG{Mock: pg.NewMock(clk), silent: map[string]bool{}}
	f.bill = billing.New(f.pool, p, slog.New(slog.NewTextHandler(io.Discard, nil)))
	return p
}

// approve approves an order at the mock PG and returns its approval number.
func (f *fixture) approve(p *orderPG, orderID string, amount int64) string {
	f.t.Helper()
	ctx := context.Background()
	if _, err := p.Prepare(ctx, orderID, amount); err != nil {
		f.t.Fatal(err)
	}
	a, err := p.Approve(ctx, orderID, pg.MockAuthOK, amount)
	if err != nil || a.Status != port.ApprovalApproved {
		f.t.Fatalf("approve %s: %+v %v", orderID, a, err)
	}
	return a.ApprovalNo
}

func (p *orderPG) state(t *testing.T, orderID string) port.PaymentState {
	t.Helper()
	info, err := p.Mock.Get(context.Background(), orderID)
	if err != nil {
		t.Fatal(err)
	}
	return info.State
}

func TestCancelPayments(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	p := f.withPG(testkit.NewClock())
	cancel := func(when, id string, want bool, cancels ...string) {
		t.Helper()
		p.cancels = nil
		got, err := f.bill.CancelPayments(ctx, id)
		if err != nil || got != want {
			t.Fatalf("%s: confirmed %v %v, want %v", when, got, err, want)
		}
		if !slices.Equal(p.cancels, cancels) {
			t.Fatalf("%s: cancel requests %v, want %v", when, p.cancels, cancels)
		}
	}
	// paid makes a ride whose card payments the PG approved.
	paid := func(id string, credit, extra int64) {
		t.Helper()
		f.ride(id, credit, extra, extra > 0)
		if credit < 1000 {
			f.approve(p, id, 1000-credit)
		}
		if extra > 0 {
			f.approve(p, id+"-x", extra)
		}
	}

	paid("short", 0, 0)
	cancel("only the prepayment", "short", true, "short")
	paid("both", 0, 600)
	cancel("prepayment and extra fare", "both", true, "both", "both-x")
	cancel("cancelled already", "both", true)
	for _, order := range []string{"both", "both-x"} {
		if st := p.state(t, order); st != port.PaymentCancelled {
			t.Errorf("order %s is %s at the PG", order, st)
		}
	}
	paid("credit", 1000, 600) // the prepayment was paid with credit: the PG knows only the extra fare
	cancel("only the extra fare by card", "credit", true, "credit-x")

	// 하나가 막혀도 다른 하나는 취소한다. 둘 다 확인돼야 끝난 것이다.
	paid("first", 0, 600)
	p.silent["first"] = true
	cancel("no answer about the prepayment", "first", false, "first-x")
	if a, b := p.state(t, "first"), p.state(t, "first-x"); a != port.PaymentApproved || b != port.PaymentCancelled {
		t.Fatalf("prepayment %s, extra fare %s", a, b)
	}
	p.silent["first"] = false
	cancel("the PG answers again", "first", true, "first")

	paid("second", 0, 600)
	p.silent["second-x"] = true
	cancel("no answer about the extra fare", "second", false, "second")
	p.silent["second-x"] = false
	cancel("the PG answers again", "second", true, "second-x")

	// 카드로 낸 것이 없으면 취소됐다고 하지 않는다.
	f.ride("free", 1000, 600, false)
	p.gets, p.cancels = nil, nil
	for name, ask := range map[string]func(context.Context, string) (bool, error){
		"CancelPayments": f.bill.CancelPayments, "PaymentsCancelled": f.bill.PaymentsCancelled,
	} {
		for _, id := range []string{"free", "nobody"} {
			if done, err := ask(ctx, id); done || err == nil || !strings.Contains(err.Error(), id+": no card payment to cancel") {
				t.Errorf("%s(%s): %v %v, want an error", name, id, done, err)
			}
		}
	}
	if len(p.gets)+len(p.cancels) != 0 {
		t.Errorf("the PG was asked about %v, to cancel %v", p.gets, p.cancels)
	}
}

// 묻기만 하고 PG에서 아무것도 바꾸지 않는다.
func TestPaymentsCancelled(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	p := f.withPG(testkit.NewClock())
	f.ride("r1", 0, 600, true)
	f.approve(p, "r1", 1000)
	f.approve(p, "r1-x", 600)

	ask := func(when string, want bool) {
		t.Helper()
		p.gets = nil
		if got, err := f.bill.PaymentsCancelled(ctx, "r1"); err != nil || got != want {
			t.Fatalf("%s: %v %v, want %v", when, got, err, want)
		}
		if !slices.Equal(p.gets, []string{"r1", "r1-x"}) {
			t.Fatalf("%s: asked about %v", when, p.gets)
		}
	}
	ask("both approved", false)
	if a, b := p.state(t, "r1"), p.state(t, "r1-x"); a != port.PaymentApproved || b != port.PaymentApproved {
		t.Fatalf("after asking: prepayment %s, extra fare %s", a, b)
	}
	if err := p.Mock.Cancel(ctx, "r1", 1000); err != nil {
		t.Fatal(err)
	}
	ask("only the prepayment cancelled", false)
	if err := p.Mock.Cancel(ctx, "r1-x", 600); err != nil {
		t.Fatal(err)
	}
	ask("both cancelled", true)
	p.silent["r1"] = true
	ask("no answer about one", false)
	if len(p.cancels) != 0 {
		t.Fatalf("cancel requests %v", p.cancels)
	}
}

// 취소 기록은 승인마다 한 줄, 그 승인의 금액과 승인번호로 한 번만 적는다.
func TestRecordRefundWritesBothPaymentsOnce(t *testing.T) {
	f := setup(t)
	ridden := f.now.UTC()
	f.ride("both", 400, 900, true)
	f.ride("credit", 1000, 600, true)
	f.now = f.now.Add(time.Hour)
	before := f.entries("both")
	for range 2 {
		f.recordRefund("both")
		f.recordRefund("credit")
	}
	f.wantEntries("both", append(before,
		billing.Entry{Kind: "prepay_refunded", AmountKRW: 600, ApprovalNo: "A-both", RecordedAt: f.now.UTC()},
		billing.Entry{Kind: "extra_refunded", AmountKRW: 900, ApprovalNo: "X-both", RecordedAt: f.now.UTC()})...)
	// 선결제를 적립금으로 냈으면 카드로 취소할 것은 추가 요금뿐이다.
	f.wantEntries("credit",
		billing.Entry{Kind: "credit_used", AmountKRW: 1000, RecordedAt: ridden},
		billing.Entry{Kind: "extra_due", AmountKRW: 600, RecordedAt: ridden},
		billing.Entry{Kind: "extra_paid", AmountKRW: 600, ApprovalNo: "X-credit", RecordedAt: ridden},
		billing.Entry{Kind: "extra_refunded", AmountKRW: 600, ApprovalNo: "X-credit", RecordedAt: f.now.UTC()})

	// 추가 요금의 카드 결제가 없으면 추가 요금 취소도 없다.
	f.ride("owed", 0, 600, false)
	f.recordRefund("owed")
	if n, _ := f.ledger("owed", "extra_refunded"); n != 0 {
		t.Fatalf("%d cancels of an extra fare nobody paid", n)
	}
	if n, sum := f.ledger("owed", "prepay_refunded"); n != 1 || sum != 1000 {
		t.Fatalf("prepayment cancelled %d times, %d won", n, sum)
	}
}

// ---- 금액 식 ----

// 고장 신고를 인정한 건은 무엇으로 얼마를 냈든 금액 식이 맞고, 끝나면 확정 요금이 0이다.
func TestFareIdentityOfAFaultRefund(t *testing.T) {
	f := setup(t)
	for _, tt := range []struct {
		id            string
		credit, extra int64
		paidExtra     bool
		card          int64 // paid by card altogether: cancelled at the PG
		refundedOnly  bool  // never refunding: nothing to cancel at the PG
	}{
		{id: "settled-without-extra", card: 1000},
		{id: "extra-by-card", extra: 600, paidExtra: true, card: 1600},
		{id: "extra-waived", extra: 600, card: 1000},
		{id: "all-credit", credit: 1000, refundedOnly: true},
		{id: "all-credit-extra-waived", credit: 1000, extra: 600, refundedOnly: true},
		{id: "all-credit-extra-by-card", credit: 1000, extra: 600, paidExtra: true, card: 600},
		{id: "mixed", credit: 300, card: 700},
		{id: "mixed-extra-waived", credit: 300, extra: 600, card: 700},
		{id: "mixed-extra-by-card", credit: 300, extra: 600, paidExtra: true, card: 1300},
	} {
		t.Run(tt.id, func(t *testing.T) {
			f := &fixture{t: t, pool: f.pool, bill: f.bill, now: f.now}
			f.ride(tt.id, tt.credit, tt.extra, tt.paidExtra)
			if got := f.wantHolds(tt.id); got.FareKRW != 1000+tt.extra {
				t.Fatalf("before: %s", got)
			}
			if !tt.refundedOnly {
				f.accept(tt.id, "refunding")
				f.startRefund(tt.id)
				want := billing.FareIdentity{
					RentalID: tt.id, State: "refunding", CardKRW: tt.card, CreditUsedKRW: tt.credit, CreditedKRW: tt.credit,
					FareKRW: tt.card, // not cancelled at the PG yet
				}
				if got := f.identity(tt.id); !reflect.DeepEqual(got, want) {
					t.Fatalf("refunding:\ngot  %+v\nwant %+v", got, want)
				}
				f.accept(tt.id, "refunded")
				f.recordRefund(tt.id)
			} else {
				f.accept(tt.id, "refunded")
				f.startRefund(tt.id)
			}
			want := billing.FareIdentity{
				RentalID: tt.id, State: "refunded", CardKRW: tt.card, CreditUsedKRW: tt.credit, CreditedKRW: tt.credit,
				RefundedKRW: tt.card, FareKRW: 0, Confirmed: true,
			}
			if got := f.identity(tt.id); !reflect.DeepEqual(got, want) {
				t.Fatalf("refunded:\ngot  %+v\nwant %+v", got, want)
			}
		})
	}
}

// 결제를 취소한 건의 원장이 어긋나면 무엇이 어긋났는지 모두 알린다.
func TestFareIdentityReportsFaultRefundBreaks(t *testing.T) {
	f := setup(t)
	f.exec(`DROP INDEX rentals_one_unsettled_per_user`) // 깨진 건 여럿을 한 사람에게 만든다
	add := func(id string, entries map[string]int64) {
		t.Helper()
		for kind, amount := range entries {
			f.entry(id, kind, amount, nil)
		}
	}
	problems := func(id string, want ...string) {
		t.Helper()
		if got := f.identity(id); !slices.Equal(got.Problems, want) {
			t.Errorf("%s:\ngot  %q\nwant %q", id, got.Problems, want)
		}
	}

	// 운영자가 인정하지 않았는데 추가 요금을 면제함
	f.ride("waived-due", 0, 600, false)
	add("waived-due", map[string]int64{"extra_waived": 600})
	problems("waived-due", "인정한 고장 신고 없이 추가 요금 600원을 받지 않음", "미수금인데 받을 금액이 없음", "낸 금액 1,000원, 요금 1,600원")
	f.refund("waived-unlock", "refunding", 1000, 0)
	add("waived-unlock", map[string]int64{"prepay_approved": 1000, "extra_due": 600, "extra_waived": 600})
	problems("waived-unlock", "인정한 고장 신고 없이 추가 요금 600원을 받지 않음", "타지 않고 결제를 취소했는데 추가 요금이 있음")

	// 미수금이 남음, 낸 추가 요금을 면제까지 함
	f.ride("outstanding", 0, 600, false)
	f.accept("outstanding", "refunding")
	problems("outstanding", "결제를 취소했는데 받을 금액이 600원 남음", "낸 금액 1,600원, 요금 1,000원")
	f.accept("outstanding", "refunded")
	add("outstanding", map[string]int64{"prepay_refunded": 1000})
	problems("outstanding", "결제를 취소했는데 받을 금액이 600원 남음", "낸 금액 600원, 요금 0원")
	f.ride("paid-and-waived", 0, 600, true)
	f.accept("paid-and-waived", "refunding")
	add("paid-and-waived", map[string]int64{"extra_waived": 600})
	problems("paid-and-waived", "결제를 취소했는데 받을 금액이 -600원 남음", "낸 금액 1,000원, 요금 1,600원")

	// 취소한 금액은 합이 맞아도 결제마다 같아야 한다.
	f.ride("swapped", 0, 600, true)
	f.accept("swapped", "refunded")
	add("swapped", map[string]int64{"prepay_refunded": 600, "extra_refunded": 1000})
	problems("swapped", "카드로 낸 금액 1,000원 + 600원, 취소한 금액 600원 + 1,000원")
	f.ride("half", 0, 600, true)
	f.accept("half", "refunded")
	add("half", map[string]int64{"prepay_refunded": 1000})
	problems("half", "카드로 낸 금액 1,000원 + 600원, 취소한 금액 1,000원 + 0원", "낸 금액 600원, 요금 0원")

	// 타지 못한 건(잠금이 풀리지 않음, 늦은 승인)에는 추가 요금이 있을 수 없다.
	for _, reason := range []string{"unlock_failed", "late_approval"} {
		f.refund(reason, "refunding", 1000, 0)
		f.exec(`UPDATE rentals SET refund_reason = $1 WHERE id = $1`, reason)
		add(reason, map[string]int64{"prepay_approved": 1000, "extra_due": 600, "extra_paid": 600})
		problems(reason, "타지 않고 결제를 취소했는데 추가 요금이 있음")
		f.exec(`UPDATE rentals SET refund_reason = 'fault_accepted' WHERE id = $1`, reason)
		problems(reason)
	}

	// 정산 완료인 채로 추가 요금만 취소함
	f.ride("settled-refunded", 0, 600, true)
	add("settled-refunded", map[string]int64{"extra_refunded": 600})
	problems("settled-refunded", "정산 완료 상태인데 원장에 카드 결제 취소가 있음", "낸 금액 1,000원, 요금 1,600원")
}

// 트랜잭션이 되돌려지면 면제도 남지 않는다: 신고의 처리와 함께 적거나 함께 없다.
func TestStartRefundRollsBackWithTheCaller(t *testing.T) {
	f := setup(t)
	f.ride("owed", 400, 600, false)
	before := f.entries("owed")
	err := store.InTx(context.Background(), f.pool, func(tx pgx.Tx) error {
		if err := f.bill.StartRefund(context.Background(), tx, "owed", f.now); err != nil {
			return err
		}
		return context.Canceled // the decision could not be stored
	})
	if err != context.Canceled {
		t.Fatal(err)
	}
	f.wantEntries("owed", before...)
}
