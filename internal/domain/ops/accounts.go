package ops

// 관리자 계정 관리 (9-1단계): 서버에서 치는 명령 `admin ...` 이 부른다. 관리자 화면에는 이 기능이 없다.
//
// Every change locks the account's row first and writes its audit row in the
// same transaction: without the record there is no change.

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/bcrypt"

	"campusmobility/internal/shared/audit"
	"campusmobility/internal/shared/store"
	"campusmobility/internal/shared/totp"
)

// The length of an administrator's password, in bytes. bcrypt reads no more than 72.
const (
	MinPasswordBytes = 8
	MaxPasswordBytes = 72
)

// maxAdminNameRunes is the longest administrator name.
const maxAdminNameRunes = 50

// Refusals of the account commands.
var (
	ErrAdminID       = &Error{"ADMIN_ID_INVALID", "관리자 ID는 영어 소문자로 시작하고 소문자, 숫자, 점(.), 밑줄(_), 붙임표(-)만 써서 2~32자로 적어 주세요"}
	ErrAdminIDTaken  = &Error{"ADMIN_ID_RESERVED", "감사 기록이 다른 뜻으로 쓰는 이름입니다. 다른 관리자 ID를 적어 주세요"}
	ErrAdminName     = &Error{"ADMIN_NAME_INVALID", "이름을 1~50자로 적어 주세요"}
	ErrAdminPassword = &Error{"ADMIN_PASSWORD_INVALID", "비밀번호는 8~72바이트여야 합니다 (한글은 한 글자가 3바이트)"}
	ErrAdminExists   = &Error{"ADMIN_EXISTS", "같은 ID의 관리자가 이미 있습니다"}
	ErrAdminNotFound = &Error{"ADMIN_NOT_FOUND", "그런 ID의 관리자가 없습니다"}
	ErrAdminDisabled = &Error{"ADMIN_ALREADY_DISABLED", "이미 막혀 있는 관리자입니다"}
	ErrAdminEnabled  = &Error{"ADMIN_NOT_DISABLED", "막혀 있지 않은 관리자입니다"}
)

var adminIDShape = regexp.MustCompile(`^[a-z][a-z0-9._-]{1,31}$`)

// notAdmins are the audit log's actors that are not a person. An
// administrator with such an ID could not be told from them.
var notAdmins = map[string]bool{
	audit.ActorAnonymous: true, audit.ActorSystem: true, audit.ActorVendor: true, audit.ActorPG: true, audit.ActorCommandLine: true,
}

// CheckNewAdmin checks the ID and the name of an administrator to add.
func CheckNewAdmin(id, name string) error {
	if !adminIDShape.MatchString(id) {
		return ErrAdminID
	}
	if notAdmins[id] {
		return ErrAdminIDTaken
	}
	if n := utf8.RuneCountInString(name); n < 1 || n > maxAdminNameRunes || !utf8.ValidString(name) ||
		strings.TrimSpace(name) != name || strings.ContainsFunc(name, unicode.IsControl) {
		return ErrAdminName
	}
	return nil
}

// CreateAdmin adds an administrator, one per person (AD-S001). The password
// is stored one-way (bcrypt). The authenticator app is registered at the
// first login. AddAdmin is the same with an audit row.
func (s *Service) CreateAdmin(ctx context.Context, id, name, password string) error {
	return s.insertAdmin(ctx, s.q, id, name, password)
}

func (s *Service) insertAdmin(ctx context.Context, q *store.Queries, id, name, password string) error {
	if err := CheckNewAdmin(id, name); err != nil {
		return err
	}
	hash, err := s.hash(password)
	if err != nil {
		return err
	}
	err = q.InsertAdmin(ctx, store.InsertAdminParams{ID: id, Name: name, PasswordHash: hash, CreatedAt: s.clock.Now()})
	if _, taken := store.UniqueViolation(err); taken {
		return ErrAdminExists
	}
	if err != nil {
		return fmt.Errorf("insert admin: %w", err)
	}
	return nil
}

