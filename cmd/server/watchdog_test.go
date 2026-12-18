package main

// 9-1단계 프로세스 감시 (docs/implementation-plan.md 2장 9단계, AD-A001): 앱이 실제로 응답할 때만 systemd 에 알린다.

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// fakeSystemd listens where systemd would, at path.
func fakeSystemd(t *testing.T, path string) *net.UnixConn {
	t.Helper()
	conn, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: path, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// shortDir is a directory whose socket paths fit the system's limit of about 100 bytes.
func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "sd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// received returns the next message within the time, or "".
func received(t *testing.T, conn *net.UnixConn, within time.Duration) string {
	t.Helper()
	if err := conn.SetReadDeadline(time.Now().Add(within)); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 256)
	n, err := conn.Read(b)
	if err != nil {
		return ""
	}
	return string(b[:n])
}

func TestReadSystemd(t *testing.T) {
	self := strconv.Itoa(os.Getpid())
	for _, c := range []struct {
		name, socket, usec, pid string
		want                    systemd
		bad                     string // in the error
	}{
		{name: "developer PC"},
		{name: "watchdog without a socket", usec: "20000000", want: systemd{}},
		{name: "no watchdog", socket: "/run/systemd/notify", want: systemd{socket: "/run/systemd/notify"}},
		{name: "watchdog", socket: "/run/systemd/notify", usec: "20000000", pid: self, want: systemd{"/run/systemd/notify", 20 * time.Second}},
		{name: "watchdog without a pid", socket: "@campus", usec: "500000", want: systemd{"@campus", 500 * time.Millisecond}},
		{name: "watchdog of another process", socket: "@campus", usec: "20000000", pid: "1", want: systemd{socket: "@campus"}},
		{name: "relative path", socket: "notify", bad: "NOTIFY_SOCKET"},
		{name: "not a number", socket: "@campus", usec: "20s", bad: "WATCHDOG_USEC"},
		{name: "zero", socket: "@campus", usec: "0", bad: "WATCHDOG_USEC"},
		{name: "negative", socket: "@campus", usec: "-1", bad: "WATCHDOG_USEC"},
		{name: "overflows a duration", socket: "@campus", usec: "9223372036854775807", bad: "WATCHDOG_USEC"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := readSystemd(envOf(map[string]string{"NOTIFY_SOCKET": c.socket, "WATCHDOG_USEC": c.usec, "WATCHDOG_PID": c.pid}))
			if c.bad != "" {
				if err == nil || !strings.Contains(err.Error(), c.bad) {
					t.Fatalf("error = %v, want one about %s", err, c.bad)
				}
				return
			}
			if err != nil || got != c.want {
				t.Fatalf("got %+v, %v, want %+v", got, err, c.want)
			}
		})
	}
}

func TestNotify(t *testing.T) {
	if err := (systemd{}).notify("READY=1"); err != nil {
		t.Errorf("without systemd: %v", err)
	}

	path := filepath.Join(shortDir(t), "notify")
	conn := fakeSystemd(t, path)
	if err := (systemd{socket: path}).notify("READY=1"); err != nil {
		t.Fatal(err)
	}
	if got := received(t, conn, time.Second); got != "READY=1" {
		t.Errorf("systemd got %q, want READY=1", got)
	}

	if err := (systemd{socket: path + "-gone"}).notify("READY=1"); err == nil {
		t.Error("a message nobody can receive is not reported")
	}
}

// A name that starts with @ is an abstract socket on Linux. Elsewhere it is
// a file of that name in the working directory, so the test runs anywhere.
func TestNotifyAbstractSocket(t *testing.T) {
	t.Chdir(shortDir(t))
	name := "@campus-test-" + strconv.Itoa(os.Getpid())
	conn := fakeSystemd(t, name)
	if err := (systemd{socket: name}).notify("STOPPING=1"); err != nil {
		t.Fatal(err)
	}
	if got := received(t, conn, time.Second); got != "STOPPING=1" {
		t.Errorf("systemd got %q, want STOPPING=1", got)
	}
}

