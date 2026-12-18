package feerule_test

// 요금 규칙 파일 반영 (AD-M003, ADR-004, R014): 검사를 통과한 규칙만 10초 안에 새 버전이 되고,
// 틀린 파일은 반영하지 않고 직전 버전을 지키며, 같은 내용의 오류는 한 번만 기록한다.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"campusmobility/internal/shared/feerule"
	"campusmobility/internal/shared/store"
	"campusmobility/internal/testkit"
)

func ruleJSON(baseMin, baseKrw, unitMin, unitKrw, maxKrw, holdMin int) string {
	return fmt.Sprintf(`{"bike": {"baseMinutes": %d, "baseKrw": %d, "unitMinutes": %d, "unitKrw": %d, "maxKrw": %d, "holdMinutes": %d}}`,
		baseMin, baseKrw, unitMin, unitKrw, maxKrw, holdMin)
}

var (
	shipped = ruleJSON(30, 1000, 10, 300, 20000, 5)
	other   = ruleJSON(20, 1500, 5, 500, 30000, 8)
	otherV  = feerule.Rule{Base: 20 * time.Minute, BaseKRW: 1500, Unit: 5 * time.Minute, UnitKRW: 500, MaxKRW: 30000, Hold: 8 * time.Minute}
	wrong   = ruleJSON(30, 0, 10, 300, 20000, 5) // 기본 요금 0원
)

// logBuffer collects log lines from the watcher's goroutine and the test's.
type logBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logBuffer) count(s string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Count(l.b.String(), s)
}

type fixture struct {
	t     *testing.T
	pool  *pgxpool.Pool
	clock *testkit.Clock
	path  string
	logs  *logBuffer
}

func setup(t *testing.T) *fixture {
	t.Helper()
	return &fixture{
		t: t, pool: testkit.DB(t), clock: testkit.NewClock(),
		path: filepath.Join(t.TempDir(), "fee-rules.json"), logs: &logBuffer{},
	}
}

