package skeleton_test

// 8-4단계 관리자 화면 조회 (docs/implementation-plan.md 2장 8단계, F21, F23~F27, AD-S002, api/admin.yaml).
//
//   - 이용 이력은 학번·교번, 자전거, 상태로 찾고 쪽을 넘긴다. 누구의 건인지는 따로 눌러야 보인다
//   - 모든 조회와 변경은 감사 기록에 남는다. 개인정보 조회는 보여 주기 전에 남기고, 남기지 못하면 보여 주지 않는다
//   - 결제 불일치, 미수금, 이상 상황, 요금 규칙 오류를 본다

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"campusmobility/internal/adapter/pg"
	"campusmobility/internal/domain/rental"
	"campusmobility/internal/entry/admin"
	"campusmobility/internal/entry/public"
	"campusmobility/internal/shared/audit"
	"campusmobility/internal/shared/feerule"
	"campusmobility/internal/wiring"
)

func (o *operator) search(q admin.RentalSearch) admin.AdminRentalList {
	o.e.t.Helper()
	return ask[admin.AdminRentalList](o, "POST", "/rentals/search", q)
}

func rentalIDs(l admin.AdminRentalList) []string {
	out := make([]string, 0, len(l.Rentals))
	for _, r := range l.Rentals {
		out = append(out, r.Id)
	}
	return out
}

func some[T any](v T) *T { return &v }

// ---- 이용 이력 (F23) ----

func TestRentalSearch(t *testing.T) {
	e, o := newDesk(t, nil)
	first := e.rideFor(userA, "B001", 10*time.Minute)
	e.clock.Advance(time.Minute)
	owed := e.rideFor(userA, "B002", 47*time.Minute)
	e.clock.Advance(time.Minute)
	other := e.ride(userB, "B001")
	e.clock.Advance(time.Minute)
	waiting := e.reserve("20260003", "B003")

	for name, tt := range map[string]struct {
		q    admin.RentalSearch
		want []string
	}{
		"everything":         {admin.RentalSearch{}, []string{waiting.Id, other.Id, owed.Id, first.Id}},
		"one person":         {admin.RentalSearch{LoginId: some(" 20260001 ")}, []string{owed.Id, first.Id}},
		"one bike":           {admin.RentalSearch{BikeId: some("B001")}, []string{other.Id, first.Id}},
		"one state":          {admin.RentalSearch{States: &[]admin.RentalState{admin.RentalStateDue}}, []string{owed.Id}},
		"two states":         {admin.RentalSearch{States: &[]admin.RentalState{admin.RentalStateInUse, admin.RentalStateSettled}}, []string{other.Id, first.Id}},
		"person and bike":    {admin.RentalSearch{LoginId: some("20260001"), BikeId: some("B001")}, []string{first.Id}},
		"nothing fits":       {admin.RentalSearch{BikeId: some("B010")}, []string{}},
		"blank fields":       {admin.RentalSearch{LoginId: some("  "), BikeId: some("")}, []string{waiting.Id, other.Id, owed.Id, first.Id}},
		"no state is picked": {admin.RentalSearch{States: &[]admin.RentalState{}}, []string{waiting.Id, other.Id, owed.Id, first.Id}},
	} {
		l := o.search(tt.q)
		if !slices.Equal(rentalIDs(l), tt.want) || l.Next != nil {
			t.Errorf("%s: %v, next %v, want %v", name, rentalIDs(l), l.Next, tt.want)
		}
	}
	// 금액과 시각은 사용자가 보는 것과 같다.
	got := o.search(admin.RentalSearch{BikeId: some("B002")}).Rentals[0]
	if krw(got.FareKrw) != 1600 || krw(got.ExtraKrw) != 600 || got.PrepayKrw != 1000 || got.CardKrw != 1000 || *got.RideMinutes != 47 ||
		!got.LockedAt.Equal(*owed.LockedAt) || got.ReservedAt == nil || got.UnlockRequestedAt == nil || got.FeeRuleVersion != 1 {
		t.Fatalf("%+v", got)
	}

	o.refused("POST", "/rentals/search", admin.RentalSearch{LoginId: some("29999999")}, http.StatusNotFound, "PERSON_NOT_FOUND")
	o.refused("POST", "/rentals/search", admin.RentalSearch{Before: some("nothing")}, http.StatusNotFound, "RENTAL_NOT_FOUND")
}