func TestSelfAddr(t *testing.T) {
	for in, want := range map[string]string{
		"127.0.0.1:8080": "127.0.0.1:8080",
		"0.0.0.0:8080":   "127.0.0.1:8080",
		"[::]:8081":      "127.0.0.1:8081",
		"[::1]:8081":     "[::1]:8081",
		"10.8.0.1:8081":  "10.8.0.1:8081",
	} {
		a, err := net.ResolveTCPAddr("tcp", in)
		if err != nil {
			t.Fatal(err)
		}
		if got := selfAddr(a); got != want {
			t.Errorf("listening on %s: asks %s, want %s", in, got, want)
		}
	}
}

// The secret ends a request before the allow list and serves nothing. Every
// other request reaches the allow list as before.
func TestAnswerSelfCheck(t *testing.T) {
	secret := newSelfCheckSecret()
	for _, c := range []struct {
		name, secret string
		header       []string
		passes       bool // on to the allow list
	}{
		{"the server itself", secret, []string{secret}, false},
		{"anybody else", secret, nil, true},
		{"a guess of the same length", secret, []string{newSelfCheckSecret()}, true},
		{"the beginning of the secret", secret, []string{secret[:10]}, true},
		{"an empty header", secret, []string{""}, true},
		{"no secret was made", "", []string{""}, true},
		{"no secret was made, no header", "", nil, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			passed := false
			h := answerSelfCheck(c.secret, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				passed = true
				w.WriteHeader(http.StatusForbidden)
			}))
			req, rec := httptest.NewRequest(http.MethodGet, "/admin/api/v1/me", nil), httptest.NewRecorder()
			if c.header != nil {
				req.Header[http.CanonicalHeaderKey(selfCheckHeader)] = c.header
			}
			h.ServeHTTP(rec, req)
			if passed != c.passes {
				t.Fatalf("reached the allow list: %v, want %v", passed, c.passes)
			}
			if !c.passes && (rec.Code != http.StatusNoContent || rec.Body.Len() != 0) {
				t.Errorf("the server's own check gets %d %q, want an empty 204", rec.Code, rec.Body)
			}
		})
	}
	if a, b := newSelfCheckSecret(), newSelfCheckSecret(); a == b || len(a) < 26 {
		t.Errorf("secrets %q and %q: want a new one of 128 bits every time", a, b)
	}
}

// ---- tick ----

// watched is a server with two listeners that have half a second to answer.
type watched struct {
	dog           *watchdog
	systemd       *net.UnixConn
	public, admin *listener
	hung          string
	logs          bytes.Buffer
}

const shortWatchdog = 1500 * time.Millisecond

// listener answers with a status until the test makes it hang.
type listener struct {
	mu     sync.Mutex
	status int
	hang   chan struct{} // not nil: requests wait for it
	seen   []*http.Request
}

func (l *listener) set(status int, hang chan struct{}) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.status, l.hang = status, hang
}

func (l *listener) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	l.mu.Lock()
	status, hang := l.status, l.hang
	l.seen = append(l.seen, r)
	l.mu.Unlock()
	if hang != nil {
		select {
		case <-hang:
		case <-r.Context().Done():
		}
	}
	w.WriteHeader(status)
}

func newWatched(t *testing.T) *watched {
	t.Helper()
	w := &watched{public: &listener{status: http.StatusOK}, admin: &listener{status: http.StatusForbidden}}
	path := filepath.Join(shortDir(t), "notify")
	w.systemd = fakeSystemd(t, path)
	secret := newSelfCheckSecret()
	pub, adm := httptest.NewServer(w.public), httptest.NewServer(answerSelfCheck(secret, w.admin))
	t.Cleanup(pub.Close)
	t.Cleanup(adm.Close)
	w.dog = newWatchdog(systemd{socket: path, watchdog: shortWatchdog}, pub.Listener.Addr(), adm.Listener.Addr(), secret,
		func(context.Context) string { return w.hung }, slog.New(slog.NewTextHandler(&w.logs, nil)))
	return w
}

