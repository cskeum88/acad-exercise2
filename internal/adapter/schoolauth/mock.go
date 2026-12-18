// Package schoolauth holds the school-authentication adapters.
package schoolauth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"campusmobility/internal/port"
)

// LoginPath is where the mock school login page is served (mock mode only).
const LoginPath = "/dev/schoolauth/login"

// Attempts is the login-attempt limit (로그인 시도 제한) as a school login
// adapter sees it. The rule and its records belong to the account module;
// wiring hands it to every adapter that has LimitAttempts, through the public
// listener, which writes the refusals to the audit log. An adapter that sees
// the entered 학번·교번 — this mock's page today, a real adapter that learns
// of failed logins in step 10 — asks LockedUntil before checking the password
// and reports each failure with Failed. It need not report a success: the
// account module clears the failures when the school's identity logs in.
type Attempts interface {
	// LockedUntil returns when loginID opens again if it is locked now, or
	// the zero time. A locked ID is refused without checking the password.
	LockedUntil(ctx context.Context, loginID string) (time.Time, error)
	// Failed reports a wrong password or an unknown ID. A non-zero time means
	// the ID is locked until then (this failure locked it, or it already was).
	Failed(ctx context.Context, loginID string) (time.Time, error)
}

// koreaTime shows the time a locked ID opens again (no daylight saving in Korea).
var koreaTime = time.FixedZone("KST", 9*60*60)

// Mock imitates the school login: a page with 학번 and 비밀번호, which hands
// the browser back with a one-time code. It runs only with mock adapters;
// the production server refuses mock adapters (step 1).
type Mock struct {
	users    map[string]port.Identity
	order    []string
	password string
	clock    port.Clock
	codeTTL  time.Duration

	mu       sync.Mutex
	codes    map[string]issued
	attempts Attempts     // nil: no login-attempt limit (set by LimitAttempts)
	log      *slog.Logger // for errors of the attempts check
}

type issued struct {
	userID  string
	expires time.Time
}

var _ port.Auth = (*Mock)(nil)

// DemoUsers are the demo accounts. All share the demo password.
func DemoUsers() []port.Identity {
	return []port.Identity{
		{UserID: "20260001", Name: "학생 A", Role: "student"},
		{UserID: "20260002", Name: "학생 B", Role: "student"},
		{UserID: "20260003", Name: "학생 C", Role: "student"},
		{UserID: "20260004", Name: "학생 D", Role: "student"},
		{UserID: "S2026001", Name: "교직원 E", Role: "staff"},
		// 로그인 시도 제한을 보여 주는 계정. 화면 시험(login-limit.spec.ts)이 일부러 잠근다
		{UserID: "20260005", Name: "학생 F", Role: "student"},
		// 약관·개인정보에 아직 동의하지 않은 사람을 보여 주는 계정 (화면 시험 consent.spec.ts 가 처음으로 로그인한다)
		{UserID: "20260006", Name: "학생 G", Role: "student"},
	}
}

// NewMock creates the mock school login. password is the shared demo password.
func NewMock(users []port.Identity, password string, clock port.Clock) *Mock {
	m := &Mock{users: map[string]port.Identity{}, password: password, clock: clock, codeTTL: 5 * time.Minute, codes: map[string]issued{}}
	for _, u := range users {
		m.users[u.UserID] = u
		m.order = append(m.order, u.UserID)
	}
	return m
}

// LimitAttempts makes the page apply the login-attempt limit. log records
// errors of the check, which refuse the login.
func (m *Mock) LimitAttempts(a Attempts, log *slog.Logger) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.attempts, m.log = a, log
}

// LoginURL points the browser at the mock school login page.
func (m *Mock) LoginURL(state, redirectURI string) string {
	return LoginPath + "?" + url.Values{"state": {state}, "redirect_uri": {redirectURI}}.Encode()
}

// Authenticate accepts a one-time code issued by the login page, once.
func (m *Mock) Authenticate(_ context.Context, code string) (port.Identity, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.codes[code]
	delete(m.codes, code)
	if !ok || m.clock.Now().After(c.expires) {
		return port.Identity{}, port.ErrAuthFailed
	}
	return m.users[c.userID], nil
}

// LoginPage serves GET (the form) and POST (check 학번 and 비밀번호) on LoginPath.
func (m *Mock) LoginPage() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		state, redirect := r.FormValue("state"), r.FormValue("redirect_uri")
		// Only same-site paths: never an open redirect.
		if !strings.HasPrefix(redirect, "/") || strings.HasPrefix(redirect, "//") {
			http.Error(w, "redirect_uri must be a path on this site", http.StatusBadRequest)
			return
		}
		view := loginView{State: state, Redirect: redirect, Users: m.list()}
		status := http.StatusOK
		if r.Method == http.MethodPost {
			id := strings.TrimSpace(r.FormValue("user_id"))
			view.UserID = id
			status = m.check(r, id, r.FormValue("password"), &view)
			if status == http.StatusFound {
				code := m.issue(id)
				http.Redirect(w, r, redirect+"?"+url.Values{"code": {code}, "state": {state}}.Encode(), http.StatusFound)
				return
			}
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if !view.OpensAt.IsZero() {
			// Whole seconds, rounded up, until the ID opens again.
			w.Header().Set("Retry-After", strconv.Itoa(int((view.OpensAt.Sub(m.clock.Now())+time.Second-1)/time.Second)))
		}
		w.WriteHeader(status)
		_ = loginTmpl.Execute(w, view)
	})
}