// 예약한 시각이 같은 건이 쪽 사이에 걸려도 빠지거나 겹치지 않는다.
func TestRentalSearchPages(t *testing.T) {
	e, o := newDesk(t, nil)
	ctx := context.Background()
	who := []string{e.person(userA), e.person(userB)}
	var want, wantA []string
	for i := range 2*rental.SearchPage + 5 {
		id := fmt.Sprintf("r%03d", i)
		at := e.clock.Now().Add(time.Duration(i/7) * time.Minute) // seven at a time
		bike := "B001"
		if i < rental.SearchPage {
			bike = "B002" // exactly one page of it
		}
		if _, err := e.pool.Exec(ctx, `INSERT INTO rentals (id, user_id, bike_id, state, prepay_krw, fee_rule_version, created_at, payment_deadline, ended_at, end_reason, updated_at)
			VALUES ($1, $2, $4, 'cancelled', 1000, 1, $3, $3, $3, 'payment_timeout', $3)`, id, who[i%2], at, bike); err != nil {
			t.Fatal(err)
		}
		want = append(want, id)
		if i%2 == 0 {
			wantA = append(wantA, id)
		}
	}
	slices.Reverse(want)
	slices.Reverse(wantA)
	for name, tt := range map[string]struct {
		q    admin.RentalSearch
		want []string
	}{"everything": {admin.RentalSearch{}, want}, "one person": {admin.RentalSearch{LoginId: some(userA)}, wantA}} {
		var got []string
		for q := tt.q; ; {
			l := o.search(q)
			if len(l.Rentals) > rental.SearchPage {
				t.Fatalf("%s: a page of %d", name, len(l.Rentals))
			}
			got = append(got, rentalIDs(l)...)
			if l.Next == nil {
				break
			}
			q.Before = l.Next
		}
		if !slices.Equal(got, tt.want) {
			t.Errorf("%s: %v, want %v", name, got, tt.want)
		}
	}
	if l := o.search(admin.RentalSearch{BikeId: some("B002")}); len(l.Rentals) != rental.SearchPage || l.Next != nil {
		t.Errorf("one full page: %d rentals, next %v, want %d and no next page", len(l.Rentals), l.Next, rental.SearchPage)
	}
}

// 한 건을 열면 원장이 적힌 순서대로 보인다. 누구의 건인지는 응답 어디에도 없다.
func TestRentalDetailWithItsLedger(t *testing.T) {
	e, o := newDesk(t, nil)
	e.earnCredit(userA, "B002")
	id := e.rentalRide(userA, "B001", 47*time.Minute)
	expect(t, e.payExtra(userA, id, pg.MockAuthOK), http.StatusOK, "")
	e.reported(userA, id, public.Chain, "뻑뻑해요")
	r := o.do("GET", "/admin/api/v1/rentals/"+id, nil)
	expect(t, r, http.StatusOK, "")
	if r.header.Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control %q", r.header.Get("Cache-Control"))
	}
	for _, personal := range []string{userA, e.personOf(id)} {
		if bytes.Contains(r.body, []byte(personal)) {
			t.Fatalf("the answer says whose it is (%s): %s", personal, r.body)
		}
	}
	d := decode[admin.AdminRentalDetail](t, r)
	var kinds []admin.LedgerEntryKind
	for _, l := range d.Ledger {
		kinds = append(kinds, l.Kind)
		if card := l.Kind == admin.ExtraPaid; card != (l.ApprovalNo != nil) || !l.RecordedAt.Equal(e.clock.Now()) && card {
			t.Fatalf("%+v", l)
		}
	}
	if !slices.Equal(kinds, []admin.LedgerEntryKind{admin.CreditUsed, admin.ExtraDue, admin.ExtraPaid}) {
		t.Fatalf("ledger %v", kinds)
	}
	if d.Rental.CreditUsedKrw != 1000 || d.Rental.CardKrw != 0 || d.Rental.ExtraPaidAt == nil || len(d.Rental.FaultReports) != 1 ||
		*d.Rental.FaultReports[0].Note != "뻑뻑해요" || d.CanEndRide || d.CanRetryRefund {
		t.Fatalf("%+v", d)
	}
	o.refused("GET", "/rentals/nothing", nil, http.StatusNotFound, "RENTAL_NOT_FOUND")
}

