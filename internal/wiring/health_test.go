package wiring

// 9-1단계 상태 확인과 프로세스 감시 (AD-A001). 이용자를 받을 수 있는지(OK)와 다시 켜면 나아지는지(Hung)는 다른 물음이다.

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"campusmobility/internal/testkit"
)

var errRefused = errors.New("connection refused to 10.0.0.7:5432")

// fakeHealth is a Health whose database and jobs the test decides.
type fakeHealth struct {
	*Health
	clock *testkit.Clock
	pings atomic.Int32
	dials atomic.Int32
	db    func(ctx context.Context) error // nil: answers
	jobs  string
	logs  bytes.Buffer
}

func newFakeHealth() *fakeHealth {
	f := &fakeHealth{clock: testkit.NewClock()}
	answer := func(ctx context.Context) error {
		if f.db == nil {
			return nil
		}
		return f.db(ctx)
	}
	f.Health = &Health{
		stuck: func() string { return f.jobs },
		ping:  func(ctx context.Context) error { f.pings.Add(1); return answer(ctx) },
		dial:  func(ctx context.Context) error { f.dials.Add(1); return answer(ctx) },
		now:   f.clock.Now, log: slog.New(slog.NewTextHandler(&f.logs, nil)),
	}
	return f
}

func TestHealthNeedsTheDatabaseAndTheJobs(t *testing.T) {
	refused := func(context.Context) error { return errRefused }
	for _, c := range []struct {
		name string
		db   func(context.Context) error
		jobs string
		want bool
		why  string // in the log
	}{
		{"both work", nil, "", true, ""},
		{"database down", refused, "", false, errRefused.Error()},
		{"jobs stuck", nil, "due checks hang", false, "due checks hang"},
		{"both: the database is the cause", refused, "due checks hang", false, errRefused.Error()},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeHealth()
			f.db, f.jobs = c.db, c.jobs
			if got := f.OK(context.Background()); got != c.want {
				t.Fatalf("OK = %v, want %v", got, c.want)
			}
			if c.why == "" && f.logs.Len() > 0 || !strings.Contains(f.logs.String(), c.why) {
				t.Fatalf("log = %q, want %q", f.logs.String(), c.why)
			}
		})
	}
}

// The log has one line when the answer changes, not one for every request.
func TestHealthLogsWhenTheAnswerChanges(t *testing.T) {
	f := newFakeHealth()
	ask := func(times int, want bool) (lines int) {
		t.Helper()
		f.logs.Reset()
		for range times {
			if got := f.OK(context.Background()); got != want {
				t.Fatalf("OK = %v, want %v", got, want)
			}
			f.clock.Advance(time.Second)
		}
		return strings.Count(f.logs.String(), "\n")
	}
	if n := ask(3, true); n != 0 {
		t.Errorf("a server that works logged %d lines", n)
	}
	f.db = func(context.Context) error { return errRefused }
	if n := ask(5, false); n != 1 {
		t.Errorf("database down, asked 5 times: %d lines, want 1", n)
	}
	f.db = nil
	if n := ask(5, true); n != 1 {
		t.Errorf("database back, asked 5 times: %d lines, want 1", n)
	}
	f.jobs = "due checks hang"
	if n := ask(2, false); n != 1 {
		t.Errorf("jobs stuck, asked twice: %d lines, want 1", n)
	}
}

// One answer serves everybody for a second, a no as well as a yes.
func TestHealthReusesAnAnswerForASecond(t *testing.T) {
	for _, db := range []func(context.Context) error{nil, func(context.Context) error { return errRefused }} {
		f := newFakeHealth()
		f.db = db
		want := db == nil
		for _, step := range []struct {
			after time.Duration
			pings int32
		}{{0, 1}, {0, 1}, {time.Second - time.Nanosecond, 1}, {time.Nanosecond, 2}, {999 * time.Millisecond, 2}, {time.Millisecond, 3}} {
			f.clock.Advance(step.after)
			if got := f.OK(context.Background()); got != want {
				t.Fatalf("OK = %v, want %v", got, want)
			}
			if n := f.pings.Load(); n != step.pings {
				t.Fatalf("after %s more: the database was asked %d times, want %d", step.after, n, step.pings)
			}
		}
	}
}

