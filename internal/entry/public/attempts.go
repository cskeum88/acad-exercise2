package public

import (
	"context"
	"time"

	"campusmobility/internal/domain/account"
	"campusmobility/internal/shared/audit"
)

// LoginAttempts lets the school login adapter apply the account module's
// login-attempt limit (account/attempts.go). Wiring hands it to the adapter
// (schoolauth.Attempts): the adapter reports what it saw by the entered
// 학번·교번, the account module decides, and this listener writes every
// refusal to the audit log as login.rejected, like the refused callbacks:
//
//	failed                      wrong password or unknown 학번·교번
//	failed+locked until <time>  this failure locked the ID
//	locked until <time>         refused while locked; the password was not checked
//
// The target is the person ("person:p_…") when the entered ID belongs to
// one, else empty: the audit log is append-only and never holds a 학번.
type LoginAttempts struct {
	s *Server
}

// LoginAttempts returns the limit for the school login adapter.
func (s *Server) LoginAttempts() *LoginAttempts { return &LoginAttempts{s: s} }

// Login-limit details of login.rejected audit rows.
const (
	detailFailed = "failed"
	detailLocked = "locked"
)

// LockedUntil is asked before the password is checked.
func (a *LoginAttempts) LockedUntil(ctx context.Context, loginID string) (time.Time, error) {
	l, err := a.s.Accounts.LoginLocked(ctx, loginID)
	if err != nil {
		return time.Time{}, err
	}
	if l.Locked() {
		a.rejected(ctx, l, detailLocked)
	}
	return l.Until, nil
}

// Failed reports a wrong password or an unknown 학번·교번.
func (a *LoginAttempts) Failed(ctx context.Context, loginID string) (time.Time, error) {
	l, err := a.s.Accounts.LoginFailed(ctx, loginID)
	if err != nil {
		return time.Time{}, err
	}
	switch {
	case l.JustLocked:
		a.rejected(ctx, l, detailFailed+"+"+detailLocked)
	case l.Locked():
		a.rejected(ctx, l, detailLocked)
	default:
		a.rejected(ctx, l, detailFailed)
	}
	return l.Until, nil
}

func (a *LoginAttempts) rejected(ctx context.Context, l account.LoginLock, detail string) {
	target := ""
	if l.PersonID != "" {
		target = "person:" + l.PersonID
	}
	if l.Locked() {
		detail += " until " + l.Until.Format(time.RFC3339)
	}
	a.s.audit(ctx, audit.Entry{
		Actor: audit.ActorAnonymous, Action: audit.ActionLoginRejected, Target: target,
		Result: audit.ResultRejected, Detail: detail,
	})
}
