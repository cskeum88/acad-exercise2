package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"campusmobility/db"
	"campusmobility/internal/adapter/clock"
	"campusmobility/internal/domain/ops"
	"campusmobility/internal/shared/audit"
	"campusmobility/internal/shared/store"
)

const (
	adminPW    = "correct-horse-1"
	adminNewPW = "battery-staple-2"
)

// cli runs commands against one database, as an operator on the server.
type cli struct {
	t    *testing.T
	url  string
	pool *pgxpool.Pool
}

// newCLI returns the command line of a server that has been started once.
func newCLI(t *testing.T) *cli {
	t.Helper()
	url := testSchemaURL(t)
	pool, err := pgxpool.New(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := store.Migrate(context.Background(), pool, db.Migrations, time.Now()); err != nil {
		t.Fatal(err)
	}
	return &cli{t: t, url: url, pool: pool}
}

type answer struct {
	code     int
	out, err string
}

// run runs a command with stdin that is not a terminal. Only the database
// address is set: a server whose real adapters are missing is no obstacle.
func (c *cli) run(stdin string, args ...string) answer {
	c.t.Helper()
	return runCommand(c.url, console{in: strings.NewReader(stdin)}, args...)
}

func runCommand(url string, with console, args ...string) answer {
	var out, errOut bytes.Buffer
	with.out, with.err, with.osUser = &out, &errOut, "ubuntu"
	env := envOf(map[string]string{"DATABASE_URL": url, "APP_ENV": "production"})
	code := command(context.Background(), args, env, with)
	return answer{code, out.String(), errOut.String()}
}

// login checks a password the way the login page does.
func (c *cli) login(id, password string) error {
	_, err := ops.New(c.pool, clock.System{}, ops.DefaultConfig()).Login(context.Background(), id, password, "")
	return err
}

func (c *cli) exec(sql string, args ...any) {
	c.t.Helper()
	if _, err := c.pool.Exec(context.Background(), sql, args...); err != nil {
		c.t.Fatalf("%s: %v", sql, err)
	}
}

func (c *cli) actions() string {
	c.t.Helper()
	rows, err := audit.New(c.pool, clock.System{}).Between(context.Background(), time.Unix(0, 0), time.Now().Add(time.Hour), 100)
	if err != nil {
		c.t.Fatal(err)
	}
	var out []string
	for _, r := range rows {
		if r.Actor != audit.ActorCommandLine || !strings.HasSuffix(r.Detail, "ubuntu") || strings.Contains(r.Detail, adminPW) || strings.Contains(r.Detail, adminNewPW) {
			c.t.Errorf("audit row %+v", r)
		}
		out = append(out, r.Action+" "+r.Target)
	}
	return strings.Join(out, ", ")
}

func (a answer) want(t *testing.T, code int, out, err string) {
	t.Helper()
	if a.code != code || !strings.Contains(a.out, out) || !strings.Contains(a.err, err) {
		t.Errorf("exit %d, out %q, err %q; want exit %d, out with %q, err with %q", a.code, a.out, a.err, code, out, err)
	}
	if strings.Contains(a.out+a.err, adminPW) || strings.Contains(a.out+a.err, adminNewPW) {
		t.Errorf("the password is shown: %q %q", a.out, a.err)
	}
}

// An administrator's life through every command.
func TestAdminCommands(t *testing.T) {
	c := newCLI(t)
	c.run("", "admin", "list").want(t, 0, "관리자가 없습니다", "")
	c.run(adminPW+"\n", "admin", "add", "kim", "김 운영").want(t, 0, "추가했습니다: kim (김 운영)", "")
	c.run("", "admin", "list").want(t, 0, "김 운영 · 사용 중 · 인증 앱 등록 안 함\n", "")
	if err := c.login("kim", adminPW); err != nil {
		t.Errorf("the new administrator: %v", err)
	}

	c.run("", "admin", "disable", "kim").want(t, 0, "막았습니다: kim (김 운영)", "")
	c.run("", "admin", "list").want(t, 0, "김 운영 · 막힘", "")
	c.run("", "admin", "disable", "kim").want(t, 1, "", "이미 막혀 있는")
	if err := c.login("kim", adminPW); !errors.Is(err, ops.ErrLoginFailed) {
		t.Errorf("login while stopped: %v", err)
	}
	// Windows line ends and more lines after the first do not become part of it.
	c.run(adminNewPW+"\r\nsecond line\n", "admin", "reset-password", "kim").want(t, 0, "아직 막혀 있습니다", "")
	c.run("", "admin", "enable", "kim").want(t, 0, "다시 쓸 수 있습니다: kim", "")
	if err := c.login("kim", adminNewPW); err != nil {
		t.Errorf("the new password: %v", err)
	}

	c.exec(`UPDATE admins SET totp_secret = 'x', locked_until = '2199-01-01 06:30+00'`)
	c.run("", "admin", "list").want(t, 0, "인증 앱 등록됨 · 로그인 실패로 15:30까지 잠김", "")
	c.run("", "admin", "reset-otp", "kim").want(t, 0, "인증 앱 등록을 지웠습니다: kim", "")
	c.run("", "admin", "list").want(t, 0, "사용 중 · 인증 앱 등록 안 함\n", "")

	const want = "admin.account_added admin:kim, admin.account_disabled admin:kim, admin.password_reset admin:kim, " +
		"admin.account_enabled admin:kim, admin.otp_reset admin:kim"
	if got := c.actions(); got != want {
		t.Errorf("audit log:\ngot  %s\nwant %s", got, want)
	}
}

func TestAdminCommandRefusals(t *testing.T) {
	c := newCLI(t)
	c.run(adminPW, "admin", "add", "kim", "김운영").want(t, 0, "추가했습니다", "") // no line end
	for _, tt := range []struct {
		stdin string
		args  []string
		err   string
	}{
		{adminPW, []string{"add", "kim", "다른 사람"}, "이미 있습니다"},
		{adminPW, []string{"add", "Lee", "이운영"}, "영어 소문자"},
		{adminPW, []string{"add", "system", "이운영"}, "감사 기록"},
		{adminPW, []string{"add", "lee", " "}, "이름을"},
		{"1234567\n", []string{"add", "lee", "이운영"}, "8~72바이트"},
		{"", []string{"add", "lee", "이운영"}, "비어 있습니다"},
		{"\n" + adminPW, []string{"add", "lee", "이운영"}, "비어 있습니다"},
		{"", []string{"reset-password", "kim"}, "비어 있습니다"},
		{"", []string{"enable", "kim"}, "막혀 있지 않은"},
		{"", []string{"disable", "lee"}, "그런 ID의 관리자가 없습니다"},
		{"", []string{"enable", "lee"}, "그런 ID의 관리자가 없습니다"},
		{adminPW, []string{"reset-password", "lee"}, "그런 ID의 관리자가 없습니다"},
		{"", []string{"reset-otp", "lee"}, "그런 ID의 관리자가 없습니다"},
	} {
		got := c.run(tt.stdin, append([]string{"admin"}, tt.args...)...)
		got.want(t, 1, "", tt.err)
		if got.out != "" {
			t.Errorf("%q answered %q", tt.args, got.out)
		}
	}
	if got := c.actions(); got != "admin.account_added admin:kim" {
		t.Errorf("audit log %s: what was refused changed nothing", got)
	}
	if err := c.login("kim", adminPW); err != nil {
		t.Errorf("kim's password changed: %v", err)
	}
}

// Anything else is usage and a failure, and never repeats what was typed.
func TestUnknownCommands(t *testing.T) {
	for _, args := range [][]string{
		{"serve"}, {"--version"}, {"version", "now"}, {""}, {"admin"}, {"admin", "remove", "kim"}, {"admin", "list", "kim"},
		{"admin", "add", "kim"}, {"admin", "add", "kim", "김운영", adminPW}, {"admin", "reset-password", "kim", adminPW},
		{"admin", "disable"}, {"admin", "disable", "kim", "lee"}, {"admins", "list"}, {adminPW},
	} {
		// Nothing listens at this address: usage must come before the database.
		got := runCommand("postgres://x@127.0.0.1:1/x", console{in: strings.NewReader("")}, args...)
		got.want(t, 2, "", "사용법")
	}
	for _, arg := range []string{"help", "-h", "--help"} {
		runCommand("", console{}, arg).want(t, 0, "admin reset-otp <ID>", "")
	}
}

// The release build writes its version into the binary (make release);
// the install script reads it to name the release.
func TestVersionCommand(t *testing.T) {
	defer func(v string) { version = v }(version)
	version = "20261218-1000"
	// Nothing listens at this address: the version needs no database.
	runCommand("postgres://x@127.0.0.1:1/x", console{}, "version").want(t, 0, "20261218-1000\n", "")
}

func TestAdminCommandsWithoutAReadyDatabase(t *testing.T) {
	const dbPassword = "do-not-show-me"
	for name, tt := range map[string]struct{ url, want string }{
		"unreachable":    {"postgres://campus:" + dbPassword + "@127.0.0.1:1/campus?sslmode=disable", "데이터베이스에 연결할 수 없습니다"},
		"not an address": {"postgres://campus:" + dbPassword + "@127.0.0.1:port/campus", "DATABASE_URL 을 읽을 수 없습니다"},
		"not migrated":   {testSchemaURL(t), "아직 준비되지 않았습니다"},
	} {
		for _, args := range [][]string{{"admin", "list"}, {"admin", "add", "kim", "김운영"}} {
			got := runCommand(tt.url, console{in: strings.NewReader(adminPW)}, args...)
			got.want(t, 1, "", tt.want)
			if strings.Contains(got.err, dbPassword) {
				t.Errorf("%s: the database password is shown: %q", name, got.err)
			}
		}
	}

	// One change behind, as after installing a new version without starting it.
	c := newCLI(t)
	c.exec(`DELETE FROM schema_migrations WHERE version = (SELECT max(version) FROM schema_migrations)`)
	c.run(adminPW, "admin", "add", "kim", "김운영").want(t, 1, "", "1개가 남음")
}

// On a terminal the password is asked for twice.
func TestPasswordOnATerminal(t *testing.T) {
	c := newCLI(t)
	var asked int
	terminal := func(typed ...string) console {
		asked = 0
		return console{in: strings.NewReader("not from here\n"), hidden: func(context.Context) (string, error) {
			asked++
			if asked > len(typed) {
				return "", errCancelled
			}
			return typed[asked-1], nil
		}}
	}
	runCommand(c.url, terminal(adminPW, adminNewPW), "admin", "add", "kim", "김운영").want(t, 1, "", "서로 다릅니다")
	runCommand(c.url, terminal(adminPW), "admin", "add", "kim", "김운영").want(t, 1, "", "취소했습니다")
	if got := c.actions(); got != "" {
		t.Fatalf("audit log %s, want nothing done", got)
	}
	runCommand(c.url, terminal(adminPW, adminPW), "admin", "add", "kim", "김운영").want(t, 0, "추가했습니다", "한 번 더: ")
	if err := c.login("kim", adminPW); err != nil {
		t.Errorf("login: %v", err)
	}
	// What is refused anyway is refused before asking.
	runCommand(c.url, terminal(adminPW, adminPW), "admin", "add", "kim", "김운영").want(t, 1, "", "이미 있습니다")
	if asked != 0 {
		t.Errorf("asked for a password %d times", asked)
	}
}

// Ctrl-C while the command waits for the password changes nothing.
func TestInterruptWhileWaitingForThePassword(t *testing.T) {
	c := newCLI(t)
	in, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	defer w.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	waiting := make(chan struct{})
	go func() { <-waiting; cancel() }()
	var out, errOut bytes.Buffer
	code := command(ctx, []string{"admin", "add", "kim", "김운영"}, envOf(map[string]string{"DATABASE_URL": c.url}),
		console{in: readerFunc(func(p []byte) (int, error) { close(waiting); return in.Read(p) }), out: &out, err: &errOut})
	answer{code, out.String(), errOut.String()}.want(t, 1, "", "취소했습니다")
	if got := c.actions(); got != "" {
		t.Errorf("audit log %s, want nothing done", got)
	}
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

// The address the server itself would use is taken when DATABASE_URL is not
// set, and a failure says so: an operator easily forgets the settings file.
func TestForgottenDatabaseURLIsNamed(t *testing.T) {
	_, err := openDatabase(cancelled(), "")
	if err == nil || !strings.Contains(err.Error(), "DATABASE_URL 이 없어") {
		t.Errorf("without DATABASE_URL: %v", err)
	}
	_, err = openDatabase(cancelled(), "postgres://x@127.0.0.1:1/x")
	if err == nil || strings.Contains(err.Error(), "DATABASE_URL 이 없어") {
		t.Errorf("with DATABASE_URL: %v", err)
	}
}

func cancelled() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

// The usage lists every command there is.
func TestUsageListsEveryCommand(t *testing.T) {
	for sub := range adminArgs {
		if !strings.Contains(usage, "admin "+sub+" ") {
			t.Errorf("usage does not name %q", sub)
		}
	}
}
