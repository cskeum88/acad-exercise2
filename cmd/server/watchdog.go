package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strconv"
	"time"

	"campusmobility/internal/adapter/clock"
)

// 프로세스 감시 (AD-A001: 앱이 꺼지거나 응답하지 않으면 1분 안에 다시 켠다).
// systemd restarts the server when it dies, and also when the server stops
// saying WATCHDOG=1. The server says so only while it really answers.

const (
	// selfCheckLimit is how long a listener may take to answer the server
	// itself. Both answers come from memory, in about a millisecond.
	selfCheckLimit = 3 * time.Second
	// notifyLimit bounds one message to systemd.
	notifyLimit = time.Second
	// selfCheckHeader carries the self-check's secret to the admin listener.
	selfCheckHeader = "X-Self-Check"
)

// systemd is what the service manager told this process in its environment.
// The zero value, on a developer PC, sends nothing.
type systemd struct {
	socket   string        // NOTIFY_SOCKET: a path, or @name for an abstract socket; "": not started by systemd
	watchdog time.Duration // WATCHDOG_USEC: systemd restarts the server after this long without WATCHDOG=1; 0: never
}

// readSystemd reads the environment that systemd sets (sd_notify(3),
// sd_watchdog_enabled(3)). A wrong value stops the start: the server would
// run without the protection the unit asks for.
func readSystemd(getenv func(string) string) (systemd, error) {
	s := systemd{socket: getenv("NOTIFY_SOCKET")}
	if s.socket == "" {
		return systemd{}, nil
	}
	if s.socket[0] != '/' && s.socket[0] != '@' {
		return systemd{}, fmt.Errorf("NOTIFY_SOCKET=%q: must be a path or an abstract socket (@name)", s.socket)
	}
	usec := getenv("WATCHDOG_USEC")
	if pid := getenv("WATCHDOG_PID"); usec == "" || (pid != "" && pid != strconv.Itoa(os.Getpid())) {
		return s, nil // no watchdog, or one meant for another process
	}
	n, err := strconv.ParseInt(usec, 10, 64)
	if err != nil || n <= 0 || n > int64(24*time.Hour/time.Microsecond) {
		return systemd{}, fmt.Errorf("WATCHDOG_USEC=%q: must be microseconds, up to a day", usec)
	}
	s.watchdog = time.Duration(n) * time.Microsecond
	return s, nil
}

// notify sends one state (READY=1, WATCHDOG=1, STOPPING=1) to systemd. The
// net package makes an abstract address of a name that starts with @ (Linux).
func (s systemd) notify(state string) error {
	if s.socket == "" {
		return nil
	}
	conn, err := net.DialUnix("unixgram", nil, &net.UnixAddr{Name: s.socket, Net: "unixgram"})
	if err != nil {
		return fmt.Errorf("tell systemd %s: %w", state, err)
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetWriteDeadline(clock.System{}.Now().Add(notifyLimit)); err != nil {
		return fmt.Errorf("tell systemd %s: %w", state, err)
	}
	if _, err := conn.Write([]byte(state)); err != nil {
		return fmt.Errorf("tell systemd %s: %w", state, err)
	}
	return nil
}

// watchdog tells systemd that the server is fine, as long as it is.
type watchdog struct {
	every  time.Duration
	checks []func(context.Context) error // all must pass; each error says what does not work
	signal func() error
	log    *slog.Logger

	silent bool // the last check failed and the log says why
}

// newWatchdog checks three times within systemd's limit, so one slow answer
// does not restart the server, and no check outlasts the time until the next
// one. hung is why a restart would help although the listeners answer
// (wiring.Health.Hung).
func newWatchdog(sd systemd, public, admin net.Addr, secret string, hung func(context.Context) string, log *slog.Logger) *watchdog {
	every := sd.watchdog / 3
	limit := min(selfCheckLimit, every)
	// The bike list is what every screen asks for all the time, and it comes
	// from memory: a database that is down does not make this check fail.
	publicReq := selfRequest{name: "public listener", url: "http://" + selfAddr(public) + "/api/v1/bikes", want: http.StatusOK, limit: limit}
	adminReq := selfRequest{name: "admin listener", url: "http://" + selfAddr(admin) + "/", secret: secret, want: http.StatusNoContent, limit: limit}
	return &watchdog{
		every: every,
		checks: []func(context.Context) error{
			publicReq.send,
			adminReq.send,
			func(ctx context.Context) error {
				ctx, cancel := context.WithTimeout(ctx, limit)
				defer cancel()
				if why := hung(ctx); why != "" {
					return errors.New(why)
				}
				return nil
			},
		},
		signal: func() error { return sd.notify("WATCHDOG=1") },
		log:    log,
	}
}

// run checks and signals until ctx ends.
func (w *watchdog) run(ctx context.Context) {
	t := time.NewTicker(w.every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			w.tick(ctx)
		}
	}
}