// ---- 개인정보 조회 (AD-S002) ----

func TestWhoseRentalIsShownOnlyAfterItIsRecorded(t *testing.T) {
	e, o := newDesk(t, nil)
	r := e.rideFor(userA, "B001", 5*time.Minute)
	if n := len(e.audits(audit.ActionAdminPersonViewed)); n != 0 {
		t.Fatalf("%d views recorded before anybody looked", n)
	}
	p := ask[admin.AdminPerson](o, "GET", "/rentals/"+r.Id+"/person", nil)
	if p.LoginId == nil || *p.LoginId != userA || p.Name == nil || *p.Name == "" || p.Kind != admin.Student || p.Erased {
		t.Fatalf("%+v", p)
	}
	o.search(admin.RentalSearch{LoginId: some(userA)})
	o.refused("POST", "/rentals/search", admin.RentalSearch{LoginId: some("29999999")}, http.StatusNotFound, "PERSON_NOT_FOUND")
	who := "person:" + e.personOf(r.Id)
	rows := e.audits(audit.ActionAdminPersonViewed)
	if len(rows) != 3 || rows[0].Target != who || rows[0].Detail != "rental:"+r.Id || rows[1].Target != who || rows[1].Detail != "학번·교번으로 찾음" ||
		rows[2].Target != "" || rows[2].Result != audit.ResultRejected {
		t.Fatalf("audit %+v", rows)
	}
	for _, row := range rows {
		if row.Actor != adminID {
			t.Fatalf("audit %+v", row)
		}
		fromTestClient(t, row)
	}
	// 감사 기록에는 학번도 이름도 적지 않는다.
	for _, personal := range []string{userA, "29999999", *p.Name} {
		if n := e.mentions("audit_log", personal); n != 0 {
			t.Fatalf("%d audit rows hold %q", n, personal)
		}
	}

	// 파기한 사람은 구분(학생)만 남는다. 그것을 본 것도 기록한다.
	if _, err := e.pool.Exec(context.Background(), `UPDATE people SET login_id = NULL, name = NULL, erased_at = $1`, e.clock.Now()); err != nil {
		t.Fatal(err)
	}
	if p = ask[admin.AdminPerson](o, "GET", "/rentals/"+r.Id+"/person", nil); !p.Erased || p.LoginId != nil || p.Name != nil || p.Kind != admin.Student {
		t.Fatalf("erased: %+v", p)
	}
	if n := len(e.audits(audit.ActionAdminPersonViewed)); n != 4 {
		t.Fatalf("%d views recorded, want 4", n)
	}
	o.refused("GET", "/rentals/nothing/person", nil, http.StatusNotFound, "RENTAL_NOT_FOUND")

	// 감사 기록에 남기지 못하면 보여 주지 않는다.
	if _, err := e.pool.Exec(context.Background(), `ALTER TABLE audit_log RENAME TO audit_log_gone`); err != nil {
		t.Fatal(err)
	}
	if res := o.do("GET", "/admin/api/v1/rentals/"+r.Id+"/person", nil); res.status != http.StatusInternalServerError || bytes.Contains(res.body, []byte("student")) {
		t.Fatalf("shown without a record: %d %s", res.status, res.body)
	}
}

// 화면마다 본 것이 하나씩 남는다. 메뉴의 숫자만 남기지 않는다.
func TestEveryViewIsRecorded(t *testing.T) {
	e, o := newDesk(t, nil)
	r := e.rideFor(userA, "B001", 5*time.Minute)
	for _, v := range []struct{ method, path, target string }{
		{"GET", "/bikes", "bikes"},
		{"POST", "/rentals/search", "rentals"},
		{"GET", "/rentals/" + r.Id, "rental:" + r.Id},
		{"GET", "/faults", "faults"},
		{"GET", "/payments/unpaid", "payments"},
		{"GET", "/payments/mismatches", "payments"},
		{"GET", "/alerts", "alerts"},
		{"GET", "/fee-rules", "fee-rules"},
		{"GET", "/audit", "audit"},
		{"GET", "/attention", ""},
	} {
		before := len(e.audits(audit.ActionAdminViewed))
		var body any
		if v.method == "POST" {
			body = admin.RentalSearch{}
		}
		expect(t, o.do(v.method, "/admin/api/v1"+v.path, body), http.StatusOK, "")
		rows := e.audits(audit.ActionAdminViewed)[before:]
		switch {
		case v.target == "" && len(rows) == 0:
		case v.target != "" && len(rows) == 1 && rows[0].Target == v.target && rows[0].Actor == adminID && rows[0].Result == audit.ResultOK:
		default:
			t.Errorf("%s: recorded %+v, want one view of %q", v.path, rows, v.target)
		}
	}
}

