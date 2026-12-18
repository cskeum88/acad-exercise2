package admin_test

// 운영자의 일 (8-4단계, api/admin.yaml): 로그인·형식 검사와, 감사 기록 없이는 개인정보를 보이지 않는 것 (AD-S002).
// 화면의 내용과 상태를 바꾸는 일은 test/skeleton 에서 확인한다.

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"campusmobility/internal/adapter/pg"
	"campusmobility/internal/adapter/vendor"
	"campusmobility/internal/domain/account"
	"campusmobility/internal/domain/billing"
	"campusmobility/internal/domain/discovery"
	"campusmobility/internal/domain/ops"
	"campusmobility/internal/domain/rental"
	"campusmobility/internal/port"
	"campusmobility/internal/shared/audit"
)

func deskModules(pool *pgxpool.Pool, clk port.Clock) ops.Modules {
	log := slog.New(slog.DiscardHandler)
	device := vendor.NewMock(vendor.MockConfig{Clock: clk}, nil)
	accounts := account.New(nil, pool, clk, time.Hour)
	bill := billing.New(pool, pg.NewMock(clk), log)
	return ops.Modules{
		Rentals: rental.New(rental.Deps{
			Pool: pool, Billing: bill, Discovery: discovery.New(pool, device, clk), Accounts: accounts, Device: device, Clock: clk, Log: log,
		}, rental.DefaultConfig()),
		Billing: bill, Accounts: accounts,
	}
}

const (
	personID = "p_00000000000000aa"
	loginID  = "20260001"
	name     = "홍길동"
)

// deskData inserts a person who owes an extra fare, with an open fault report
// (1) and an open payment mismatch (1).
func (f *fixture) deskData() {
	f.t.Helper()
	f.exec(`INSERT INTO bikes (id, name, map_x, map_y, battery_percent) VALUES ('B1', '정문', 0, 0, 90)`)
	for _, sql := range []string{
		`INSERT INTO people (id, login_id, name, kind, created_at) VALUES ('` + personID + `', '` + loginID + `', '` + name + `', 'student', $1)`,
		`INSERT INTO rentals (id, user_id, bike_id, state, prepay_krw, fare_krw, extra_krw, ride_minutes, fee_rule_version, created_at, payment_deadline,
			updated_at, reserved_at, started_at, locked_at)
			VALUES ('R1', '` + personID + `', 'B1', 'due', 1000, 1600, 600, 47, 1, $1, $1, $1, $1, $1, $1)`,
		`INSERT INTO fault_reports (id, rental_id, bike_id, kind, reported_at) VALUES (1, 'R1', 'B1', 'tire', $1)`,
		`INSERT INTO payment_mismatches (id, order_id, rental_id, kind, detail, first_seen_at, last_seen_at) VALUES (1, 'R1', 'R1', 'ledger_only', 'x', $1, $1)`,
	} {
		f.exec(sql, f.clock.Now())
	}
}

func (f *fixture) exec(sql string, args ...any) {
	f.t.Helper()
	if _, err := f.pool.Exec(context.Background(), sql, args...); err != nil {
		f.t.Fatalf("%s: %v", sql, err)
	}
}

func (f *fixture) text(sql string) string {
	f.t.Helper()
	var s string
	if err := f.pool.QueryRow(context.Background(), sql).Scan(&s); err != nil {
		f.t.Fatalf("%s: %v", sql, err)
	}
	return s
}

const api = "/admin/api/v1"

// deskOperations are the operations step 8-4 added, each with a request that
// a logged-in administrator could send.
var deskOperations = []struct{ method, path, body string }{
	{"GET", "/attention", ""},
	{"POST", "/rentals/search", `{}`},
	{"POST", "/rentals/search", `{"loginId":"` + loginID + `"}`},
	{"GET", "/rentals/R1", ""},
	{"GET", "/rentals/R1/person", ""},
	{"POST", "/rentals/R1/end", `{"reason":"잠기지 않음","faultId":1}`},
	{"POST", "/rentals/R1/refund/retry", ""},
	{"GET", "/faults", ""},
	{"POST", "/faults/1/resolve", `{"refund":true,"note":"확인"}`},
	{"GET", "/payments/unpaid", ""},
	{"GET", "/payments/mismatches", ""},
	{"POST", "/payments/mismatches/1/check", `{"reason":"확인"}`},
	{"GET", "/alerts", ""},
	{"GET", "/fee-rules", ""},
	{"GET", "/audit", ""},
	{"GET", "/audit?category=personal", ""},
}

