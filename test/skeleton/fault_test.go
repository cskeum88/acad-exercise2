package skeleton_test

// 8-3단계 고장 신고 (docs/implementation-plan.md 2장 8단계, F15, S13, api/openapi.yaml reportFault).
//
//   - 내 이용 건에서, 예약된 뒤부터 끝나고 24시간 안까지 신고할 수 있다
//   - 같은 종류는 한 번만 남고 처음 시각을 지킨다: 잠글 수 없는 자전거의 요금은 신고한 시각까지만 센다
//   - 신고해도 이용 건과 금액은 바뀌지 않는다. 처리는 운영자가 한다 (fault_desk_test.go)
//   - 브레이크·타이어 신고는 자전거를 곧바로 이용 중지한다 (사용자 결정 12-17). 체인·자물쇠·그 밖은 운영자가 정한다

import (
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"campusmobility/internal/adapter/pg"
	"campusmobility/internal/domain/rental"
	"campusmobility/internal/entry/public"
)

func (e *env) reportFault(user, id string, kind public.FaultKind, note string) resp {
	e.t.Helper()
	body := public.FaultReportRequest{Kind: kind}
	if note != "" {
		body.Note = &note
	}
	return e.call(user, "POST", "/api/v1/rentals/"+id+"/fault", body, nil)
}

// reported checks a new report and returns it.
func (e *env) reported(user, id string, kind public.FaultKind, note string) public.FaultReport {
	e.t.Helper()
	res := e.reportFault(user, id, kind, note)
	expect(e.t, res, http.StatusCreated, "")
	f := decode[public.FaultReport](e.t, res)
	if f.Kind != kind || (f.Note == nil) != (note == "") || note != "" && *f.Note != note || !f.ReportedAt.Equal(e.clock.Now()) {
		e.t.Fatalf("reported %+v, want %s %q at %s", f, kind, note, e.clock.Now())
	}
	return f
}

func TestFaultWhileRiding(t *testing.T) {
	e := newEnv(t)
	r := e.ride(userA, "B001")
	if e.current(userA).FaultReports != nil {
		t.Fatal("a new ride has fault reports")
	}
	e.clock.Advance(12 * time.Minute)
	ledger := e.count("ledger_entries")
	first := e.reported(userA, r.Id, public.Lock, "고리가 안 들어가요")
	e.clock.Advance(3 * time.Minute)

	// 다시 눌러도 처음 신고가 그대로다.
	again := e.reportFault(userA, r.Id, public.Lock, "아직도 안 잠겨요")
	expect(t, again, http.StatusOK, "")
	if f := decode[public.FaultReport](t, again); !f.ReportedAt.Equal(first.ReportedAt) || *f.Note != *first.Note {
		t.Fatalf("the first report changed: %+v, was %+v", f, first)
	}
	if s := e.suspension("B001"); s.suspended {
		t.Fatalf("a lock report suspended the bike: %+v", s)
	}
	second := e.reported(userA, r.Id, public.Brake, "")

	// 이용 건은 그대로다. 요금도 계속 오른다 (이용 종료는 운영자가 한다). 자전거는 브레이크 때문에 중지된다.
	cur := e.current(userA)
	if cur.State != public.InUse || krw(cur.CurrentFareKrw) != 1000 || e.count("ledger_entries") != ledger {
		t.Fatalf("reporting changed the ride: %+v", cur)
	}
	if s := e.suspension("B001"); s != (suspension{true, "브레이크 고장 신고 (자동 중지)", "system"}) {
		t.Fatalf("bike %+v", s)
	}
	want := func(where string, r public.Rental) {
		t.Helper()
		if r.FaultReports == nil || len(*r.FaultReports) != 2 || (*r.FaultReports)[0].Kind != public.Lock || (*r.FaultReports)[1].Kind != public.Brake ||
			!(*r.FaultReports)[0].ReportedAt.Equal(first.ReportedAt) || !(*r.FaultReports)[1].ReportedAt.Equal(second.ReportedAt) {
			t.Fatalf("%s shows %+v", where, r.FaultReports)
		}
	}
	want("the ride", cur)
	want("the history", e.history(userA, "").Rentals[0])

	// 반납하고 추가 요금을 낸 영수증에도 남는다.
	e.clock.Advance(32 * time.Minute)
	if err := e.app.MockVendor.Lock("B001"); err != nil {
		t.Fatal(err)
	}
	eventually(t, 5*time.Second, "returned", func() bool { return e.rental(userA, r.Id).State == public.Due })
	paid := e.payExtra(userA, r.Id, pg.MockAuthOK)
	expect(t, paid, http.StatusOK, "")
	want("the receipt", decode[public.Rental](t, paid))
	e.checkMoney(r.Id)
}