// ---- 감사 기록 (F26) ----

func TestAuditLogIsSearched(t *testing.T) {
	e, o := newDesk(t, nil)
	begin := e.clock.Now()
	r := e.rideFor(userA, "B001", 5*time.Minute)
	ask[admin.AdminPerson](o, "GET", "/rentals/"+r.Id+"/person", nil)
	e.clock.Advance(time.Hour)
	later := e.clock.Now()
	ask[admin.AdminBike](o, "POST", "/bikes/B001/suspend", admin.ReasonRequest{Reason: "점검"})
	ask[admin.AdminBike](o, "POST", "/bikes/B001/resume", admin.ReasonRequest{Reason: "점검 끝"})
	if code := e.postPGNotice([]byte("wrong"), r.Id); code != http.StatusUnauthorized {
		t.Fatalf("a forged notice: %d", code)
	}
	expect(t, e.operator().login("wrong-password", ""), http.StatusUnauthorized, "")

	list := func(q url.Values) []string {
		t.Helper()
		var out []string
		for _, a := range ask[admin.AuditList](o, "GET", "/audit?"+q.Encode(), nil).Entries {
			out = append(out, a.Action)
		}
		return out
	}
	want := func(what string, q url.Values, want ...string) {
		t.Helper()
		if got := list(q); !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", what, got, want)
		}
	}
	want("personal data", url.Values{"category": {"personal"}}, audit.ActionAdminPersonViewed)
	want("changes", url.Values{"category": {"changes"}}, audit.ActionAdminBikeResumed, audit.ActionAdminBikeSuspended)
	want("rejected", url.Values{"category": {"rejected"}}, audit.ActionAdminLoginRejected, audit.ActionHookSignatureRejected)
	want("logins", url.Values{"category": {"access"}}, audit.ActionAdminLoginRejected, audit.ActionAdminOTPEnrolled, audit.ActionAdminOTPSetupIssued, audit.ActionServerStarted)
	want("changes before", url.Values{"category": {"changes"}, "to": {later.Format(time.RFC3339Nano)}})
	want("logins since", url.Values{"category": {"access"}, "from": {later.Format(time.RFC3339Nano)}}, audit.ActionAdminLoginRejected)
	want("the system", url.Values{"actor": {audit.ActorSystem}}, audit.ActionServerStarted)
	want("nobody", url.Values{"actor": {"lee"}})
	all := list(url.Values{"from": {begin.Format(time.RFC3339Nano)}})
	if len(all) < 8 || !slices.Contains(all, audit.ActionAdminViewed) || !slices.Contains(all, audit.ActionAdminBikeResumed) {
		t.Errorf("everything: %v", all)
	}
	o.refused("GET", "/audit?category=other", nil, http.StatusBadRequest, "BAD_REQUEST")

	entry := ask[admin.AuditList](o, "GET", "/audit?category=changes", nil).Entries[0]
	if entry.Actor != adminID || entry.Target != "B001" || entry.Detail != "점검 끝" || entry.Result != admin.AuditEntryResultOk ||
		!entry.At.Equal(later) || !strings.HasPrefix(entry.RemoteAddr, "127.0.0.1:") {
		t.Fatalf("%+v", entry)
	}

	// 쪽을 넘겨도 빠지거나 겹치지 않는다. 보는 동안 쌓인 기록은 첫 쪽에만 나온다.
	for range audit.SearchPage {
		if err := e.app.Audit.Viewed(context.Background(), "lee", "bikes"); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.app.Audit.Viewed(context.Background(), "lee", "faults"); err != nil {
		t.Fatal(err)
	}
	one := ask[admin.AuditList](o, "GET", "/audit?actor=lee", nil)
	if len(one.Entries) != audit.SearchPage || one.Next == nil || one.Entries[0].Target != "faults" {
		t.Fatalf("%d entries, next %v", len(one.Entries), one.Next)
	}
	two := ask[admin.AuditList](o, "GET", fmt.Sprintf("/audit?actor=lee&before=%d", *one.Next), nil)
	if len(two.Entries) != 1 || two.Next != nil || two.Entries[0].Id >= one.Entries[audit.SearchPage-1].Id {
		t.Fatalf("second page %+v", two)
	}
}