// wantError checks a refusal: the status, the code, and nothing about the person.
func wantError(t *testing.T, what string, w *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	var e struct{ Code, Message string }
	if err := json.Unmarshal(w.Body.Bytes(), &e); err != nil || w.Code != status || e.Code != code || e.Message == "" {
		t.Errorf("%s: %d %s, want %d %s", what, w.Code, w.Body, status, code)
	}
	for _, secret := range []string{loginID, name, personID, "R1"} {
		if strings.Contains(w.Body.String(), secret) {
			t.Errorf("%s: the answer names %s: %s", what, secret, w.Body)
		}
	}
}

// 로그인하지 않으면 아무것도 보이지 않고, 아무것도 바뀌지 않는다.
func TestDeskNeedsASession(t *testing.T) {
	f := newFixture(t, "10.8.0.0/24")
	f.deskData()
	state := `SELECT concat_ws(E'\n', (SELECT jsonb_agg(r) FROM rentals r), (SELECT jsonb_agg(r) FROM fault_reports r),
		(SELECT jsonb_agg(m) FROM payment_mismatches m), (SELECT jsonb_agg(l) FROM ledger_entries l), (SELECT jsonb_agg(b) FROM bikes b))`
	before := f.text(state)
	for _, op := range deskOperations {
		header := map[string]string{}
		if op.body != "" {
			header = jsonCT
		}
		wantError(t, op.method+" "+op.path, f.do(op.method, api+op.path, op.body, header), http.StatusUnauthorized, "UNAUTHENTICATED")
	}
	if got := f.text(state); got != before {
		t.Errorf("a request without a session changed something:\nbefore %s\nafter  %s", before, got)
	}
	if n := f.text(`SELECT count(*)::text FROM audit_log`); n != "0" {
		t.Errorf("%s audit rows, want none: nobody saw anything", n)
	}

	// A dead session is no session.
	c := f.session()
	f.clock.Advance(30 * time.Minute)
	for _, op := range deskOperations {
		header := map[string]string{"Cookie": c.String()}
		if op.body != "" {
			header["Content-Type"] = "application/json"
		}
		wantError(t, "idle session: "+op.method+" "+op.path, f.do(op.method, api+op.path, op.body, header), http.StatusUnauthorized, "UNAUTHENTICATED")
	}
	if got := f.text(state); got != before {
		t.Errorf("a request with a dead session changed something:\nbefore %s\nafter  %s", before, got)
	}
}

// 다른 사이트의 폼이 보낼 수 있는 형식은 로그인했어도 받지 않는다. 본문이 빠지거나 깨졌으면 400이다.
func TestDeskRefusesFormsAndMissingBodies(t *testing.T) {
	f := newFixture(t, "10.8.0.0/24")
	f.deskData()
	c := f.session()
	header := func(contentType string) map[string]string {
		return map[string]string{"Cookie": c.String(), "Content-Type": contentType}
	}
	posts, forms := 0, 0
	for _, op := range deskOperations {
		if op.method != "POST" {
			continue
		}
		posts++
		for _, ct := range []string{"application/x-www-form-urlencoded", "multipart/form-data; boundary=x", "text/plain"} {
			wantError(t, op.path+" as "+ct, f.do("POST", api+op.path, op.body, header(ct)), http.StatusUnsupportedMediaType, "UNSUPPORTED_MEDIA_TYPE")
			forms++
			if rows := f.audits(audit.ActionAdminRequestRejected); len(rows) != forms || rows[forms-1].Target != api+op.path || rows[forms-1].Detail != "content type" {
				t.Fatalf("%s: request_rejected rows %+v", op.path, rows)
			}
		}
		if op.body == "" {
			continue // a retry has nothing to say
		}
		wantError(t, op.path+" without a body", f.do("POST", api+op.path, "", header("application/json")), http.StatusBadRequest, "BAD_REQUEST")
		wantError(t, op.path+" with a broken body", f.do("POST", api+op.path, op.body[:len(op.body)-1], header("application/json")), http.StatusBadRequest, "BAD_REQUEST")
	}
	if posts != 6 {
		t.Fatalf("%d POST requests tried", posts)
	}
	if got := f.text(`SELECT r.state || ' ' || (f.resolved_at IS NULL) || ' ' || (m.checked_at IS NULL) || ' ' || b.suspended
		FROM rentals r, fault_reports f, payment_mismatches m, bikes b`); got != "due true true false" {
		t.Fatalf("after refused requests: %s", got)
	}
}

