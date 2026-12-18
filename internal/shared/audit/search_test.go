package audit_test

// 감사 기록 조회 (8-4단계, F26, AD-S002): 종류·사람·기간으로 좁히고 최근 것부터 100건씩 본다.

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"campusmobility/internal/shared/audit"
	"campusmobility/internal/testkit"
)

type searcher struct {
	t     *testing.T
	rec   *audit.Recorder
	clock *testkit.Clock
}

func newSearcher(t *testing.T) *searcher {
	t.Helper()
	pool := testkit.DB(t)
	clk := testkit.NewClock()
	return &searcher{t: t, rec: audit.New(pool, clk), clock: clk}
}

func (s *searcher) record(actor, action, result, target string) {
	s.t.Helper()
	if err := s.rec.Record(context.Background(), audit.Entry{Actor: actor, Action: action, Result: result, Target: target}); err != nil {
		s.t.Fatal(err)
	}
}

func (s *searcher) search(f audit.Filter) ([]audit.Entry, int64) {
	s.t.Helper()
	got, next, err := s.rec.Search(context.Background(), f)
	if err != nil {
		s.t.Fatalf("search %+v: %v", f, err)
	}
	return got, next
}

func targets(entries []audit.Entry) []string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.Target)
	}
	return out
}

// 종류마다 어떤 행동이 들어가는지. 거절된 것은 행동이 아니라 결과로 찾는다.
func TestSearchByCategory(t *testing.T) {
	s := newSearcher(t)
	rows := []struct{ action, result string }{
		{audit.ActionServerStarted, audit.ResultOK},
		{audit.ActionHookSignatureRejected, audit.ResultRejected},
		{audit.ActionLoginRejected, audit.ResultRejected},
		{audit.ActionSessionRejected, audit.ResultRejected},
		{audit.ActionAdminIPRejected, audit.ResultRejected},
		{audit.ActionAdminRequestRejected, audit.ResultRejected},
		{audit.ActionAdminOTPSetupIssued, audit.ResultOK},
		{audit.ActionAdminOTPEnrolled, audit.ResultOK},
		{audit.ActionAdminLoginRejected, audit.ResultRejected},
		{audit.ActionAdminLoginOK, audit.ResultOK},
		{audit.ActionAdminViewed, audit.ResultOK},
		{audit.ActionAdminPersonViewed, audit.ResultOK},
		{audit.ActionAdminPersonViewed, audit.ResultRejected}, // searched for nobody
		{audit.ActionAdminBikeSuspended, audit.ResultOK},
		{audit.ActionAdminBikeResumed, audit.ResultOK},
		{audit.ActionAdminRideEnded, audit.ResultOK},
		{audit.ActionAdminFaultResolved, audit.ResultOK},
		{audit.ActionAdminRefundRetried, audit.ResultOK},
		{audit.ActionAdminMismatchChecked, audit.ResultOK},
		{audit.ActionAdminAccountAdded, audit.ResultOK},
		{audit.ActionAdminAccountDisabled, audit.ResultOK},
		{audit.ActionAdminAccountEnabled, audit.ResultOK},
		{audit.ActionAdminPasswordReset, audit.ResultOK},
		{audit.ActionAdminOTPReset, audit.ResultOK},
		{audit.ActionAdminLogout, audit.ResultOK},
	}
	var everything []string
	for _, r := range rows {
		s.record("kim", r.action, r.result, r.action+" "+r.result)
		everything = append(everything, r.action+" "+r.result)
	}
	slices.Reverse(everything) // the newest first

	for category, want := range map[audit.Category][]string{
		audit.All: everything,
		"":        everything, // nothing chosen
		audit.Personal: {
			"admin.person_viewed rejected", "admin.person_viewed ok",
		},
		audit.Changes: {
			"admin.otp_reset ok", "admin.password_reset ok", "admin.account_enabled ok", "admin.account_disabled ok", "admin.account_added ok",
			"admin.mismatch_checked ok", "admin.refund_retried ok", "admin.fault_resolved ok", "admin.ride_ended ok",
			"admin.bike_resumed ok", "admin.bike_suspended ok",
		},
		audit.Rejected: {
			"admin.person_viewed rejected", "admin.login_rejected rejected", "admin.request_rejected rejected", "admin.ip_rejected rejected",
			"session.rejected rejected", "login.rejected rejected", "hook.signature_rejected rejected",
		},
		audit.Access: {
			"admin.logout ok", "admin.login_ok ok", "admin.login_rejected rejected", "admin.otp_enrolled ok", "admin.otp_setup_issued ok",
			"server.started ok",
		},
	} {
		if got, next := s.search(audit.Filter{Category: category}); !slices.Equal(targets(got), want) || next != 0 {
			t.Errorf("category %q (next %d):\ngot  %q\nwant %q", category, next, targets(got), want)
		}
	}

	if got, next, err := s.rec.Search(context.Background(), audit.Filter{Category: "everything"}); err == nil ||
		!strings.Contains(err.Error(), `unknown category "everything"`) || got != nil || next != 0 {
		t.Errorf("unknown category: %d entries, next %d, %v", len(got), next, err)
	}
}

func TestCategoryValid(t *testing.T) {
	for category, want := range map[audit.Category]bool{
		"": true, "all": true, "personal": true, "changes": true, "rejected": true, "access": true,
		"ALL": false, "other": false, " all": false,
	} {
		if got := category.Valid(); got != want {
			t.Errorf("%q valid: %v, want %v", category, got, want)
		}
	}
}