// 200자 사유와 앞에 붙는 번호가 감사 기록에서 잘리지 않는다.
func TestALongReasonIsRecordedWhole(t *testing.T) {
	e, o := newDesk(t, nil)
	r := e.ride(userA, "B001")
	reason := strings.Repeat("잠", 200)
	ask[admin.AdminRentalDetail](o, "POST", "/rentals/"+r.Id+"/end", admin.EndRideRequest{Reason: reason})
	if rows := e.audits(audit.ActionAdminRideEnded); len(rows) != 1 || rows[0].Detail != "B001 · 요금: 지금까지 · "+reason {
		t.Fatalf("audit %+v", rows)
	}
	o.refused("POST", "/rentals/"+r.Id+"/end", admin.EndRideRequest{Reason: reason + "잠"}, http.StatusBadRequest, "REASON_REQUIRED")
}

// ---- 미수금과 결제 불일치 (F24) ----

func TestUnpaidExtraFares(t *testing.T) {
	e, o := newDesk(t, nil)
	if u := ask[admin.UnpaidList](o, "GET", "/payments/unpaid", nil); u.Total != 0 || u.TotalKrw != 0 || u.Rentals == nil || len(u.Rentals) != 0 {
		t.Fatalf("nothing is owed: %+v", u)
	}
	a := e.rideFor(userA, "B001", 47*time.Minute) // 600원
	b := e.rideFor(userB, "B002", 31*time.Minute) // 300원
	e.rideFor("20260003", "B003", 5*time.Minute)
	u := ask[admin.UnpaidList](o, "GET", "/payments/unpaid", nil)
	if u.Total != 2 || u.TotalKrw != 900 || len(u.Rentals) != 2 || u.Rentals[0].Id != a.Id || u.Rentals[1].Id != b.Id {
		t.Fatalf("%+v", u)
	}
	if n := ask[admin.Attention](o, "GET", "/attention", nil).UnpaidRentals; n != 2 {
		t.Fatalf("the menu says %d", n)
	}
	expect(t, e.payExtra(userA, a.Id, pg.MockAuthOK), http.StatusOK, "")
	if u = ask[admin.UnpaidList](o, "GET", "/payments/unpaid", nil); u.Total != 1 || u.TotalKrw != 300 {
		t.Fatalf("after one payment: %+v", u)
	}
}