// 언제 신고할 수 있는가: 예약된 적이 있고, 끝난 지 24시간이 지나지 않았을 때.
func TestWhenAFaultCanBeReported(t *testing.T) {
	const day = rental.FaultReportWindow
	tests := []struct {
		name    string
		make    func(e *env) string
		refused bool // never reserved
		ends    bool // the 24 hours run from now
	}{
		{"waiting for payment", func(e *env) string { return e.reserve(userA, "B001").Id }, true, false},
		{"reserved", func(e *env) string { return e.payReserved(userA, "B001").Id }, false, false},
		{"unlocking", func(e *env) string { return e.stuck(userA, "B001").Id }, false, false},
		{"riding", func(e *env) string { return e.ride(userA, "B001").Id }, false, false},
		{"fare due", func(e *env) string { return e.rideFor(userA, "B001", 47*time.Minute).Id }, false, true},
		{"settled", func(e *env) string { return e.rideFor(userA, "B001", 5*time.Minute).Id }, false, true},
		{"cancelled after paying", func(e *env) string { return e.earnCredit(userA, "B001").Id }, false, true},
		{"cancelled before paying", func(e *env) string {
			r := e.reserve(userA, "B001")
			e.cancelled(userA, r.Id)
			return r.Id
		}, true, false},
		{"refunded", func(e *env) string {
			r := e.stuck(userA, "B001")
			e.clock.Advance(time.Minute)
			e.checkDue()
			e.wantState("after one minute", r.Id, rental.Refunded)
			return r.Id
		}, false, true},
		{"refunded without a reservation", func(e *env) string {
			r := e.lateApproval(userA, "B001")
			e.pgNotice(r.Id, 1)
			e.wantState("late approval", r.Id, rental.Refunded)
			return r.Id
		}, true, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			id := tt.make(e)
			if tt.refused {
				expect(t, e.reportFault(userA, id, public.Tire, ""), http.StatusConflict, rental.ErrInvalidState.Code)
				if n := e.count("fault_reports"); n != 0 {
					t.Fatalf("%d reports recorded", n)
				}
				return
			}
			state := e.state(id)
			e.reported(userA, id, public.Tire, "")
			e.wantState("after the report", id, state)
			e.clock.Advance(day)
			e.reported(userA, id, public.Brake, "") // the last moment
			e.clock.Advance(time.Microsecond)
			if !tt.ends {
				e.reported(userA, id, public.Chain, "")
				return
			}
			expect(t, e.reportFault(userA, id, public.Chain, ""), http.StatusConflict, rental.ErrFaultReportClosed.Code)
			if n := e.count("fault_reports"); n != 2 {
				t.Fatalf("%d reports recorded, want 2", n)
			}
		})
	}
}

func TestFaultReportsThatAreRefused(t *testing.T) {
	e := newEnv(t)
	r := e.payReserved(userA, "B001")
	long := strings.Repeat("가", 200)
	for name, tt := range map[string]struct {
		user, id string
		body     any
		status   int
		code     string
	}{
		"somebody else's rental": {userB, r.Id, public.FaultReportRequest{Kind: public.Tire}, http.StatusNotFound, "RENTAL_NOT_FOUND"},
		"no such rental":         {userA, "nothing", public.FaultReportRequest{Kind: public.Tire}, http.StatusNotFound, "RENTAL_NOT_FOUND"},
		"unknown kind":           {userA, r.Id, map[string]string{"kind": "wheel"}, http.StatusBadRequest, "BAD_REQUEST"},
		"no kind":                {userA, r.Id, map[string]string{"note": "x"}, http.StatusBadRequest, "BAD_REQUEST"},
		"other without words":    {userA, r.Id, map[string]string{"kind": "other", "note": " \n "}, http.StatusBadRequest, "BAD_REQUEST"},
		"201 characters":         {userA, r.Id, map[string]string{"kind": "other", "note": long + "나"}, http.StatusBadRequest, "BAD_REQUEST"},
		"a NUL character":        {userA, r.Id, map[string]string{"kind": "other", "note": "a\x00b"}, http.StatusBadRequest, "BAD_REQUEST"},
	} {
		t.Run(name, func(t *testing.T) {
			expect(t, e.call(tt.user, "POST", "/api/v1/rentals/"+tt.id+"/fault", tt.body, nil), tt.status, tt.code)
		})
	}
	if n := e.count("fault_reports"); n != 0 {
		t.Fatalf("%d reports recorded", n)
	}
	// 200자까지는 받고, 앞뒤 빈칸은 세지 않는다.
	res := e.reportFault(userA, r.Id, public.Other, "  "+long+"\n")
	expect(t, res, http.StatusCreated, "")
	if f := decode[public.FaultReport](t, res); f.Note == nil || *f.Note != long {
		t.Fatalf("recorded %+v", f)
	}
	// 빈칸만 적은 설명은 없는 것과 같다.
	res = e.reportFault(userA, r.Id, public.Chain, "  ")
	expect(t, res, http.StatusCreated, "")
	if f := decode[public.FaultReport](t, res); f.Note != nil {
		t.Fatalf("recorded the blank note %q", *f.Note)
	}
}