// 사람은 정확히 같은 것만. 기간은 시작 시각을 넣고 끝 시각은 뺀다. 조건은 모두 맞아야 한다.
func TestSearchByActorAndTime(t *testing.T) {
	s := newSearcher(t)
	t0 := s.clock.Now()
	for _, target := range []string{"at 0", "at 1", "at 2"} {
		s.record("kim", audit.ActionAdminViewed, audit.ResultOK, "kim "+target)
		s.record("kim2", audit.ActionAdminPersonViewed, audit.ResultOK, "kim2 "+target)
		s.clock.Advance(time.Minute)
	}
	at := func(d time.Duration) *time.Time { v := t0.Add(d); return &v }

	for _, tt := range []struct {
		name   string
		filter audit.Filter
		want   []string
	}{
		{"one actor", audit.Filter{Actor: "kim"}, []string{"kim at 2", "kim at 1", "kim at 0"}},
		{"nobody by that name", audit.Filter{Actor: "ki"}, []string{}},
		{"from the moment itself", audit.Filter{Actor: "kim", From: at(time.Minute)}, []string{"kim at 2", "kim at 1"}},
		{"from just after it", audit.Filter{Actor: "kim", From: at(time.Minute + time.Microsecond)}, []string{"kim at 2"}},
		{"to the moment itself", audit.Filter{Actor: "kim", To: at(time.Minute)}, []string{"kim at 0"}},
		{"to just after it", audit.Filter{Actor: "kim", To: at(time.Minute + time.Microsecond)}, []string{"kim at 1", "kim at 0"}},
		{"between two moments", audit.Filter{From: at(time.Minute), To: at(2 * time.Minute)}, []string{"kim2 at 1", "kim at 1"}},
		{"an empty time span", audit.Filter{From: at(time.Minute), To: at(time.Minute)}, []string{}},
		{"category, actor and time", audit.Filter{Category: audit.Personal, Actor: "kim2", From: at(time.Minute), To: at(2 * time.Minute)}, []string{"kim2 at 1"}},
		{"the category of somebody else", audit.Filter{Category: audit.Personal, Actor: "kim"}, []string{}},
	} {
		if got, next := s.search(tt.filter); !slices.Equal(targets(got), tt.want) || next != 0 {
			t.Errorf("%s: %q next %d, want %q", tt.name, targets(got), next, tt.want)
		}
	}

	// A row comes back whole.
	got, _ := s.search(audit.Filter{Actor: "kim", To: at(time.Second)})
	if e := got[0]; e.ID == 0 || !e.At.Equal(t0) || e.Actor != "kim" || e.Action != audit.ActionAdminViewed || e.Result != audit.ResultOK {
		t.Errorf("entry %+v", e)
	}
}

// 한 쪽은 100건. next로 이어 보면 빠지거나 겹치는 것이 없고, 딱 100건이면 다음 쪽이 없다.
func TestSearchPages(t *testing.T) {
	s := newSearcher(t)
	if audit.SearchPage != 100 {
		t.Fatalf("a page holds %d entries, want 100", audit.SearchPage)
	}
	for range 100 {
		s.record("kim", audit.ActionAdminViewed, audit.ResultOK, "")
		s.record("lee", audit.ActionAdminPersonViewed, audit.ResultOK, "")
	}
	s.record("lee", audit.ActionAdminPersonViewed, audit.ResultOK, "")

	if got, next := s.search(audit.Filter{Actor: "kim"}); len(got) != 100 || next != 0 {
		t.Fatalf("exactly a page: %d entries, next %d", len(got), next)
	}
	lee, next := s.search(audit.Filter{Category: audit.Personal, Actor: "lee"})
	if len(lee) != 100 || next != lee[99].ID {
		t.Fatalf("a page and one more: %d entries, next %d", len(lee), next)
	}
	if last, end := s.search(audit.Filter{Category: audit.Personal, Actor: "lee", Before: next}); len(last) != 1 || last[0].ID >= next || end != 0 {
		t.Fatalf("the last page: %+v, next %d", last, end)
	}

	var ids []int64
	var sizes []int
	for before := int64(0); ; {
		page, next := s.search(audit.Filter{Before: before})
		sizes = append(sizes, len(page))
		for _, e := range page {
			ids = append(ids, e.ID)
		}
		if before = next; next == 0 {
			break
		}
	}
	if !slices.Equal(sizes, []int{100, 100, 1}) {
		t.Fatalf("pages of %v entries", sizes)
	}
	newestFirst := slices.IsSortedFunc(ids, func(a, b int64) int { return int(b - a) })
	if slices.Sort(ids); !newestFirst || len(slices.Compact(ids)) != 201 {
		t.Fatalf("not every entry once, newest first: %v", ids)
	}
}

// 운영자의 글 200자는 한 글자가 4바이트여도 앞에 붙는 번호와 함께 그대로 남는다.
func TestDetailKeepsAReasonOf200Characters(t *testing.T) {
	s := newSearcher(t)
	detail := "결제 그대로 · rental:5f0c2a3e-1b2c-4d3e-8f00-0123456789ab · " + strings.Repeat("𠮷", 200) // 800 bytes and the IDs
	if err := s.rec.Record(context.Background(), audit.Entry{
		Actor: "kim", Action: audit.ActionAdminFaultResolved, Result: audit.ResultOK, Target: "fault:9223372036854775807", Detail: detail,
	}); err != nil {
		t.Fatal(err)
	}
	got, _ := s.search(audit.Filter{Category: audit.Changes})
	if len(got) != 1 || got[0].Detail != detail || got[0].Target != "fault:9223372036854775807" {
		t.Fatalf("entries %+v", got)
	}
}