// check decides one submitted login: 302 (issue a code), 401 (wrong 학번 or
// password), 429 (locked by the login-attempt limit; the password is not
// checked) or 500 (the limit could not be checked). It fills view's message.
func (m *Mock) check(r *http.Request, id, password string, view *loginView) int {
	m.mu.Lock()
	attempts, log := m.attempts, m.log
	m.mu.Unlock()
	fail := func(err error) int {
		log.Error("mock school login: login-attempt limit", "err", err)
		view.Broken = true
		return http.StatusInternalServerError
	}
	if attempts != nil {
		until, err := attempts.LockedUntil(r.Context(), id)
		if err != nil {
			return fail(err)
		}
		if !until.IsZero() {
			view.OpensAt = until
			return http.StatusTooManyRequests
		}
	}
	_, known := m.users[id]
	pwOK := subtle.ConstantTimeCompare([]byte(password), []byte(m.password)) == 1
	if known && pwOK {
		return http.StatusFound
	}
	if attempts != nil {
		until, err := attempts.Failed(r.Context(), id)
		if err != nil {
			return fail(err)
		}
		if !until.IsZero() {
			view.OpensAt = until
			return http.StatusTooManyRequests
		}
	}
	view.Failed = true
	return http.StatusUnauthorized
}

func (m *Mock) issue(userID string) string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	code := hex.EncodeToString(b)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.codes[code] = issued{userID: userID, expires: m.clock.Now().Add(m.codeTTL)}
	return code
}

func (m *Mock) list() []port.Identity {
	out := make([]port.Identity, 0, len(m.order))
	for _, id := range m.order {
		out = append(out, m.users[id])
	}
	return out
}

type loginView struct {
	State, Redirect, UserID string
	Failed                  bool      // wrong 학번 or password
	Broken                  bool      // the check failed on our side
	OpensAt                 time.Time // locked by the login-attempt limit until then
	Users                   []port.Identity
}

// OpensAtText is the time the ID opens again in Korean time, rounded up to
// the minute so that the shown minute is never too early ("09:16").
func (v loginView) OpensAtText() string {
	t := v.OpensAt.In(koreaTime)
	if r := t.Truncate(time.Minute); r.Before(t) {
		t = r.Add(time.Minute)
	}
	return t.Format("15:04")
}

var loginTmpl = template.Must(template.New("login").Parse(`<!doctype html>
<html lang="ko"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>모의 학교 로그인</title>
<style>
body{margin:0;background:#F4F6F3;color:#17211C;font-family:system-ui,-apple-system,"Apple SD Gothic Neo","Noto Sans KR",sans-serif}
main{max-width:390px;margin:0 auto;padding:40px 24px;display:flex;flex-direction:column;gap:18px}
.mock{margin:0;font-size:12px;font-weight:700;color:#9A4A08}
h1{margin:0;font-size:22px}
label{display:flex;flex-direction:column;gap:6px;font-size:14px;color:#4F5B53}
input{height:48px;padding:0 14px;border:1px solid #CAD3CC;border-radius:10px;font-size:16px;background:#fff;color:#17211C}
button{height:52px;border:none;border-radius:12px;background:#17784A;color:#fff;font-size:16px;font-weight:700;cursor:pointer}
.err{margin:0;padding:10px 12px;border-radius:8px;background:#FBEAE6;color:#8A1C12;font-size:14px}
table{border-collapse:collapse;font-size:14px}td,th{padding:6px 8px;border-bottom:1px solid #DDE3DE;text-align:left}th{color:#4F5B53;font-weight:500}
</style></head><body><main>
<p class="mock">모의 학교 로그인 — 실제 학교 화면이 아닙니다</p>
<h1>학교 계정으로 로그인</h1>
{{if .Failed}}<p class="err" role="alert">학번이나 비밀번호가 맞지 않아요.</p>{{end}}
{{if not .OpensAt.IsZero}}<p class="err" role="alert">로그인에 여러 번 실패해 이 학번·교번은 잠시 잠겼어요. {{.OpensAtText}}부터 다시 로그인할 수 있어요.</p>{{end}}
{{if .Broken}}<p class="err" role="alert">지금 로그인할 수 없어요. 잠시 후 다시 시도해 주세요.</p>{{end}}
<form method="post" action="` + LoginPath + `" style="display:flex;flex-direction:column;gap:14px">
<input type="hidden" name="state" value="{{.State}}"><input type="hidden" name="redirect_uri" value="{{.Redirect}}">
<label>학번·교번<input name="user_id" value="{{.UserID}}" autocomplete="username" required autofocus></label>
<label>비밀번호<input name="password" type="password" autocomplete="current-password" required></label>
<button type="submit">로그인</button>
</form>
<table><caption style="text-align:left;font-size:13px;color:#4F5B53;padding-bottom:6px">데모 계정 (비밀번호는 안내받은 임시 비밀번호)</caption>
<tr><th>학번·교번</th><th>이름</th></tr>
{{range .Users}}<tr><td>{{.UserID}}</td><td>{{.Name}}</td></tr>{{end}}
</table>
</main></body></html>`))
