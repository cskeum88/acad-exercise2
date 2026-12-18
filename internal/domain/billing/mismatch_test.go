package billing_test

// 결제 불일치 (F24, F35): 추가 요금 결제를 취소한 주문의 대조, 해결된 목록, 운영자의 확인, 이용 건의 원장.

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"campusmobility/internal/domain/billing"
	"campusmobility/internal/testkit"
)

func (f *fixture) open() []billing.PaymentMismatch {
	f.t.Helper()
	out, err := f.bill.OpenMismatches(context.Background())
	if err != nil {
		f.t.Fatal(err)
	}
	return out
}

func (f *fixture) resolved(limit int) []billing.PaymentMismatch {
	f.t.Helper()
	out, err := f.bill.ResolvedMismatches(context.Background(), limit)
	if err != nil {
		f.t.Fatal(err)
	}
	return out
}

// 취소한 추가 요금은 주문 <이용 건 번호>-x 로 대조한다. 승인한 지 오래됐어도 취소를 적으면 다시 본다.
func TestReconcileTheRefundOfAnExtraFare(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	clk := testkit.NewClock()
	p := f.withPG(clk)
	for _, id := range []string{"good", "bad"} {
		f.rideWith(id, 0, 600, true, f.approve(p, id, 1000), f.approve(p, id+"-x", 600))
	}

	rec := billing.NewReconciler(f.bill, clk, billing.DefaultReconcileConfig())
	reconcile := func(after time.Duration) {
		t.Helper()
		clk.Advance(after)
		if err := rec.Reconcile(ctx); err != nil {
			t.Fatal(err)
		}
	}
	reconcile(2 * time.Minute)
	if got := f.open(); len(got) != 0 {
		t.Fatalf("before the refund: %+v", got)
	}

	// 이틀 뒤에 고장 신고를 인정한다. bad 는 추가 요금이 PG에서 취소되지 않았는데 원장에는 취소로 적혔다.
	clk.Advance(48 * time.Hour)
	f.now = clk.Now()
	for _, id := range []string{"good", "bad"} {
		f.accept(id, "refunding")
		f.startRefund(id)
	}
	if done, err := f.bill.CancelPayments(ctx, "good"); !done || err != nil {
		t.Fatalf("cancel: %v %v", done, err)
	}
	if err := p.Mock.Cancel(ctx, "bad", 1000); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"good", "bad"} {
		f.accept(id, "refunded")
		f.recordRefund(id)
	}
	reconcile(2 * time.Minute)
	found := clk.Now()
	got := f.open()
	if len(got) != 1 {
		t.Fatalf("mismatches %+v, want only the extra fare of bad", got)
	}
	m := got[0]
	if m.OrderID != "bad-x" || m.RentalID != "bad" || m.Kind != billing.MismatchPGNotCancelled || *m.PGKRW != 600 || *m.LedgerKRW != 600 ||
		m.Detail != "원장에는 카드 결제 600원을 취소했다고 적었는데 PG에는 승인으로 남아 있음 (이용 건 상태: 결제 취소됨)" ||
		!m.FirstSeenAt.Equal(found) || m.CheckedAt != nil || m.CheckedBy != "" || m.CheckNote != "" {
		t.Fatalf("mismatch %+v", m)
	}

	// 운영자가 확인하고 적어도 열려 있고, 다시 찾아도 적은 것이 남는다.
	if _, err := f.bill.CheckMismatch(ctx, "kim", m.ID, "PG에 문의함", found); err != nil {
		t.Fatal(err)
	}
	reconcile(3 * time.Minute)
	if got := f.open(); len(got) != 1 || got[0].ID != m.ID || got[0].CheckNote != "PG에 문의함" || !got[0].LastSeenAt.Equal(clk.Now()) {
		t.Fatalf("found again: %+v", got)
	}
	// PG에서 취소하면 저절로 해결된다.
	if err := p.Mock.Cancel(ctx, "bad-x", 600); err != nil {
		t.Fatal(err)
	}
	reconcile(3 * time.Minute)
	if got := f.open(); len(got) != 0 {
		t.Fatalf("after the cancel: %+v", got)
	}
	done := f.resolved(10)
	if len(done) != 1 || done[0].ID != m.ID || done[0].ResolvedAt == nil || !done[0].ResolvedAt.Equal(clk.Now()) || done[0].CheckNote != "PG에 문의함" {
		t.Fatalf("resolved: %+v", done)
	}
}

// mismatch inserts a disagreement; resolvedAfter < 0: still open.
func (f *fixture) mismatch(orderID string, resolvedAfter time.Duration) int64 {
	f.t.Helper()
	var at *time.Time
	if resolvedAfter >= 0 {
		v := f.now.Add(resolvedAfter)
		at = &v
	}
	var id int64
	if err := f.pool.QueryRow(context.Background(), `INSERT INTO payment_mismatches (order_id, kind, pg_krw, detail, first_seen_at, last_seen_at, resolved_at)
		VALUES ($1, 'pg_only', 1000, 'x', $2, $2, $3) RETURNING id`, orderID, f.now, at).Scan(&id); err != nil {
		f.t.Fatal(err)
	}
	return id
}