// save is the operator saving the file.
func (f *fixture) save(content string) {
	f.t.Helper()
	if err := os.WriteFile(f.path, []byte(content), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

// watcher is one server's watcher; a second one is the server after a restart.
func (f *fixture) watcher(every time.Duration) *feerule.Watcher {
	return feerule.NewWatcher(f.pool, f.clock, slog.New(slog.NewTextHandler(f.logs, nil)), f.path, every)
}

func (f *fixture) poll(w *feerule.Watcher, want feerule.Outcome, version int64) feerule.Result {
	f.t.Helper()
	res, err := w.Poll(context.Background())
	if err != nil {
		f.t.Fatal(err)
	}
	if res.Outcome != want || res.Version != version {
		f.t.Fatalf("poll: %+v, want outcome %d version %d", res, want, version)
	}
	return res
}

func (f *fixture) current() feerule.Version {
	f.t.Helper()
	v, err := feerule.NewBook(f.pool).Current(context.Background())
	if err != nil {
		f.t.Fatal(err)
	}
	return v
}

type versionRow struct {
	version   int64
	rule      string
	sha       *string
	appliedAt time.Time
}

func (f *fixture) versions() []versionRow {
	f.t.Helper()
	rows, err := f.pool.Query(context.Background(),
		`SELECT version, rule::text, content_sha256, applied_at FROM fee_rule_versions ORDER BY version`)
	if err != nil {
		f.t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (versionRow, error) {
		var v versionRow
		return v, r.Scan(&v.version, &v.rule, &v.sha, &v.appliedAt)
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return out
}

type errorRow struct {
	at      time.Time
	sha     *string
	message string
}

func (f *fixture) errors() []errorRow {
	f.t.Helper()
	rows, err := f.pool.Query(context.Background(), `SELECT at, content_sha256, message FROM fee_rule_errors ORDER BY id`)
	if err != nil {
		f.t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (errorRow, error) {
		var e errorRow
		return e, r.Scan(&e.at, &e.sha, &e.message)
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return out
}

func sha(content string) string {
	h := sha256.Sum256([]byte(content))
	return hex.EncodeToString(h[:])
}

// 저장한 변경은 10초 안에(여기서는 짧은 주기로) 새 버전이 되고, 그 시각은 시계 포트에서 온다.
func TestWatcherAppliesASavedChangeWithin10Seconds(t *testing.T) {
	f := setup(t)
	f.save(shipped)
	w := f.watcher(20 * time.Millisecond)
	f.poll(w, feerule.Same, 1) // the start: the shipped values are version 1

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.Run(ctx); close(done) }()

	f.clock.Advance(time.Hour)
	saved := time.Now()
	f.save(other)
	for f.current().Number != 2 {
		if time.Since(saved) > 10*time.Second {
			t.Fatal("the saved change was not applied within 10 seconds")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done

	v := f.current()
	if v.Bike != otherV || !v.AppliedAt.Equal(f.clock.Now()) {
		t.Fatalf("version 2: %+v", v)
	}
	rows := f.versions()
	if len(rows) != 2 || rows[1].sha == nil || *rows[1].sha != sha(other) || rows[0].sha != nil {
		t.Fatalf("history: %+v", rows)
	}
	if f.logs.count("fee rule applied") != 1 {
		t.Fatalf("logs: %s", f.logs.b.String())
	}
}

// 틀린 파일은 반영하지 않는다: 직전 버전이 그대로이고, 같은 내용의 오류는 한 번만 남는다
// (2초마다 다시 읽어도, 다시 켜도).
func TestWatcherKeepsTheVersionWhenTheFileIsWrong(t *testing.T) {
	f := setup(t)
	f.save(other)
	w := f.watcher(0)
	f.poll(w, feerule.Applied, 2)

	f.clock.Advance(time.Minute)
	foundAt := f.clock.Now()
	f.save(wrong)
	res := f.poll(w, feerule.Rejected, 2)
	if res.Problem != "bike.baseKrw: 100원 이상 50,000원 이하여야 합니다 (지금 0)" {
		t.Fatalf("problem %q", res.Problem)
	}
	f.clock.Advance(2 * time.Second)
	f.poll(w, feerule.Unchanged, 0)
	f.clock.Advance(time.Minute)
	f.poll(f.watcher(0), feerule.Rejected, 2) // after a restart: still not applied, not recorded again

	if v := f.current(); v.Number != 2 || v.Bike != otherV {
		t.Fatalf("current %+v, want version 2 kept", v)
	}
	errs := f.errors()
	if len(errs) != 1 || !errs[0].at.Equal(foundAt) || errs[0].sha == nil || *errs[0].sha != sha(wrong) || errs[0].message != res.Problem {
		t.Fatalf("errors %+v", errs)
	}
	if f.logs.count("fee rule file not applied") != 2 || f.logs.count("recorded=true") != 1 {
		t.Fatalf("one warning per server, recorded once: %s", f.logs.b.String())
	}

	// 다른 틀린 내용은 따로 남는다. 고치면 반영된다.
	f.save(ruleJSON(30, 1000, 10, 300, 20000, 99))
	f.poll(w, feerule.Rejected, 2)
	f.save(shipped)
	f.poll(w, feerule.Applied, 3)
	if n := len(f.errors()); n != 2 {
		t.Fatalf("%d errors, want 2", n)
	}
}

// 변경 이력: 반영할 때마다 버전이 1씩 늘고, 예전 값으로 되돌려도 새 버전이 된다.
// 값이 같고 모양만 다른 저장은 새 버전을 만들지 않는다.
func TestWatcherKeepsHistory(t *testing.T) {
	f := setup(t)
	w := f.watcher(0)
	contents := []string{other, ruleJSON(30, 1200, 10, 300, 20000, 5), shipped}
	for i, c := range contents {
		f.clock.Advance(time.Minute)
		f.save(c)
		f.poll(w, feerule.Applied, int64(i+2))
	}
	f.save(strings.ReplaceAll(shipped, " ", "\n")) // same values, another layout
	f.poll(w, feerule.Same, 4)

	rows := f.versions()
	if len(rows) != 4 {
		t.Fatalf("history %+v", rows)
	}
	start := testkit.NewClock().Now()
	for i, c := range contents {
		r := rows[i+1]
		if r.version != int64(i+2) || r.sha == nil || *r.sha != sha(c) || !r.appliedAt.Equal(start.Add(time.Duration(i+1)*time.Minute)) {
			t.Errorf("version %d: %+v", i+2, r)
		}
	}
	if rows[3].rule != rows[0].rule {
		t.Errorf("back to the shipped values: %s, version 1 %s", rows[3].rule, rows[0].rule)
	}
	if _, err := f.pool.Exec(context.Background(), `UPDATE fee_rule_versions SET rule = '{}' WHERE version = 2`); err == nil {
		t.Error("history changed")
	}
}

// 파일이 없거나 읽을 수 없어도 직전 버전을 쓰고, 그 사실을 한 번만 남긴다.
func TestWatcherMissingOrUnreadableFile(t *testing.T) {
	f := setup(t)
	w := f.watcher(0)
	res := f.poll(w, feerule.Rejected, 1)
	if res.Problem != "요금 규칙 파일이 없습니다 ("+f.path+")" {
		t.Fatalf("problem %q", res.Problem)
	}
	f.poll(w, feerule.Unchanged, 0)
	f.poll(f.watcher(0), feerule.Rejected, 1) // restart: not recorded again
	if errs := f.errors(); len(errs) != 1 || errs[0].sha != nil {
		t.Fatalf("errors %+v", errs)
	}

	f.path = t.TempDir() // a directory where the file should be
	res = f.poll(f.watcher(0), feerule.Rejected, 1)
	if !strings.HasPrefix(res.Problem, "요금 규칙 파일을 읽을 수 없습니다 ("+f.path+")") {
		t.Fatalf("problem %q", res.Problem)
	}

	big := filepath.Join(t.TempDir(), "big.json")
	if err := os.WriteFile(big, []byte(strings.Repeat(" ", feerule.MaxFileBytes)+shipped), 0o600); err != nil {
		t.Fatal(err)
	}
	f.path = big
	res = f.poll(f.watcher(0), feerule.Rejected, 1)
	if res.Problem != fmt.Sprintf("파일이 너무 큽니다 (%d바이트, 최대 %d바이트)", feerule.MaxFileBytes+1, feerule.MaxFileBytes) {
		t.Fatalf("problem %q", res.Problem)
	}
}

// 서버 둘이 같은 파일을 동시에 읽어도 버전은 하나만 생긴다.
func TestWatchersApplyOnce(t *testing.T) {
	f := setup(t)
	f.save(other)
	ws := []*feerule.Watcher{f.watcher(0), f.watcher(0), f.watcher(0)}
	results := make([]feerule.Result, len(ws))
	errs := make([]error, len(ws))
	var wg sync.WaitGroup
	for i, w := range ws {
		wg.Go(func() { results[i], errs[i] = w.Poll(context.Background()) })
	}
	wg.Wait()
	applied := 0
	for i, r := range results {
		if errs[i] != nil {
			t.Fatal(errs[i])
		}
		if r.Version != 2 {
			t.Fatalf("result %+v", r)
		}
		if r.Outcome == feerule.Applied {
			applied++
		}
	}
	if applied != 1 || len(f.versions()) != 2 {
		t.Fatalf("applied %d times, %d versions", applied, len(f.versions()))
	}
}

// DB 오류는 오류로 돌려주고, 같은 내용을 다음 번에 다시 처리한다.
func TestWatcherRetriesAfterADatabaseError(t *testing.T) {
	f := setup(t)
	w := f.watcher(0)
	stopped, cancel := context.WithCancel(context.Background())
	cancel()

	f.save(other)
	if _, err := w.Poll(stopped); err == nil {
		t.Fatal("apply without the database")
	}
	f.poll(w, feerule.Applied, 2)

	f.save(wrong)
	if _, err := w.Poll(stopped); err == nil {
		t.Fatal("reject without the database")
	}
	f.poll(w, feerule.Rejected, 2)
}

// Run이 DB 오류를 만나면 기록하고 계속 돈다.
func TestWatcherRunLogsDatabaseErrors(t *testing.T) {
	f := setup(t)
	f.save(other)
	w := f.watcher(10 * time.Millisecond)
	f.pool.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.Run(ctx); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for f.logs.count("fee rule file poll failed") < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("no error logged: %s", f.logs.b.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
}

// 버전 읽기: 이용 건이 고정한 버전은 번호로, 트랜잭션 안에서도 읽는다.
func TestBook(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	b := feerule.NewBook(f.pool)
	v1, err := b.Get(ctx, 1)
	if err != nil || v1.Number != 1 || v1.Bike != feerule.Default() {
		t.Fatalf("version 1: %+v, %v", v1, err)
	}
	if _, err := b.Get(ctx, 2); err == nil {
		t.Fatal("version 2 does not exist yet")
	}
	f.save(other)
	f.poll(f.watcher(0), feerule.Applied, 2)
	err = store.InTx(ctx, f.pool, func(tx pgx.Tx) error {
		v2, err := b.GetIn(ctx, tx, 2)
		if err == nil && v2.Bike != otherV {
			err = fmt.Errorf("version 2: %+v", v2)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if cur, err := b.Current(ctx); err != nil || cur.Number != 2 {
		t.Fatalf("current %+v, %v", cur, err)
	}
	if _, err := feerule.NewBook(f.pool).Current(canceled()); err == nil {
		t.Fatal("current without the database")
	}
	if v, err := b.Get(canceled(), 1); err != nil || v.Number != 1 {
		t.Fatalf("a version read once is kept: %+v, %v", v, err)
	}
}

func canceled() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

// 관리자 화면에 보일 파일의 문제 (F25): 지금 파일이 틀렸으면 그 이유, 고치면 없음.
// 같은 파일을 2초마다 다시 읽어도 문제가 사라진 것처럼 보이지 않는다.
func TestWatcherProblem(t *testing.T) {
	var none *feerule.Watcher
	if p := none.Problem(); p != "" {
		t.Fatalf("no file configured: %q", p)
	}

	f := setup(t)
	w := f.watcher(0)
	want := func(when, problem string) {
		t.Helper()
		if got := w.Problem(); got != problem {
			t.Fatalf("%s: problem %q, want %q", when, got, problem)
		}
	}
	const baseKrw = "bike.baseKrw: 100원 이상 50,000원 이하여야 합니다 (지금 0)"
	missing := "요금 규칙 파일이 없습니다 (" + f.path + ")"
	want("before the first poll", "")
	f.save(other)
	f.poll(w, feerule.Applied, 2)
	want("applied", "")
	f.save(wrong)
	f.poll(w, feerule.Rejected, 2)
	want("a wrong file", baseKrw)
	for range 2 {
		f.poll(w, feerule.Unchanged, 0)
		want("the same wrong file again", baseKrw)
	}

	// 고친 파일을 DB에 반영하지 못했으면 아직 쓰는 것이 아니다.
	f.save(other)
	if _, err := w.Poll(canceled()); err == nil {
		t.Fatal("applied without the database")
	}
	want("fixed, but not applied yet", baseKrw)
	f.poll(w, feerule.Same, 2)
	want("fixed", "")
	f.poll(w, feerule.Unchanged, 0)
	want("still fixed", "")

	if err := os.Remove(f.path); err != nil {
		t.Fatal(err)
	}
	f.poll(w, feerule.Rejected, 2)
	want("no file", missing)
	f.poll(w, feerule.Unchanged, 0)
	want("still no file", missing)
	f.save(wrong) // recorded before: not recorded again, but wrong now
	f.poll(w, feerule.Rejected, 2)
	want("a file that was wrong before", baseKrw)
	if n := len(f.errors()); n != 2 {
		t.Fatalf("%d errors recorded, want 2", n)
	}
	f.save(shipped)
	f.poll(w, feerule.Applied, 3)
	want("another good file", "")
}

// 요금 규칙 화면의 이력: 버전과 파일 오류를 최근 것부터 정한 개수까지.
func TestBookVersionsAndFileErrors(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	b := feerule.NewBook(f.pool)
	versions := func(limit int) []int64 {
		t.Helper()
		got, err := b.Versions(ctx, limit)
		if err != nil {
			t.Fatal(err)
		}
		numbers := []int64{}
		for _, v := range got {
			numbers = append(numbers, v.Number)
		}
		return numbers
	}
	if got := versions(20); !slices.Equal(got, []int64{1}) {
		t.Fatalf("a new database: versions %v", got)
	}
	if got, err := b.FileErrors(ctx, 20); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("a new database: errors %v %v, want an empty list", got, err)
	}

	w := f.watcher(0)
	start := f.clock.Now()
	f.clock.Advance(time.Minute)
	f.save(other)
	f.poll(w, feerule.Applied, 2)
	f.clock.Advance(time.Minute)
	for _, hold := range []int{98, 99} { // two wrong files at the same moment
		f.save(ruleJSON(30, 1000, 10, 300, 20000, hold))
		f.poll(w, feerule.Rejected, 2)
	}
	f.clock.Advance(time.Minute)
	f.save(wrong)
	f.poll(w, feerule.Rejected, 2)
	f.save(shipped)
	f.poll(w, feerule.Applied, 3)

	if got := versions(20); !slices.Equal(got, []int64{3, 2, 1}) {
		t.Errorf("versions %v", got)
	}
	if got := versions(2); !slices.Equal(got, []int64{3, 2}) {
		t.Errorf("the latest two versions: %v", got)
	}
	all, err := b.Versions(ctx, 20)
	if err != nil || all[1].Bike != otherV || !all[1].AppliedAt.Equal(start.Add(time.Minute)) ||
		all[0].Bike != feerule.Default() || !all[0].AppliedAt.Equal(start.Add(3*time.Minute)) {
		t.Errorf("versions %+v %v", all, err)
	}

	holdProblem := func(min int) string {
		return fmt.Sprintf("bike.holdMinutes: 1분 이상 30분 이하여야 합니다 (지금 %d)", min)
	}
	want := []feerule.FileError{
		{At: start.Add(3 * time.Minute), Message: "bike.baseKrw: 100원 이상 50,000원 이하여야 합니다 (지금 0)"},
		{At: start.Add(2 * time.Minute), Message: holdProblem(99)},
		{At: start.Add(2 * time.Minute), Message: holdProblem(98)},
	}
	for limit, want := range map[int][]feerule.FileError{20: want, 2: want[:2]} {
		got, err := b.FileErrors(ctx, limit)
		if err != nil || !slices.EqualFunc(got, want, func(a, b feerule.FileError) bool { return a.At.Equal(b.At) && a.Message == b.Message }) {
			t.Errorf("at most %d errors: %+v %v\nwant %+v", limit, got, err, want)
		}
	}
	for what, read := range map[string]func() error{
		"versions": func() error { _, err := b.Versions(canceled(), 20); return err },
		"errors":   func() error { _, err := b.FileErrors(canceled(), 20); return err },
	} {
		if read() == nil {
			t.Errorf("%s without the database", what)
		}
	}
}