func (s *Service) hash(password string) (string, error) {
	if len(password) < MinPasswordBytes || len(password) > MaxPasswordBytes {
		return "", ErrAdminPassword
	}
	h, err := bcrypt.GenerateFromPassword([]byte(password), s.cfg.BcryptCost)
	if err != nil {
		return "", fmt.Errorf("hash password: %w", err)
	}
	return string(h), nil
}

// SeedFirstAdmin creates the administrator only when there is none at all.
// It reports whether it created one.
func (s *Service) SeedFirstAdmin(ctx context.Context, id, name, password string) (bool, error) {
	n, err := s.q.CountAdmins(ctx)
	if err != nil {
		return false, fmt.Errorf("count admins: %w", err)
	}
	if n > 0 {
		return false, nil
	}
	return true, s.CreateAdmin(ctx, id, name, password)
}

// Account is an administrator as the command line lists it.
type Account struct {
	ID            string
	Name          string
	Disabled      bool
	OTPRegistered bool
	LockedUntil   *time.Time // set while too many failed logins lock the account
}

// Accounts returns every administrator by ID.
func (s *Service) Accounts(ctx context.Context) ([]Account, error) {
	rows, err := s.q.ListAdmins(ctx)
	if err != nil {
		return nil, fmt.Errorf("list admins: %w", err)
	}
	now := s.clock.Now()
	out := make([]Account, 0, len(rows))
	for _, r := range rows {
		a := Account{ID: r.ID, Name: r.Name, Disabled: r.DisabledAt != nil, OTPRegistered: r.OtpRegistered}
		if r.LockedUntil != nil && now.Before(*r.LockedUntil) {
			a.LockedUntil = r.LockedUntil
		}
		out = append(out, a)
	}
	return out, nil
}

// AddAdmin adds an administrator from the server's command line. osUser is
// the account of the server's operating system the command ran as.
func (s *Service) AddAdmin(ctx context.Context, osUser, id, name, password string) error {
	return store.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		if err := s.insertAdmin(ctx, s.q.WithTx(tx), id, name, password); err != nil {
			return err
		}
		return s.recordAccount(ctx, tx, osUser, audit.ActionAdminAccountAdded, id)
	})
}

// DisableAdmin stops an administrator from logging in and ends what is open.
// The account stays, because the audit log names it.
func (s *Service) DisableAdmin(ctx context.Context, osUser, id string) error {
	return s.changeAccount(ctx, osUser, id, audit.ActionAdminAccountDisabled, func(q *store.Queries, a store.Admin) error {
		if a.DisabledAt != nil {
			return ErrAdminDisabled
		}
		if err := q.DisableAdmin(ctx, store.DisableAdminParams{ID: id, Now: ptr(s.clock.Now())}); err != nil {
			return fmt.Errorf("disable admin: %w", err)
		}
		return endAll(ctx, q, id)
	})
}

// EnableAdmin lets a stopped administrator log in again, with the password
// and the authenticator app as they were.
func (s *Service) EnableAdmin(ctx context.Context, osUser, id string) error {
	return s.changeAccount(ctx, osUser, id, audit.ActionAdminAccountEnabled, func(q *store.Queries, a store.Admin) error {
		if a.DisabledAt == nil {
			return ErrAdminEnabled
		}
		if err := q.EnableAdmin(ctx, id); err != nil {
			return fmt.Errorf("enable admin: %w", err)
		}
		return nil
	})
}

// ResetPassword sets a new password, ends what is open and lifts the lock of
// failed logins. A stopped account stays stopped.
func (s *Service) ResetPassword(ctx context.Context, osUser, id, password string) error {
	hash, err := s.hash(password)
	if err != nil {
		return err
	}
	return s.changeAccount(ctx, osUser, id, audit.ActionAdminPasswordReset, func(q *store.Queries, _ store.Admin) error {
		if err := q.SetAdminPassword(ctx, store.SetAdminPasswordParams{ID: id, PasswordHash: hash}); err != nil {
			return fmt.Errorf("set admin password: %w", err)
		}
		return endAll(ctx, q, id)
	})
}