// 결제를 취소할지 빠진 처리는 "취소 안 함"으로 보지 않는다: 400이고, 신고는 열린 채로 남아 다시 처리할 수 있다.
func TestAMissingRefundDecisionIsRefused(t *testing.T) {
	f := newFixture(t, "10.8.0.0/24")
	f.deskData()
	header := map[string]string{"Cookie": f.session().String(), "Content-Type": "application/json"}
	open := func() string { return f.text(`SELECT (resolved_at IS NULL)::text FROM fault_reports WHERE id = 1`) }
	for _, body := range []string{`{"note":"확인"}`, `{"refund":null,"note":"확인"}`} {
		w := f.do("POST", api+"/faults/1/resolve", body, header)
		wantError(t, body, w, http.StatusBadRequest, "BAD_REQUEST")
		if !strings.Contains(w.Body.String(), "결제를 취소할지 정해 주세요") || open() != "true" {
			t.Fatalf("%s: %s, open %s", body, w.Body, open())
		}
	}
	if rows := f.audits(audit.ActionAdminFaultResolved); len(rows) != 0 {
		t.Fatalf("nothing was decided: %+v", rows)
	}
	if w := f.do("POST", api+"/faults/1/resolve", `{"refund":false,"note":"확인"}`, header); w.Code != http.StatusOK || open() != "false" {
		t.Fatalf("with a decision: %d %s", w.Code, w.Body)
	}
}