// tick runs one check and reports whether systemd was told that all is well.
func (w *watched) tick(t *testing.T) bool {
	t.Helper()
	w.dog.tick(context.Background())
	got := received(t, w.systemd, 20*time.Millisecond)
	if got != "" && got != "WATCHDOG=1" {
		t.Fatalf("systemd got %q", got)
	}
	return got != ""
}

func (w *watched) lines() int {
	defer w.logs.Reset()
	return strings.Count(w.logs.String(), "\n")
}

// Three checks fit into systemd's limit, so one that fails is forgiven, and
// a check gives up before the next one is due.
func TestWatchdogTiming(t *testing.T) {
	addr := &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1}
	for _, limit := range []time.Duration{time.Second, 20 * time.Second, time.Minute} {
		var left time.Duration
		hung := func(ctx context.Context) string {
			if until, ok := ctx.Deadline(); ok {
				left = time.Until(until)
			}
			return ""
		}
		w := newWatchdog(systemd{socket: "@x", watchdog: limit}, addr, addr, "s", hung, slog.New(slog.DiscardHandler))
		if w.every >= limit/2 || w.every <= 0 {
			t.Errorf("WatchdogSec=%s: checks every %s, want less than half of it", limit, w.every)
		}
		w.tick(context.Background())
		if left <= 0 || left > w.every || left > 3*time.Second {
			t.Errorf("WatchdogSec=%s: a check may take %s, want at most 3s and no longer than until the next one", limit, left)
		}
	}
}

func TestWatchdogSignalsWhileEverythingAnswers(t *testing.T) {
	w := newWatched(t)
	for range 3 {
		if !w.tick(t) {
			t.Fatalf("everything answers but systemd is not told: %s", w.logs.String())
		}
	}
	if n := w.lines(); n != 0 {
		t.Errorf("a server that works logged %d lines", n)
	}
	// The check asks the public listener like any browser, without the secret,
	// and never reaches the allow list of the admin listener.
	if n := len(w.public.seen); n != 3 {
		t.Errorf("the public listener was asked %d times, want 3", n)
	}
	for _, r := range w.public.seen {
		if r.URL.Path != "/api/v1/bikes" || r.Header.Get(selfCheckHeader) != "" || r.Header.Get("Cookie") != "" {
			t.Errorf("the public listener was asked %s %v", r.URL, r.Header)
		}
	}
	if n := len(w.admin.seen); n != 0 {
		t.Errorf("the check reached the allow list %d times", n)
	}
}

// Whatever does not work, systemd hears nothing, the log says why once, and
// the signal is back with the first check that passes.
func TestWatchdogIsSilentWhileSomethingDoesNotWork(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	for _, c := range []struct {
		name         string
		break_, mend func(*watched)
		why          string
	}{
		{"public listener hangs", func(w *watched) { w.public.set(200, release) }, func(w *watched) { w.public.set(200, nil) }, "public listener does not answer"},
		{"public listener fails", func(w *watched) { w.public.set(500, nil) }, func(w *watched) { w.public.set(200, nil) }, "public listener answers 500"},
		{"a job hangs", func(w *watched) { w.hung = "due checks hang" }, func(w *watched) { w.hung = "" }, "due checks hang"},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWatched(t)
			if !w.tick(t) {
				t.Fatalf("not told at first: %s", w.logs.String())
			}
			c.break_(w)
			for range 3 {
				if w.tick(t) {
					t.Fatal("systemd was told that all is well")
				}
			}
			if got := w.logs.String(); !strings.Contains(got, c.why) {
				t.Errorf("log = %q, want %q", got, c.why)
			}
			if n := w.lines(); n != 1 {
				t.Errorf("%d lines for three failed checks, want 1", n)
			}
			c.mend(w)
			if !w.tick(t) || !w.tick(t) {
				t.Errorf("it works again but systemd is not told: %s", w.logs.String())
			}
			if n := w.lines(); n != 1 {
				t.Errorf("%d lines for the recovery, want 1", n)
			}
		})
	}
}