// 해결된 것은 나중에 해결된 것부터 정한 개수까지. 열린 것은 들어 있지 않다.
func TestResolvedMismatches(t *testing.T) {
	f := setup(t)
	if got := f.resolved(10); len(got) != 0 {
		t.Fatalf("nothing resolved yet: %+v", got)
	}
	f.mismatch("second", 2*time.Minute)
	f.mismatch("open", -1)
	f.mismatch("last", 3*time.Minute)
	f.mismatch("first", time.Minute)
	f.mismatch("last-too", 3*time.Minute) // the same moment: the later row first
	orders := func(ms []billing.PaymentMismatch) []string {
		var out []string
		for _, m := range ms {
			out = append(out, m.OrderID)
		}
		return out
	}
	if got := orders(f.resolved(10)); !slices.Equal(got, []string{"last-too", "last", "second", "first"}) {
		t.Errorf("resolved %v", got)
	}
	if got := orders(f.resolved(3)); !slices.Equal(got, []string{"last-too", "last", "second"}) {
		t.Errorf("the latest 3: %v", got)
	}
	if got := orders(f.open()); !slices.Equal(got, []string{"open"}) {
		t.Errorf("open %v", got)
	}
}

// 확인은 적기만 한다: 다시 적으면 마지막 것이 남고, 열려 있는지·금액·원장·이용 건은 그대로다.
func TestCheckMismatch(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	f.ride("r1", 0, 600, false)
	id, other, done := f.mismatch("r1", -1), f.mismatch("other", -1), f.mismatch("done", time.Minute)
	rest := func() string { // everything but the note
		t.Helper()
		var s string
		if err := f.pool.QueryRow(ctx, `SELECT concat_ws(E'\n',
			(SELECT jsonb_agg(to_jsonb(m) - 'checked_at' - 'checked_by' - 'check_note' ORDER BY id) FROM payment_mismatches m),
			(SELECT jsonb_agg(to_jsonb(l) ORDER BY id) FROM ledger_entries l),
			(SELECT jsonb_agg(to_jsonb(r) ORDER BY id) FROM rentals r))`).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	before := rest()

	check := func(id int64, admin, note string, at time.Time) {
		t.Helper()
		got, err := f.bill.CheckMismatch(ctx, admin, id, note, at)
		if err != nil || got.ID != id || got.CheckedAt == nil || !got.CheckedAt.Equal(at) || got.CheckedBy != admin || got.CheckNote != note {
			t.Fatalf("check %d: %+v %v", id, got, err)
		}
	}
	check(id, "kim", "PG에 문의함", f.now.Add(time.Minute))
	check(id, "lee", "PG가 취소했다고 답함", f.now.Add(time.Hour))
	check(done, "kim", "이미 해결됨", f.now.Add(time.Hour))

	open := f.open()
	if len(open) != 2 || open[0].ID != id || open[0].ResolvedAt != nil || open[0].CheckedBy != "lee" || open[0].CheckNote != "PG가 취소했다고 답함" ||
		!open[0].CheckedAt.Equal(f.now.Add(time.Hour)) {
		t.Fatalf("open after two checks: %+v", open)
	}
	if open[1].ID != other || open[1].CheckedAt != nil || open[1].CheckedBy != "" || open[1].CheckNote != "" {
		t.Fatalf("the other one: %+v", open[1])
	}
	if _, err := f.bill.CheckMismatch(ctx, "kim", done+100, "없는 번호", f.now); !errors.Is(err, billing.ErrMismatchNotFound) {
		t.Fatalf("unknown id: %v", err)
	}
	if got := rest(); got != before {
		t.Fatalf("a check changed more than its note:\nbefore %s\nafter  %s", before, got)
	}
}

// 원장은 적은 순서대로, 그 이용 건의 것만. 시각이 뒤섞여도 적은 순서다.
func TestEntries(t *testing.T) {
	f := setup(t)
	f.ride("r1", 0, 600, false)
	f.ride("r2", 1000, 0, false)
	t0 := f.now.UTC()
	f.now = f.now.Add(-time.Hour) // the development clock went back
	no := "X-9"
	f.entry("r1", "extra_paid", 600, &no)
	f.wantEntries("r1",
		billing.Entry{Kind: "prepay_approved", AmountKRW: 1000, ApprovalNo: "A-r1", RecordedAt: t0},
		billing.Entry{Kind: "extra_due", AmountKRW: 600, RecordedAt: t0},
		billing.Entry{Kind: "extra_paid", AmountKRW: 600, ApprovalNo: "X-9", RecordedAt: f.now.UTC()})
	f.wantEntries("r2", billing.Entry{Kind: "credit_used", AmountKRW: 1000, RecordedAt: t0})
	if got, err := f.bill.Entries(context.Background(), "nobody"); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("an unknown rental: %v %v, want an empty list", got, err)
	}
}