// 모르는 이용 건 상태로 찾으면 "없음"이 아니라 400이다.
func TestUnknownRentalStateInASearch(t *testing.T) {
	f := newFixture(t, "10.8.0.0/24")
	f.deskData()
	header := map[string]string{"Cookie": f.session().String(), "Content-Type": "application/json"}
	for _, body := range []string{`{"states":["nope"]}`, `{"states":["due","DUE"]}`, `{"states":[""]}`} {
		wantError(t, body, f.do("POST", api+"/rentals/search", body, header), http.StatusBadRequest, "BAD_REQUEST")
	}
	if rows := f.audits(audit.ActionAdminViewed); len(rows) != 0 {
		t.Fatalf("refused searches count as views: %+v", rows)
	}
	if w := f.do("POST", api+"/rentals/search", `{"states":["settled","due"]}`, header); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"id":"R1"`) {
		t.Fatalf("known states: %d %s", w.Code, w.Body)
	}
}

// 모르는 종류나 시각이 아닌 기간은 400이고, 보았다고 적지 않는다.
func TestAuditQueryIsChecked(t *testing.T) {
	f := newFixture(t, "10.8.0.0/24")
	cookie := map[string]string{"Cookie": f.session().String()}
	for _, query := range []string{"category=everything", "category=ALL", "from=yesterday", "before=first"} {
		wantError(t, query, f.do("GET", api+"/audit?"+query, "", cookie), http.StatusBadRequest, "BAD_REQUEST")
	}
	if rows := f.audits(audit.ActionAdminViewed); len(rows) != 0 {
		t.Fatalf("refused queries count as views: %+v", rows)
	}

	w := f.do("GET", api+"/audit?category=access&actor=%20kim%20&to=2026-12-14T09:00:01%2B09:00", "", cookie)
	var got struct {
		Entries []struct{ Actor, Action string }
		Next    *int64
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK || len(got.Entries) != 1 ||
		got.Entries[0].Action != audit.ActionAdminOTPEnrolled || got.Entries[0].Actor != "kim" || got.Next != nil {
		t.Fatalf("a good query: %d %s", w.Code, w.Body)
	}
	if rows := f.audits(audit.ActionAdminViewed); len(rows) != 1 || rows[0].Actor != "kim" || rows[0].Target != "audit" {
		t.Fatalf("the view of the audit log: %+v", rows)
	}
}

// 감사 기록을 남기지 못하면 누구인지도, 그 사람의 이용 이력도 보이지 않는다. 개인정보가 없는 화면은 그대로 보인다.
func TestNoPersonalDataWithoutAnAuditRow(t *testing.T) {
	f := newFixture(t, "10.8.0.0/24")
	f.deskData()
	header := map[string]string{"Cookie": f.session().String(), "Content-Type": "application/json"}
	person := func() *httptest.ResponseRecorder { return f.do("GET", api+"/rentals/R1/person", "", header) }
	search := func(body string) *httptest.ResponseRecorder {
		return f.do("POST", api+"/rentals/search", body, header)
	}
	byLoginID := `{"loginId":" ` + loginID + ` "}`

	f.exec(`ALTER TABLE audit_log RENAME TO audit_log_away`) // in this test's own schema
	wantError(t, "who rode", person(), http.StatusInternalServerError, "INTERNAL")
	wantError(t, "search by 학번", search(byLoginID), http.StatusInternalServerError, "INTERNAL")
	wantError(t, "search by an unknown 학번", search(`{"loginId":"20269999"}`), http.StatusInternalServerError, "INTERNAL") // 이용한 적이 없다는 것도 알려 주지 않는다
	for what, w := range map[string]*httptest.ResponseRecorder{
		"one rental": f.do("GET", api+"/rentals/R1", "", header), "every rental": search(`{}`), "a bike's rentals": search(`{"bikeId":"B1"}`),
	} {
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"id":"R1"`) {
			t.Errorf("%s: %d %s", what, w.Code, w.Body)
		}
		for _, secret := range []string{loginID, name, personID} { // whose it is stays out
			if strings.Contains(w.Body.String(), secret) {
				t.Errorf("%s names %s: %s", what, secret, w.Body)
			}
		}
	}
	f.exec(`ALTER TABLE audit_log_away RENAME TO audit_log`)
	if rows := f.audits(audit.ActionAdminPersonViewed); len(rows) != 0 {
		t.Fatalf("nobody was shown: %+v", rows)
	}

	// 적을 수 있으면 보이고, 누구를 왜 보았는지 사람 번호로 남는다 (학번·이름은 적지 않는다).
	w := person()
	var who struct {
		Kind, LoginID, Name string
		Erased              bool
	}
	if err := json.Unmarshal(w.Body.Bytes(), &who); err != nil || w.Code != http.StatusOK ||
		who.Kind != "student" || who.LoginID != loginID || who.Name != name || who.Erased {
		t.Fatalf("who rode: %d %s", w.Code, w.Body)
	}
	if w := search(byLoginID); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"id":"R1"`) || strings.Contains(w.Body.String(), loginID) {
		t.Fatalf("search by 학번: %d %s", w.Code, w.Body)
	}
	wantError(t, "search by an unknown 학번", search(`{"loginId":"20269999"}`), http.StatusNotFound, "PERSON_NOT_FOUND")
	rows := f.audits(audit.ActionAdminPersonViewed)
	if len(rows) != 3 {
		t.Fatalf("person_viewed rows %+v", rows)
	}
	for i, want := range []struct{ target, result, detail string }{
		{"person:" + personID, audit.ResultOK, "rental:R1"},
		{"person:" + personID, audit.ResultOK, "학번·교번으로 찾음"},
		{"", audit.ResultRejected, "학번·교번으로 찾음: 이용한 사람 없음"},
	} {
		if r := rows[i]; r.Actor != "kim" || r.Target != want.target || r.Result != want.result || r.Detail != want.detail {
			t.Errorf("row %d %+v, want %+v", i+1, r, want)
		}
	}
	// 찾지 못한 것이 아니라 찾을 수 없었던 것이면 "없었다"고 남기지 않는다.
	f.exec(`ALTER TABLE people RENAME TO people_away`)
	wantError(t, "search while the people cannot be read", search(byLoginID), http.StatusInternalServerError, "INTERNAL")
	f.exec(`ALTER TABLE people_away RENAME TO people`)
	if again := f.audits(audit.ActionAdminPersonViewed); len(again) != 3 {
		t.Fatalf("after a failed search: %+v", again)
	}
	if all := f.text(`SELECT jsonb_agg(a)::text FROM audit_log a`); strings.Contains(all, loginID) || strings.Contains(all, name) || strings.Contains(all, "20269999") {
		t.Errorf("the audit log holds personal data: %s", all)
	}
}