// The admin listener's own failures: it takes the connection and never
// answers, it is gone, or something else answers in its place.
func TestWatchdogIsSilentWithoutTheAdminListener(t *testing.T) {
	silent, err := net.Listen("tcp", "127.0.0.1:0") // accepted by the system, read by nobody
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	other := httptest.NewServer(&listener{status: http.StatusOK})
	defer other.Close()
	gone, err := net.ResolveTCPAddr("tcp", freeAddr(t))
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		admin net.Addr
		why   string
	}{
		"hangs":                 {silent.Addr(), "admin listener does not answer"},
		"gone":                  {gone, "admin listener does not answer"},
		"somebody else answers": {other.Listener.Addr(), "admin listener answers 200"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWatched(t)
			pub := httptest.NewServer(w.public)
			defer pub.Close()
			signals := 0
			w.dog = newWatchdog(systemd{socket: "@unused", watchdog: shortWatchdog}, pub.Listener.Addr(), c.admin, "secret",
				func(context.Context) string { return "" }, slog.New(slog.NewTextHandler(&w.logs, nil)))
			w.dog.signal = func() error { signals++; return nil }
			begin := time.Now()
			w.dog.tick(context.Background())
			if took := time.Since(begin); took > 3*time.Second {
				t.Errorf("the check took %s, want it to give up after half a second", took)
			}
			if got := w.logs.String(); signals != 0 || !strings.Contains(got, c.why) {
				t.Errorf("%d signals, log = %q, want none and %q", signals, got, c.why)
			}
		})
	}
}