// tick checks once and sends the signal if everything answers. Otherwise it
// says why, once, and sends nothing: systemd restarts the server unless a
// later check passes in time.
func (w *watchdog) tick(ctx context.Context) {
	// All at once: a listener that hangs does not hold up the other checks.
	results := make(chan error, len(w.checks))
	for _, check := range w.checks {
		go func() { results <- check(ctx) }()
	}
	var errs []error
	for range w.checks {
		errs = append(errs, <-results)
	}
	err := errors.Join(errs...)
	if ctx.Err() != nil {
		return // the server is stopping: a check cut short says nothing
	}
	if err == nil {
		err = w.signal()
	}
	switch {
	case err != nil && !w.silent:
		w.log.Error("the server does not work: systemd restarts it unless this ends in time", "why", err)
	case err == nil && w.silent:
		w.log.Info("the server works again: it is not restarted")
	}
	w.silent = err != nil
}

// selfRequest is one request of the server to its own listener.
type selfRequest struct {
	name, url string
	secret    string // for answerSelfCheck; "": an ordinary request
	want      int
	limit     time.Duration
}

// selfClient makes a new connection for every request, so the check also
// needs the listener to accept, and it never goes through a proxy.
var selfClient = &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}

func (q selfRequest) send(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, q.limit)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, q.url, nil)
	if err != nil {
		return fmt.Errorf("%s: %w", q.name, err)
	}
	if q.secret != "" {
		req.Header.Set(selfCheckHeader, q.secret)
	}
	res, err := selfClient.Do(req)
	if err != nil {
		return fmt.Errorf("%s does not answer: %w", q.name, err)
	}
	defer func() { _ = res.Body.Close() }()
	if _, err := io.Copy(io.Discard, res.Body); err != nil {
		return fmt.Errorf("%s does not finish its answer: %w", q.name, err)
	}
	if res.StatusCode != q.want {
		return fmt.Errorf("%s answers %d, not %d", q.name, res.StatusCode, q.want)
	}
	return nil
}

// selfAddr is where the server reaches its own listener: over loopback when
// it listens on every address, otherwise where it listens (in production that
// is loopback too, behind the reverse proxy).
func selfAddr(a net.Addr) string {
	ap, err := netip.ParseAddrPort(a.String())
	if err != nil || !ap.Addr().IsUnspecified() {
		return a.String()
	}
	return netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, 0, 1}), ap.Port()).String()
}

// newSelfCheckSecret returns a secret that lives only in this process.
func newSelfCheckSecret() string { return rand.Text() }

// answerSelfCheck stands in front of the admin listener's handler and answers
// the server's own check with an empty 204. The allow list behind it may not
// hold this computer, and it writes an audit row for every refusal, so the
// check must not reach it.
//
// The allow list is as strict as before for everybody. Only a request with
// the secret ends here, and the secret is new at every start and known to
// this process alone. Even with it nothing is served: such a request never
// gets past this function. Any other request goes to the allow list.
func answerSelfCheck(secret string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := r.Header.Get(selfCheckHeader)
		if secret != "" && subtle.ConstantTimeCompare([]byte(got), []byte(secret)) == 1 {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}
