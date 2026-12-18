package main

// 서버 명령 (9-1단계): 서버를 켜는 같은 실행 파일로 관리자 계정을 만들고 고친다.
// 규칙은 운영 모듈(internal/domain/ops/accounts.go)에 있고, 여기서는 묻고 전하기만 한다.

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/term"

	"campusmobility/db"
	"campusmobility/internal/adapter/clock"
	"campusmobility/internal/domain/ops"
	"campusmobility/internal/shared/store"
)

const usage = `사용법: campusmobility [명령]

  (명령 없음)                 서버를 시작한다
  version                     이 실행 파일의 버전을 보인다
  admin list                  관리자 목록을 본다
  admin add <ID> <이름>       관리자를 추가한다. 이름에 띄어쓰기가 있으면 따옴표로 묶는다
  admin disable <ID>          로그인을 막고 열려 있는 접속을 끊는다
  admin enable <ID>           막은 관리자를 다시 쓰게 한다
  admin reset-password <ID>   비밀번호를 바꾸고 열려 있는 접속을 끊는다
  admin reset-otp <ID>        인증 앱 등록을 지운다. 다음 로그인 때 새로 등록한다

비밀번호는 명령에 적지 않는다. 실행하면 두 번 묻고, 입력이 터미널이 아니면 한 줄을 읽는다.
데이터베이스 주소는 서버와 같이 환경 변수 DATABASE_URL 에서 읽는다.
`

// adminArgs is how many arguments each admin command takes.
var adminArgs = map[string]int{"list": 0, "add": 2, "disable": 1, "enable": 1, "reset-password": 1, "reset-otp": 1}

// Exit codes.
const (
	exitOK     = 0
	exitFailed = 1 // refused or not done
	exitUsage  = 2 // not a command
)

// console is where a command asks and answers.
type console struct {
	in       io.Reader
	out, err io.Writer
	hidden   func(context.Context) (string, error) // reads a line from the terminal without showing it; nil: in is not a terminal
	osUser   string                                // the account of the operating system that runs the command, for the audit log
}

func systemConsole() console {
	c := console{in: os.Stdin, out: os.Stdout, err: os.Stderr, osUser: "모름"}
	if u, err := user.Current(); err == nil {
		c.osUser = u.Username
	}
	if by := os.Getenv("SUDO_USER"); by != "" {
		c.osUser += " (sudo: " + by + ")"
	}
	if fd := int(os.Stdin.Fd()); term.IsTerminal(fd) {
		c.hidden = func(ctx context.Context) (string, error) { return readHidden(ctx, fd) }
	}
	return c
}

// command runs the subcommand in args and returns the exit code. It never
// repeats an argument it does not know: somebody may have typed a password.
func command(ctx context.Context, args []string, getenv func(string) string, c console) int {
	if slices.Contains([]string{"help", "-h", "--help"}, args[0]) {
		fmt.Fprint(c.out, usage)
		return exitOK
	}
	if len(args) == 1 && args[0] == "version" {
		fmt.Fprintln(c.out, version)
		return exitOK
	}
	if args[0] != "admin" || len(args) < 2 {
		fmt.Fprint(c.err, "모르는 명령입니다.\n\n"+usage)
		return exitUsage
	}
	want, known := adminArgs[args[1]]
	if !known || len(args)-2 != want {
		fmt.Fprint(c.err, "명령을 잘못 적었습니다.\n\n"+usage)
		return exitUsage
	}
	if err := admin(ctx, args[1], args[2:], getenv("DATABASE_URL"), c); err != nil {
		if e, ok := ops.AsError(err); ok {
			fmt.Fprintln(c.err, e.Message)
		} else if t := (told{}); errors.As(err, &t) {
			fmt.Fprintln(c.err, t)
		} else {
			fmt.Fprintln(c.err, "처리하지 못했습니다:", err)
		}
		return exitFailed
	}
	return exitOK
}