// A check cut short because the server stops is neither a signal nor a failure.
func TestWatchdogSaysNothingWhenTheServerStops(t *testing.T) {
	w := newWatched(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	w.dog.tick(ctx)
	if got := received(t, w.systemd, 20*time.Millisecond); got != "" || w.logs.Len() != 0 {
		t.Fatalf("systemd got %q, log = %q, want nothing", got, w.logs.String())
	}
}

// ---- the whole server ----

// dbProxy stands between the server and the database and can make the
// database go silent, like one whose disk hangs.
type dbProxy struct {
	addr   string
	mu     sync.Mutex
	thawed *sync.Cond
	frozen bool
}

func newDBProxy(t *testing.T, to string) *dbProxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &dbProxy{addr: ln.Addr().String()}
	p.thawed = sync.NewCond(&p.mu)
	t.Cleanup(func() { _ = ln.Close(); p.freeze(false) })
	pipe := func(dst, src net.Conn) {
		defer dst.Close()
		b := make([]byte, 32<<10)
		for {
			n, err := src.Read(b)
			p.mu.Lock()
			for p.frozen {
				p.thawed.Wait()
			}
			p.mu.Unlock()
			if n > 0 {
				if _, err := dst.Write(b[:n]); err != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}
	go func() {
		for {
			in, err := ln.Accept()
			if err != nil {
				return
			}
			out, err := net.Dial("tcp", to)
			if err != nil {
				_ = in.Close()
				continue
			}
			go pipe(out, in)
			go pipe(in, out)
		}
	}()
	return p
}

func (p *dbProxy) freeze(on bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.frozen = on
	p.thawed.Broadcast()
}

// Under systemd the server says READY=1 when both listeners answer, then
// WATCHDOG=1 again and again, and STOPPING=1 at the end. A database that goes
// silent changes GET /healthz and not the signal. The self-check leaves no
// audit row although the allow list refuses this computer, and it opens the
// admin listener for nobody.
func TestRunUnderSystemd(t *testing.T) {
	dbURL := testSchemaURL(t)
	u, err := url.Parse(dbURL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := newDBProxy(t, u.Host)
	u.Host = proxy.addr
	path := filepath.Join(shortDir(t), "notify")
	conn := fakeSystemd(t, path)
	pub, adm := freeAddr(t), freeAddr(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, slog.New(slog.DiscardHandler), envOf(map[string]string{
			"DATABASE_URL": u.String(), "HOLIDAYS_FILE": "../../config/holidays.json", "LEGAL_DOCUMENTS_FILE": "../../config/legal-documents.json",
			"LISTEN_ADDR": pub, "ADMIN_LISTEN_ADDR": adm, "ADMIN_ALLOW_CIDRS": "10.8.0.0/24",
			"NOTIFY_SOCKET": path, "WATCHDOG_USEC": "600000", "WATCHDOG_PID": strconv.Itoa(os.Getpid()),
		}))
	}()

	if got := received(t, conn, 20*time.Second); got != "READY=1" {
		select {
		case err := <-done:
			t.Fatalf("run stopped: %v", err)
		default:
			t.Fatalf("the first message is %q, want READY=1", got)
		}
	}
	for _, a := range []string{pub, adm} {
		if c, err := net.DialTimeout("tcp", a, time.Second); err != nil {
			t.Errorf("READY=1 before %s listens: %v", a, err)
		} else {
			_ = c.Close()
		}
	}
	signals := func(when string, n int) {
		t.Helper()
		for range n {
			if got := received(t, conn, 5*time.Second); got != "WATCHDOG=1" {
				t.Fatalf("%s: systemd got %q, want WATCHDOG=1", when, got)
			}
		}
	}
	health := func(when string, want int) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for {
			st, body := get(t, "http://"+pub+"/healthz")
			if st == want {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: /healthz answers %d %s, want %d", when, st, body, want)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	signals("running", 3)
	health("running", http.StatusOK)

	proxy.freeze(true)
	health("the database is silent", http.StatusServiceUnavailable)
	for received(t, conn, time.Millisecond) != "" { // what was sent before
	}
	signals("the database is silent", 3)
	proxy.freeze(false)
	health("the database is back", http.StatusOK)

	rejected := func() (n int) {
		t.Helper()
		pool, err := pgxpool.New(context.Background(), dbURL)
		if err != nil {
			t.Fatal(err)
		}
		defer pool.Close()
		if err := pool.QueryRow(context.Background(), "SELECT count(*) FROM audit_log WHERE action = 'admin.ip_rejected'").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := rejected(); n != 0 {
		t.Errorf("the self-check left %d audit rows", n)
	}
	req, _ := http.NewRequest(http.MethodGet, "http://"+adm+"/admin/api/v1/me", nil)
	req.Header.Set(selfCheckHeader, "a guess")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, res.Body)
	_ = res.Body.Close()
	if n := rejected(); res.StatusCode != http.StatusForbidden || n != 1 {
		t.Errorf("another program on this computer: %d and %d audit rows, want 403 and 1", res.StatusCode, n)
	}

	cancel()
	last := ""
	for m := received(t, conn, 5*time.Second); m != ""; m = received(t, conn, 200*time.Millisecond) {
		last = m
	}
	if last != "STOPPING=1" {
		t.Errorf("the last message is %q, want STOPPING=1", last)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("run after shutdown: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("run did not stop")
	}
}

// A wrong value from systemd stops the start before the database is asked.
func TestRunRefusesAWrongWatchdogSetting(t *testing.T) {
	err := run(context.Background(), slog.New(slog.DiscardHandler), envOf(map[string]string{
		"DATABASE_URL": "postgres://nobody@127.0.0.1:1/none", "NOTIFY_SOCKET": "@campus", "WATCHDOG_USEC": "20s",
	}))
	if err == nil || !strings.Contains(err.Error(), "WATCHDOG_USEC") {
		t.Fatalf("error = %v, want one about WATCHDOG_USEC", err)
	}
}