// ResetAuthenticator forgets the registered authenticator app, ends what is
// open and lifts the lock of failed logins. The next login with the password
// registers an app again. A stopped account stays stopped.
func (s *Service) ResetAuthenticator(ctx context.Context, osUser, id string) error {
	return s.changeAccount(ctx, osUser, id, audit.ActionAdminOTPReset, func(q *store.Queries, _ store.Admin) error {
		if err := q.ForgetAdminTotp(ctx, id); err != nil {
			return fmt.Errorf("forget authenticator: %w", err)
		}
		return endAll(ctx, q, id)
	})
}

// changeAccount runs change on the locked account and records it.
func (s *Service) changeAccount(ctx context.Context, osUser, id, action string, change func(*store.Queries, store.Admin) error) error {
	return store.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		a, err := q.LockAdmin(ctx, id)
		if store.IsNotFound(err) {
			return ErrAdminNotFound
		}
		if err != nil {
			return fmt.Errorf("lock admin: %w", err)
		}
		if err := change(q, a); err != nil {
			return err
		}
		return s.recordAccount(ctx, tx, osUser, action, id)
	})
}

// endAll ends the administrator's sessions and pending app registrations.
func endAll(ctx context.Context, q *store.Queries, id string) error {
	if err := q.DeleteAdminSessionsOf(ctx, id); err != nil {
		return fmt.Errorf("end sessions: %w", err)
	}
	if err := q.DeleteAdminOtpSetupsOf(ctx, id); err != nil {
		return fmt.Errorf("end registrations: %w", err)
	}
	return nil
}

func (s *Service) recordAccount(ctx context.Context, tx pgx.Tx, osUser, action, id string) error {
	return audit.New(tx, s.clock).Record(ctx, audit.Entry{
		Actor: audit.ActorCommandLine, Action: action, Target: "admin:" + id, Result: audit.ResultOK,
		Detail: "서버 명령줄 · 서버 계정 " + osUser,
	})
}

// SealStoredKeys encrypts the authenticator keys that are still stored
// plain. The server runs it once at its start, before anybody can log in. A
// value it cannot open stays as it is and is logged: that administrator
// cannot log in until the right key is set or the app is registered again.
// Without an encryption key it does nothing.
func (s *Service) SealStoredKeys(ctx context.Context) error {
	if s.cfg.Sealer == nil {
		return nil
	}
	admins, err := s.q.ListAdminTotpSecrets(ctx)
	if err != nil {
		return fmt.Errorf("list authenticator keys: %w", err)
	}
	var sealed int64
	for _, a := range admins {
		if totp.Sealed(a.Secret) {
			if _, err := s.cfg.Sealer.Open(a.Secret, a.ID); err != nil {
				s.log.Error("this administrator cannot log in: the stored key of the authenticator app cannot be opened; check ADMIN_SECRET_KEY, or run `admin reset-otp`",
					"admin", a.ID, "reason", err)
			}
			continue
		}
		n, err := s.q.SealAdminTotp(ctx, store.SealAdminTotpParams{ID: a.ID, Plain: a.Secret, Sealed: s.cfg.Sealer.Seal(a.Secret, a.ID)})
		if err != nil {
			return fmt.Errorf("encrypt the authenticator key of %s: %w", a.ID, err)
		}
		sealed += n
	}
	setups, err := s.q.ListAdminOtpSetupSecrets(ctx)
	if err != nil {
		return fmt.Errorf("list pending authenticator keys: %w", err)
	}
	for _, p := range setups {
		if totp.Sealed(p.Secret) {
			continue // one that does not open ends within SetupTTL by itself
		}
		n, err := s.q.SealAdminOtpSetup(ctx, store.SealAdminOtpSetupParams{
			TokenHash: p.TokenHash, Plain: p.Secret, Sealed: s.cfg.Sealer.Seal(p.Secret, p.AdminID),
		})
		if err != nil {
			return fmt.Errorf("encrypt the pending authenticator key of %s: %w", p.AdminID, err)
		}
		sealed += n
	}
	if sealed > 0 {
		s.log.Info("authenticator keys that were stored plain are encrypted now", "count", sealed)
	}
	return nil
}
