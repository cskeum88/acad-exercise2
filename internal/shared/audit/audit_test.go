package audit_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"campusmobility/internal/shared/audit"
	"campusmobility/internal/testkit"
)

func all(t *testing.T, rec *audit.Recorder, clk *testkit.Clock) []audit.Entry {
	t.Helper()
	got, err := rec.Between(context.Background(), clk.Now().Add(-time.Hour), clk.Now().Add(time.Hour), 100)
	if err != nil {
		t.Fatalf("between: %v", err)
	}
	return got
}

func TestRecordUsesClockAndContext(t *testing.T) {
	pool := testkit.DB(t)
	clk := testkit.NewClock()
	rec := audit.New(pool, clk)

	ctx := audit.WithRemoteAddr(context.Background(), "192.0.2.7:5555")
	if err := rec.Record(ctx, audit.Entry{
		Actor: audit.ActorAnonymous, Action: audit.ActionLoginRejected, Target: "/auth/callback",
		Result: audit.ResultRejected, Detail: "state mismatch",
	}); err != nil {
		t.Fatalf("record: %v", err)
	}
	clk.Advance(time.Minute)
	if err := rec.Viewed(ctx, "admin01", "rental:R1"); err != nil {
		t.Fatalf("viewed: %v", err)
	}

	got := all(t, rec, clk)
	if len(got) != 2 {
		t.Fatalf("rows = %d, want 2: %+v", len(got), got)
	}
	first, second := got[0], got[1]
	if !first.At.Equal(clk.Now().Add(-time.Minute)) {
		t.Fatalf("at = %s, want the clock port's time %s", first.At, clk.Now().Add(-time.Minute))
	}
	if first.Actor != audit.ActorAnonymous || first.Action != audit.ActionLoginRejected ||
		first.Target != "/auth/callback" || first.Result != audit.ResultRejected ||
		first.RemoteAddr != "192.0.2.7:5555" || first.Detail != "state mismatch" {
		t.Fatalf("first row = %+v", first)
	}
	if second.Actor != "admin01" || second.Action != audit.ActionAdminViewed || second.Target != "rental:R1" ||
		second.Result != audit.ResultOK || second.RemoteAddr != "192.0.2.7:5555" || !second.At.Equal(clk.Now()) {
		t.Fatalf("view row = %+v", second)
	}

	// AD-S002: a time window finds only what happened in it.
	only, err := rec.Between(context.Background(), clk.Now(), clk.Now().Add(time.Second), 100)
	if err != nil || len(only) != 1 || only[0].Action != audit.ActionAdminViewed {
		t.Fatalf("window = %+v, %v", only, err)
	}
}

func TestRecordSurvivesHangUp(t *testing.T) {
	pool := testkit.DB(t)
	clk := testkit.NewClock()
	rec := audit.New(pool, clk)

	// A client that disconnects right after a forged request is still recorded.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := rec.Record(ctx, audit.Entry{Actor: audit.ActorVendor, Action: audit.ActionHookSignatureRejected, Result: audit.ResultRejected}); err != nil {
		t.Fatalf("record with cancelled context: %v", err)
	}
	if n := len(all(t, rec, clk)); n != 1 {
		t.Fatalf("rows = %d, want 1", n)
	}
}

// 글자는 바이트 한도 안에서 글자 경계로 자른다: 자세한 내용(detail)은 900바이트, 나머지는 200바이트.
func TestRecordCleansText(t *testing.T) {
	pool := testkit.DB(t)
	clk := testkit.NewClock()
	rec := audit.New(pool, clk)

	if err := rec.Record(context.Background(), audit.Entry{
		Actor: audit.ActorAnonymous, Action: audit.ActionSessionRejected, Result: audit.ResultRejected,
		Target: "/api/v1/me\nforged line", Detail: "a\x00b",
	}); err != nil {
		t.Fatalf("record: %v", err)
	}
	long := "a" + strings.Repeat("가", 400) // 1,201 bytes; a cut at 200 or 900 bytes would split a character
	if err := rec.Record(context.Background(), audit.Entry{
		Actor: long, Action: long, Target: long, Result: long, RemoteAddr: long, Detail: long,
	}); err != nil {
		t.Fatalf("record: %v", err)
	}
	rows := all(t, rec, clk)
	if got := rows[0]; got.Target != "/api/v1/me?forged line" || got.Detail != "a?b" {
		t.Fatalf("target %q detail %q, control characters must not reach the log", got.Target, got.Detail)
	}
	got, text, detail := rows[1], "a"+strings.Repeat("가", 66), "a"+strings.Repeat("가", 299) // 199 and 898 bytes
	for field, v := range map[string]string{
		"actor": got.Actor, "action": got.Action, "target": got.Target, "result": got.Result, "remote address": got.RemoteAddr,
	} {
		if v != text {
			t.Errorf("%s: %d bytes, want the first 199 of at most 200", field, len(v))
		}
	}
	if got.Detail != detail {
		t.Errorf("detail: %d bytes, want the first 898 of at most 900", len(got.Detail))
	}
}

func TestRecordNeedsActorActionResult(t *testing.T) {
	pool := testkit.DB(t)
	clk := testkit.NewClock()
	rec := audit.New(pool, clk)
	for _, e := range []audit.Entry{
		{Action: audit.ActionServerStarted, Result: audit.ResultOK},
		{Actor: audit.ActorSystem, Result: audit.ResultOK},
		{Actor: audit.ActorSystem, Action: audit.ActionServerStarted},
	} {
		if err := rec.Record(context.Background(), e); err == nil {
			t.Fatalf("incomplete entry accepted: %+v", e)
		}
	}
	if n := len(all(t, rec, clk)); n != 0 {
		t.Fatalf("rows = %d, want 0", n)
	}
}

func TestAuditLogIsAppendOnly(t *testing.T) {
	pool := testkit.DB(t)
	clk := testkit.NewClock()
	rec := audit.New(pool, clk)
	if err := rec.Viewed(context.Background(), "admin01", "person:20260001"); err != nil {
		t.Fatalf("viewed: %v", err)
	}
	ctx := context.Background()
	for name, sql := range map[string]string{
		"update":   `UPDATE audit_log SET actor = 'someone-else'`,
		"delete":   `DELETE FROM audit_log`,
		"truncate": `TRUNCATE audit_log`,
	} {
		_, err := pool.Exec(ctx, sql)
		if err == nil || !strings.Contains(err.Error(), "append-only") {
			t.Fatalf("%s: err = %v, want append-only rejection", name, err)
		}
	}
	got := all(t, rec, clk)
	if len(got) != 1 || got[0].Actor != "admin01" {
		t.Fatalf("rows after change attempts = %+v", got)
	}
}

func TestClientAddrIgnoresForwardedHeader(t *testing.T) {
	req := httptest.NewRequest("GET", "/api/v1/me", nil)
	req.RemoteAddr = "198.51.100.4:40000"
	req.Header.Set("X-Forwarded-For", "203.0.113.9")
	if got := audit.ClientAddr(req); got != "198.51.100.4:40000" {
		t.Fatalf("client addr = %q; the forwarded header is the client's word", got)
	}

	var seen string
	h := audit.RemoteAddrMiddleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		seen = audit.RemoteAddrFrom(r.Context())
	}))
	h.ServeHTTP(httptest.NewRecorder(), req)
	if seen != "198.51.100.4:40000" {
		t.Fatalf("middleware stored %q", seen)
	}
	if got := audit.RemoteAddrFrom(context.Background()); got != "" {
		t.Fatalf("empty context gave %q", got)
	}
}