// told is an error that is already a sentence for the operator.
type told struct{ error }

// admin runs one admin command. It needs only the database, not a complete
// server configuration.
func admin(ctx context.Context, sub string, args []string, dbURL string, c console) error {
	var id, name string
	if len(args) > 0 {
		id = args[0]
	}
	if sub == "add" {
		name = strings.TrimSpace(args[1])
		if err := ops.CheckNewAdmin(id, name); err != nil {
			return err
		}
	}
	pool, err := openDatabase(ctx, dbURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	svc := ops.New(pool, clock.System{}, ops.DefaultConfig())
	accounts, err := svc.Accounts(ctx)
	if err != nil {
		return err
	}
	if sub == "list" {
		list(c.out, accounts)
		return nil
	}

	// Told before a password is asked for; the change itself checks again.
	i := slices.IndexFunc(accounts, func(a ops.Account) bool { return a.ID == id })
	switch {
	case sub == "add" && i >= 0:
		return ops.ErrAdminExists
	case sub != "add" && i < 0:
		return ops.ErrAdminNotFound
	case sub != "add":
		name = accounts[i].Name
	}
	who := fmt.Sprintf("%s (%s)", id, name)

	switch sub {
	case "add":
		password, err := c.password(ctx)
		if err != nil {
			return err
		}
		if err := svc.AddAdmin(ctx, c.osUser, id, name, password); err != nil {
			return err
		}
		fmt.Fprintf(c.out, "추가했습니다: %s. 처음 로그인할 때 휴대폰 인증 앱을 등록합니다.\n", who)
	case "disable":
		if err := svc.DisableAdmin(ctx, c.osUser, id); err != nil {
			return err
		}
		fmt.Fprintf(c.out, "막았습니다: %s. 열려 있던 접속도 끊었습니다.\n", who)
	case "enable":
		if err := svc.EnableAdmin(ctx, c.osUser, id); err != nil {
			return err
		}
		fmt.Fprintf(c.out, "다시 쓸 수 있습니다: %s. 비밀번호와 인증 앱은 전과 같습니다.\n", who)
	case "reset-password":
		password, err := c.password(ctx)
		if err != nil {
			return err
		}
		if err := svc.ResetPassword(ctx, c.osUser, id, password); err != nil {
			return err
		}
		fmt.Fprintf(c.out, "비밀번호를 바꿨습니다: %s. 열려 있던 접속도 끊었습니다.\n", who)
	case "reset-otp":
		if err := svc.ResetAuthenticator(ctx, c.osUser, id); err != nil {
			return err
		}
		fmt.Fprintf(c.out, "인증 앱 등록을 지웠습니다: %s. 다음 로그인 때 새로 등록합니다.\n", who)
	}
	if i >= 0 && accounts[i].Disabled && sub != "enable" {
		fmt.Fprintf(c.out, "이 관리자는 아직 막혀 있습니다. 다시 쓰게 하려면: admin enable %s\n", id)
	}
	return nil
}

func list(w io.Writer, accounts []ops.Account) {
	if len(accounts) == 0 {
		fmt.Fprintln(w, "관리자가 없습니다. admin add <ID> <이름> 으로 추가하세요.")
	}
	for _, a := range accounts {
		state, app := "사용 중", "인증 앱 등록됨"
		if a.Disabled {
			state = "막힘"
		}
		if !a.OTPRegistered {
			app = "인증 앱 등록 안 함"
		}
		line := fmt.Sprintf("%-20s %s · %s · %s", a.ID, a.Name, state, app)
		if a.LockedUntil != nil {
			line += " · 로그인 실패로 " + a.LockedUntil.In(time.FixedZone("KST", 9*3600)).Format("15:04") + "까지 잠김"
		}
		fmt.Fprintln(w, line)
	}
}

// connectWithin is how long a command waits for the database.
const connectWithin = 10 * time.Second

// openDatabase connects to the database the server has prepared. It changes
// nothing there: migrating is the server's work.
func openDatabase(ctx context.Context, url string) (*pgxpool.Pool, error) {
	hint := ""
	if url == "" {
		hint = " DATABASE_URL 이 없어 개발용 주소를 썼습니다."
	}
	pool, err := pgxpool.New(ctx, cmp.Or(url, devDatabaseURL))
	if err != nil {
		return nil, told{errors.New("DATABASE_URL 을 읽을 수 없습니다. 주소를 확인하세요")} // without the cause: the address holds a password
	}
	waiting, cancel := context.WithTimeout(ctx, connectWithin)
	defer cancel()
	if err := pool.Ping(waiting); err != nil {
		pool.Close()
		return nil, told{fmt.Errorf("데이터베이스에 연결할 수 없습니다.%s 데이터베이스가 켜져 있는지, DATABASE_URL 이 맞는지 확인하세요 (%w)", hint, err)}
	}
	missing, err := store.Unapplied(ctx, pool, db.Migrations)
	if err != nil {
		pool.Close()
		return nil, err
	}
	if len(missing) > 0 {
		pool.Close()
		return nil, told{fmt.Errorf("데이터베이스가 아직 준비되지 않았습니다 (구조 변경 %d개가 남음). 이 버전의 서버를 한 번 시작한 뒤 다시 하세요", len(missing))}
	}
	return pool, nil
}

var errCancelled = told{errors.New("취소했습니다. 바뀐 것은 없습니다")}

// password asks for a new password: twice on a terminal, otherwise one line.
func (c console) password(ctx context.Context) (string, error) {
	if c.hidden == nil {
		return c.line(ctx)
	}
	var typed [2]string
	for i, ask := range []string{"새 비밀번호: ", "한 번 더: "} {
		fmt.Fprint(c.err, ask)
		p, err := c.hidden(ctx)
		fmt.Fprintln(c.err)
		if err != nil {
			return "", err
		}
		typed[i] = p
	}
	if typed[0] != typed[1] {
		return "", told{errors.New("두 비밀번호가 서로 다릅니다. 바뀐 것은 없습니다")}
	}
	return typed[0], nil
}

// line reads the password from a pipe or a file: the first line only.
func (c console) line(ctx context.Context) (string, error) {
	return interruptible(ctx, func() (string, error) {
		s, err := bufio.NewReader(io.LimitReader(c.in, 4096)).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return "", told{fmt.Errorf("비밀번호를 읽을 수 없습니다: %w", err)}
		}
		if s = strings.TrimSuffix(strings.TrimSuffix(s, "\n"), "\r"); s == "" {
			return "", told{errors.New("비밀번호가 비어 있습니다. 바뀐 것은 없습니다")}
		}
		return s, nil
	})
}

// readHidden reads a line from the terminal with the echo off. An interrupt
// (Ctrl-C) puts the terminal back as it was.
func readHidden(ctx context.Context, fd int) (string, error) {
	shown, err := term.GetState(fd)
	if err != nil {
		return "", told{fmt.Errorf("터미널을 읽을 수 없습니다: %w", err)}
	}
	p, err := interruptible(ctx, func() (string, error) {
		b, err := term.ReadPassword(fd)
		if err != nil {
			return "", told{fmt.Errorf("비밀번호를 읽을 수 없습니다: %w", err)}
		}
		return string(b), nil
	})
	if errors.Is(err, errCancelled) {
		_ = term.Restore(fd, shown)
	}
	return p, err
}

// interruptible returns errCancelled when ctx ends while read still waits.
func interruptible(ctx context.Context, read func() (string, error)) (string, error) {
	type answer struct {
		s   string
		err error
	}
	got := make(chan answer, 1)
	go func() {
		s, err := read()
		got <- answer{s, err}
	}()
	select {
	case a := <-got:
		return a.s, a.err
	case <-ctx.Done():
		return "", errCancelled
	}
}