// 어긋난 건을 확인하고 적는다. 적어도 어긋난 것은 그대로이고, 맞춰지면 저절로 해결된 쪽으로 간다.
func TestMismatchIsCheckedByAnOperator(t *testing.T) {
	e, o := newDesk(t, nil)
	ctx := context.Background()
	if _, err := e.app.MockPG.Prepare(ctx, "ghost", 1000); err != nil { // an order we never made
		t.Fatal(err)
	}
	if _, err := e.app.MockPG.Approve(ctx, "ghost", pg.MockAuthOK, 1000); err != nil {
		t.Fatal(err)
	}
	e.clock.Advance(2 * time.Minute) // an approval this young could still be on its way to us
	e.reconcile()
	list := ask[admin.MismatchList](o, "GET", "/payments/mismatches", nil)
	if len(list.Open) != 1 || len(list.Resolved) != 0 || list.Open[0].OrderId != "ghost" || list.Open[0].Kind != admin.PgOnly ||
		list.Open[0].RentalId != nil || krw(list.Open[0].PgKrw) != 1000 || list.Open[0].LedgerKrw != nil || list.Open[0].CheckedAt != nil {
		t.Fatalf("%+v", list)
	}
	count := func() int { t.Helper(); return ask[admin.Attention](o, "GET", "/attention", nil).UncheckedMismatches }
	if n := count(); n != 1 {
		t.Fatalf("the menu says %d", n)
	}
	path := fmt.Sprintf("/payments/mismatches/%d/check", list.Open[0].Id)
	o.refused("POST", path, admin.ReasonRequest{Reason: " "}, http.StatusBadRequest, "REASON_REQUIRED")
	o.refused("POST", "/payments/mismatches/999/check", admin.ReasonRequest{Reason: "x"}, http.StatusNotFound, "MISMATCH_NOT_FOUND")
	m := ask[admin.Mismatch](o, "POST", path, admin.ReasonRequest{Reason: " PG 시험 결제 "})
	if m.CheckedAt == nil || !m.CheckedAt.Equal(e.clock.Now()) || *m.CheckedBy != adminID || *m.CheckNote != "PG 시험 결제" || m.ResolvedAt != nil {
		t.Fatalf("%+v", m)
	}
	if n := count(); n != 0 {
		t.Fatalf("the menu says %d after the check", n)
	}
	if rows := e.audits(audit.ActionAdminMismatchChecked); len(rows) != 1 || rows[0].Target != fmt.Sprintf("mismatch:%d", m.Id) || rows[0].Detail != "PG 시험 결제" {
		t.Fatalf("audit %+v", rows)
	}
	// 다시 대조해도 적은 것은 남고, PG에서 취소하면 해결된다.
	e.reconcile()
	if list = ask[admin.MismatchList](o, "GET", "/payments/mismatches", nil); len(list.Open) != 1 || list.Open[0].CheckNote == nil {
		t.Fatalf("reconciled again: %+v", list)
	}
	if err := e.app.MockPG.Cancel(ctx, "ghost", 1000); err != nil {
		t.Fatal(err)
	}
	e.reconcile()
	list = ask[admin.MismatchList](o, "GET", "/payments/mismatches", nil)
	if len(list.Open) != 0 || len(list.Resolved) != 1 || list.Resolved[0].ResolvedAt == nil || *list.Resolved[0].CheckNote != "PG 시험 결제" {
		t.Fatalf("after the cancel: %+v", list)
	}
}