// Many requests at once ask the database once and all get its answer, also
// when the first caller hangs up while the database is thinking.
func TestHealthAsksOnceForManyRequests(t *testing.T) {
	f := newFakeHealth()
	asked, release := make(chan struct{}), make(chan struct{})
	f.db = func(ctx context.Context) error {
		close(asked) // a second question would panic
		<-release
		return ctx.Err()
	}
	ctx, hangUp := context.WithCancel(context.Background())
	var ok atomic.Int32
	var wg sync.WaitGroup
	ask := func(ctx context.Context) {
		wg.Go(func() {
			if f.OK(ctx) {
				ok.Add(1)
			}
		})
	}
	ask(ctx)
	<-asked
	for range 99 {
		ask(context.Background())
	}
	hangUp()
	close(release)
	wg.Wait()
	if n := f.pings.Load(); n != 1 || ok.Load() != 100 {
		t.Fatalf("100 requests: the database was asked %d times and %d got a yes, want 1 and 100", n, ok.Load())
	}
}

// The database has 2 seconds to answer, also for a caller who would wait longer.
func TestHealthGivesTheDatabaseTwoSeconds(t *testing.T) {
	f := newFakeHealth()
	var left time.Duration
	f.db = func(ctx context.Context) error {
		if until, ok := ctx.Deadline(); ok {
			left = time.Until(until)
		}
		return context.DeadlineExceeded
	}
	check := func(what string) {
		t.Helper()
		if left <= time.Second || left > 2*time.Second {
			t.Errorf("%s: the database has %s to answer, want about 2s", what, left)
		}
		left = 0
	}
	if f.OK(context.Background()) {
		t.Error("a database that does not answer in time is fine")
	}
	check("OK")
	f.jobs = "due checks hang"
	f.Hung(context.Background())
	check("Hung")
}

// A restart helps when a job hangs. It does not repair a database, and the
// jobs wait for a database that is down.
func TestHungIsNotADatabaseThatIsDown(t *testing.T) {
	refused := func(context.Context) error { return errRefused }
	for _, c := range []struct {
		name  string
		db    func(context.Context) error
		jobs  string
		want  string
		dials int32
	}{
		{"all works", nil, "", "", 0},
		{"database down, jobs come round", refused, "", "", 0},
		{"database down, jobs wait for it", refused, "due checks hang", "", 1},
		{"database answers, a job hangs", nil, "due checks hang", "due checks hang", 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeHealth()
			f.db, f.jobs = c.db, c.jobs
			if got := f.Hung(context.Background()); got != c.want {
				t.Errorf("Hung = %q, want %q", got, c.want)
			}
			if n := f.dials.Load(); n != c.dials {
				t.Errorf("the database was asked %d times, want %d", n, c.dials)
			}
		})
	}
}

// ---- a real database ----

func realHealth(pool *pgxpool.Pool, jobs string) *Health {
	return newHealth(pool, func() string { return jobs }, testkit.NewClock().Now, slog.New(slog.DiscardHandler))
}

// A pool whose connections are all held looks like a database that is down to
// every request, but a restart repairs it.
func TestHungSeesAPoolWithoutFreeConnections(t *testing.T) {
	pool := testkit.DB(t)
	ctx := context.Background()
	if !realHealth(pool, "").OK(ctx) {
		t.Fatal("a database that answers is not OK")
	}
	for range pool.Config().MaxConns {
		conn, err := pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Release()
	}
	if got := realHealth(pool, "bike list match hangs").Hung(ctx); got != "bike list match hangs" {
		t.Errorf("no free connection and a job that hangs: Hung = %q", got)
	}
	if realHealth(pool, "").OK(ctx) { // waits the 2 seconds
		t.Error("no request gets a connection, but OK says yes")
	}
}

// A database that takes the connection and then says nothing, like one whose
// disk hangs, is a database that is down.
func TestHealthWithADatabaseThatSaysNothing(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	pool, err := pgxpool.New(context.Background(), "postgres://nobody@"+ln.Addr().String()+"/none?sslmode=disable&connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if got := realHealth(pool, "bike list match hangs").Hung(ctx); got != "" {
		t.Errorf("silent database: Hung = %q, want no restart", got)
	}
	if realHealth(pool, "").OK(context.Background()) {
		t.Error("silent database: OK says yes")
	}
}