// 두 번 빨리 눌러도 한 줄이고, 하나만 새 신고로 답한다.
func TestFaultReportedTwiceAtOnce(t *testing.T) {
	e := newEnv(t)
	r := e.ride(userA, "B001")
	const n = 8
	got := make([]resp, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			res, err := e.post(userA, "/api/v1/rentals/"+r.Id+"/fault", public.FaultReportRequest{Kind: public.Lock})
			if err != nil {
				t.Error(err)
			}
			got[i] = res
		})
	}
	wg.Wait()
	created := 0
	for _, res := range got {
		switch res.status {
		case http.StatusCreated:
			created++
		case http.StatusOK:
		default:
			t.Fatalf("answered %d %s", res.status, res.body)
		}
	}
	if rows := e.count("fault_reports"); created != 1 || rows != 1 {
		t.Fatalf("%d new reports answered, %d rows, want 1 and 1", created, rows)
	}
}

// ---- 브레이크·타이어 신고는 자전거를 곧바로 중지한다 ----

func TestWhichFaultsSuspendTheBike(t *testing.T) {
	for kind, reason := range map[public.FaultKind]string{
		public.Brake: "브레이크 고장 신고 (자동 중지)",
		public.Tire:  "타이어 고장 신고 (자동 중지)",
		public.Chain: "",
		public.Lock:  "",
		public.Other: "",
	} {
		t.Run(string(kind), func(t *testing.T) {
			e := newEnv(t)
			r := e.rideFor(userA, "B001", 10*time.Minute)
			if !e.availableNow("B001") {
				t.Fatal("the returned bike is not offered")
			}
			e.reported(userA, r.Id, kind, "이상해요")
			want := suspension{}
			if reason != "" {
				want = suspension{true, reason, "system"}
			}
			if s := e.suspension("B001"); s != want {
				t.Fatalf("bike %+v, want %+v", s, want)
			}
			// 목록에서 곧바로 빠지고(2초를 기다리지 않는다) 예약도 되지 않는다.
			if e.availableNow("B001") != (reason == "") {
				t.Fatalf("bike offered: %t", reason != "")
			}
			res := e.reserveRaw(userB, "B001")
			if reason == "" {
				expect(t, res, http.StatusCreated, "")
			} else {
				expect(t, res, http.StatusForbidden, "BIKE_UNAVAILABLE")
			}
			e.wantState("the report", r.Id, rental.Settled)
			e.checkMoney(r.Id)
		})
	}
}

// 새 신고만 중지한다: 운영자가 고쳐서 다시 푼 뒤 같은 신고가 또 와도, 운영자가 중지한 사유가 있어도 그대로 둔다.
func TestOnlyANewReportSuspends(t *testing.T) {
	e := newEnv(t)
	ctx := t.Context()
	r := e.rideFor(userA, "B001", 10*time.Minute)
	e.reported(userA, r.Id, public.Tire, "")
	if _, err := e.app.Ops.Resume(ctx, "B001", "타이어 교체"); err != nil {
		t.Fatal(err)
	}
	expect(t, e.reportFault(userA, r.Id, public.Tire, ""), http.StatusOK, "")
	if s := e.suspension("B001"); s.suspended {
		t.Fatalf("the same report suspended the repaired bike again: %+v", s)
	}
	if _, err := e.app.Ops.Suspend(ctx, "admin", "B001", "정기 점검"); err != nil {
		t.Fatal(err)
	}
	e.reported(userA, r.Id, public.Brake, "")
	if s := e.suspension("B001"); s != (suspension{true, "정기 점검", "admin"}) {
		t.Fatalf("bike %+v, want the operator's reason", s)
	}
}

// 이미 예약했거나 타고 있는 사람은 계속 쓴다. 다 쓴 뒤에는 아무도 예약할 수 없다.
func TestARideGoesOnAfterTheBikeIsSuspended(t *testing.T) {
	e := newEnv(t)
	r := e.payReserved(userA, "B001")
	e.reported(userA, r.Id, public.Tire, "")
	expect(t, e.unlock(userA, r.Id, "B001"), http.StatusAccepted, "")
	eventually(t, 5*time.Second, "in use", func() bool { return e.state(r.Id) == rental.InUse })
	e.clock.Advance(10 * time.Minute)
	if err := e.app.MockVendor.Lock("B001"); err != nil {
		t.Fatal(err)
	}
	eventually(t, 5*time.Second, "returned", func() bool { return e.state(r.Id) == rental.Settled })
	e.checkMoney(r.Id)
	if e.availableNow("B001") {
		t.Fatal("the suspended bike is offered after its return")
	}
	expect(t, e.reserveRaw(userB, "B001"), http.StatusForbidden, "BIKE_UNAVAILABLE")
}