// 목록은 정한 수까지만 준다: 미수금 100건(오래된 것부터), 처리한 신고 50건과 해결된 불일치 20건(최근 것부터).
// 미수금의 수와 합계, 처리할 신고는 자르지 않는다.
func TestLongListsAreCut(t *testing.T) {
	e, o := newDesk(t, nil)
	r := e.rideFor(userA, "B001", 47*time.Minute) // 600원, 가장 오래된 미수금
	fill := func(sql string, args ...any) {
		t.Helper()
		if _, err := e.pool.Exec(context.Background(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	now := e.clock.Now()
	fill(`INSERT INTO people (id, login_id, name, kind, created_at)
		SELECT 'p_' || n, 'many' || n, '여럿', 'student', $1 FROM generate_series(1, 100) n`, now)
	fill(`INSERT INTO rentals (id, user_id, bike_id, state, prepay_krw, created_at, payment_deadline, updated_at, started_at, locked_at,
			ride_minutes, fare_krw, extra_krw, fee_rule_version)
		SELECT 'many-' || n, 'p_' || n, bike_id, state, prepay_krw, $2, $2, $2, started_at, $2::timestamptz + n * interval '1 second',
			ride_minutes, fare_krw, extra_krw, fee_rule_version FROM rentals, generate_series(1, 100) n WHERE id = $1`, r.Id, now)
	fill(`INSERT INTO fault_reports (rental_id, bike_id, kind, reported_at, resolved_at, resolved_by, refund_accepted, resolution_note)
		SELECT 'many-' || n, 'B001', 'chain', $1, $1::timestamptz + n * interval '1 second', 'kim', false, '기름칠' FROM generate_series(1, 51) n`, now)
	fill(`INSERT INTO fault_reports (rental_id, bike_id, kind, reported_at)
		SELECT 'many-' || n, 'B001', 'tire', $1 FROM generate_series(1, 51) n`, now)
	fill(`INSERT INTO payment_mismatches (order_id, kind, detail, first_seen_at, last_seen_at, resolved_at)
		SELECT 'ghost-' || n, 'pg_only', '-', $1, $1, $1::timestamptz + n * interval '1 second' FROM generate_series(1, 21) n`, now)

	if u := ask[admin.UnpaidList](o, "GET", "/payments/unpaid", nil); u.Total != 101 || u.TotalKrw != 101*600 || len(u.Rentals) != 100 ||
		u.Rentals[0].Id != r.Id || u.Rentals[99].Id != "many-99" {
		t.Fatalf("unpaid: total %d, %d won, %d listed", u.Total, u.TotalKrw, len(u.Rentals))
	}
	if f := ask[admin.AdminFaultList](o, "GET", "/faults", nil); len(f.Open) != 51 || len(f.Resolved) != 50 ||
		f.Resolved[0].Report.RentalId != "many-51" || f.Resolved[49].Report.RentalId != "many-2" {
		t.Fatalf("faults: %d open, %d resolved", len(f.Open), len(f.Resolved))
	}
	if m := ask[admin.MismatchList](o, "GET", "/payments/mismatches", nil); len(m.Open) != 0 || len(m.Resolved) != 20 ||
		m.Resolved[0].OrderId != "ghost-21" || m.Resolved[19].OrderId != "ghost-2" {
		t.Fatalf("mismatches: %d open, %d resolved", len(m.Open), len(m.Resolved))
	}
}

// ---- 이상 상황과 배터리 (F21, F27) ----

func TestLowBatteryIsShownAndNothingIsBlocked(t *testing.T) {
	e, o := newDesk(t, nil)
	e.setBattery("B002", rental.LowBatteryPercent+1)
	e.setBattery("B003", rental.LowBatteryPercent)
	e.collect()
	e.watch()
	a := e.wantAlert(rental.AlertLowBattery, "", "B003")
	if !strings.Contains(a.detail, "20%") {
		t.Fatalf("detail %q", a.detail)
	}
	bikes := ask[admin.AdminBikeList](o, "GET", "/bikes", nil)
	if b := adminBike(t, bikes, "B002"); b.BatteryLow || b.BatteryPercent != 21 {
		t.Fatalf("%+v", b)
	}
	if b := adminBike(t, bikes, "B003"); !b.BatteryLow || b.Status != admin.AdminBikeStatusAvailable {
		t.Fatalf("%+v", b)
	}
	open := ask[admin.AlertList](o, "GET", "/alerts", nil)
	if len(open.Open) != 1 || len(open.Resolved) != 0 || open.Open[0].Kind != admin.LowBattery || *open.Open[0].BikeId != "B003" ||
		open.Open[0].RentalId != nil || open.Open[0].Detail != a.detail || !open.Open[0].DetectedAt.Equal(a.detected) {
		t.Fatalf("%+v", open)
	}
	if n := ask[admin.Attention](o, "GET", "/attention", nil).OpenAlerts; n != 1 {
		t.Fatalf("the menu says %d", n)
	}
	if !e.availableNow("B003") {
		t.Fatal("a bike with a low battery is not offered")
	}

	// 더 떨어져도 한 줄이고, 배터리를 갈면 끝난다.
	e.setBattery("B003", 5)
	e.collect()
	e.watch()
	if again := e.wantAlert(rental.AlertLowBattery, "", "B003"); again != a {
		t.Fatalf("%+v, was %+v", again, a)
	}
	e.setBattery("B003", 100)
	e.clock.Advance(time.Minute)
	e.collect()
	e.watch()
	e.wantNoAlerts("after the battery was changed")
	if open = ask[admin.AlertList](o, "GET", "/alerts", nil); len(open.Open) != 0 || len(open.Resolved) != 1 || !open.Resolved[0].ResolvedAt.Equal(e.clock.Now()) {
		t.Fatalf("%+v", open)
	}
}

// 자전거 현황에 처리하지 않은 고장 신고가 나온다. 처리하면 사라진다.
func TestOpenFaultsOnTheBikeList(t *testing.T) {
	e, o := newDesk(t, nil)
	r := e.rideFor(userA, "B001", 5*time.Minute)
	faults := func() []admin.FaultKind {
		t.Helper()
		return adminBike(t, ask[admin.AdminBikeList](o, "GET", "/bikes", nil), "B001").OpenFaults
	}
	if f := faults(); f == nil || len(f) != 0 {
		t.Fatalf("no reports: %v", f)
	}
	e.reported(userA, r.Id, public.Chain, "")
	e.clock.Advance(time.Minute)
	e.reported(userA, r.Id, public.Brake, "")
	if f := faults(); !slices.Equal(f, []admin.FaultKind{admin.Chain, admin.Brake}) {
		t.Fatalf("%v", f)
	}
	if n := ask[admin.Attention](o, "GET", "/attention", nil).OpenFaults; n != 2 {
		t.Fatalf("the menu says %d", n)
	}
	open := ask[admin.AdminFaultList](o, "GET", "/faults", nil)
	if len(open.Open) != 2 || open.Open[0].Report.Kind != admin.Chain || len(open.Resolved) != 0 {
		t.Fatalf("%+v", open)
	}
	ask[admin.AdminFault](o, "POST", resolvePath(o.fault(r.Id, admin.Chain)), admin.ResolveFaultRequest{Refund: new(false), Note: "기름칠"})
	if f := faults(); !slices.Equal(f, []admin.FaultKind{admin.Brake}) {
		t.Fatalf("after one was resolved: %v", f)
	}
	open = ask[admin.AdminFaultList](o, "GET", "/faults", nil)
	if len(open.Open) != 1 || open.Open[0].Report.Kind != admin.Brake || len(open.Resolved) != 1 || open.Resolved[0].Report.Kind != admin.Chain {
		t.Fatalf("%+v", open)
	}
}

// ---- 요금 규칙 (F25) ----

func TestFeeRuleErrorsReachTheOperator(t *testing.T) {
	file := writeFeeRules(t, feeRuleJSON(30, 1000, 10, 300, 20000, 5))
	e, o := newDesk(t, func(c *wiring.Config) { c.FeeRulesFile = file })
	rules := ask[admin.FeeRules](o, "GET", "/fee-rules", nil)
	if c := rules.Current; c.Version != 1 || c.BaseMinutes != 30 || c.BaseKrw != 1000 || c.UnitMinutes != 10 || c.UnitKrw != 300 || c.MaxKrw != 20000 || c.HoldMinutes != 5 {
		t.Fatalf("current %+v", c)
	}
	if rules.Problem != nil || len(rules.Versions) != 1 || rules.Errors == nil || len(rules.Errors) != 0 {
		t.Fatalf("%+v", rules)
	}

	e.clock.Advance(time.Minute)
	saveFeeRules(t, file, feeRuleJSON(30, -5, 10, 300, 20000, 5))
	e.pollFeeRules(feerule.Rejected)
	rules = ask[admin.FeeRules](o, "GET", "/fee-rules", nil)
	if rules.Problem == nil || *rules.Problem == "" || rules.Current.Version != 1 || len(rules.Errors) != 1 ||
		rules.Errors[0].Message != *rules.Problem || !rules.Errors[0].At.Equal(e.clock.Now()) {
		t.Fatalf("a wrong file: %+v", rules)
	}
	if !ask[admin.Attention](o, "GET", "/attention", nil).FeeRuleProblem {
		t.Fatal("the menu does not tell of the wrong file")
	}

	e.clock.Advance(time.Minute)
	saveFeeRules(t, file, feeRuleJSON(30, 1200, 10, 300, 20000, 15))
	e.pollFeeRules(feerule.Applied)
	rules = ask[admin.FeeRules](o, "GET", "/fee-rules", nil)
	if rules.Problem != nil || rules.Current.Version != 2 || rules.Current.BaseKrw != 1200 || rules.Current.HoldMinutes != 15 ||
		!rules.Current.AppliedAt.Equal(e.clock.Now()) || len(rules.Versions) != 2 || rules.Versions[1].Version != 1 || len(rules.Errors) != 1 {
		t.Fatalf("a corrected file: %+v", rules)
	}
	if ask[admin.Attention](o, "GET", "/attention", nil).FeeRuleProblem {
		t.Fatal("the menu still tells of the wrong file")
	}
}
