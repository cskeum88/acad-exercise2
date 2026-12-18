package account

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"campusmobility/internal/shared/store"
)

// The login-attempt limit (로그인 시도 제한, implementation-plan.md 2장 5단계):
// MaxLoginFailures failed logins with the same entered 학번·교번 within
// LoginFailureWindow lock that ID for LoginLockFor. While it is locked even the
// right password is refused. A successful login clears the failures.
//
// The limit counts by the entered ID, not by address: campus Wi-Fi puts many
// people behind one address (validation-report.md 민감점). An ID nobody has
// is counted the same way, so the answers never tell whether an ID exists.
//
// Who tells this module what:
//   - The school login adapter sees the entered ID and the password check.
//     It asks LoginLocked before checking the password and reports each wrong
//     password with LoginFailed (through the public listener, which writes
//     the refusals to the audit log). Today that is the mock school page; a
//     real adapter that learns of failed IDs (step 10) does the same.
//   - Login, which turns the school's one-time code into a session, checks
//     the lock again for the identity the school returned and clears the
//     failures on success. So an adapter that can only report failures still
//     gets the whole rule, and a code issued just before the lock is refused.
//
// Failures and locks are kept in the database (login_failures, login_locks),
// so a restart does not reset them. Both hold the entered ID only while it
// counts: rows past the window or the lock are deleted at the next login.
const (
	MaxLoginFailures   = 5
	LoginFailureWindow = 15 * time.Minute // a failure counts while it is younger than this
	LoginLockFor       = 15 * time.Minute // from the failure that locked the ID

	// maxLoginIDLen: longer input is nobody's 학번·교번 and is not stored.
	maxLoginIDLen = 64
)

// ErrLoginLocked means the entered ID is locked after too many failed logins.
// The error Login returns is a *LockedError with the time it opens again.
var ErrLoginLocked = errors.New("login locked after too many failed logins")

// LockedError is a login refused because the ID is locked until Until.
type LockedError struct {
	Until time.Time
}

func (e *LockedError) Error() string {
	return ErrLoginLocked.Error() + " until " + e.Until.Format(time.RFC3339)
}

// Is makes errors.Is(err, ErrLoginLocked) true.
func (e *LockedError) Is(target error) bool { return target == ErrLoginLocked }

// LoginLock is the state of one entered ID.
type LoginLock struct {
	// PersonID is the person with this 학번·교번, "" when there is none (never
	// logged in, or no such ID). The audit log names people by this, not by 학번.
	PersonID string
	// Until is when the ID opens again; zero when it is not locked.
	Until time.Time
	// JustLocked: the failure reported by this LoginFailed call locked the ID.
	JustLocked bool
	// Failures is the number of failures still counting (LoginFailed, not locked).
	Failures int
}

// Locked reports whether the ID is locked.
func (l LoginLock) Locked() bool { return !l.Until.IsZero() }

// LoginLocked tells whether the entered ID is locked now. Ask it before
// checking the password: a locked ID is refused without looking at it.
func (s *Service) LoginLocked(ctx context.Context, loginID string) (LoginLock, error) {
	if !countable(loginID) {
		return LoginLock{}, nil
	}
	until, locked, err := lockedUntil(ctx, s.q, loginID, s.clock.Now())
	if err != nil {
		return LoginLock{}, err
	}
	lock := LoginLock{}
	if locked {
		lock.Until = until
	}
	lock.PersonID, err = s.personOf(ctx, loginID)
	return lock, err
}

// LoginFailed records a failed login (wrong password or unknown ID) for the
// entered ID. The MaxLoginFailures-th failure within LoginFailureWindow locks
// the ID until LoginLockFor later (JustLocked) and starts the count afresh.
// An ID that is already locked is not counted again; its lock is returned.
func (s *Service) LoginFailed(ctx context.Context, loginID string) (LoginLock, error) {
	if !countable(loginID) {
		return LoginLock{}, nil
	}
	now := s.clock.Now()
	if err := prune(ctx, s.q, now); err != nil {
		return LoginLock{}, err
	}
	var lock LoginLock
	err := store.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		// One ID at a time, so two failures at once cannot both lock it or both slip by.
		if err := q.LockLoginAttempts(ctx, loginID); err != nil {
			return fmt.Errorf("lock login attempts: %w", err)
		}
		until, locked, err := lockedUntil(ctx, q, loginID, now)
		if err != nil {
			return err
		}
		if locked {
			lock.Until = until
			return nil
		}
		if err := q.InsertLoginFailure(ctx, store.InsertLoginFailureParams{LoginID: loginID, FailedAt: now}); err != nil {
			return fmt.Errorf("insert login failure: %w", err)
		}
		n, err := q.CountLoginFailures(ctx, store.CountLoginFailuresParams{LoginID: loginID, Since: now.Add(-LoginFailureWindow)})
		if err != nil {
			return fmt.Errorf("count login failures: %w", err)
		}
		if n < MaxLoginFailures {
			lock.Failures = int(n)
			return nil
		}
		lock.Until, lock.JustLocked = now.Add(LoginLockFor), true
		if err := q.LockLogin(ctx, store.LockLoginParams{LoginID: loginID, LockedUntil: lock.Until}); err != nil {
			return fmt.Errorf("lock login: %w", err)
		}
		// After the lock the count starts afresh.
		if err := q.ClearLoginFailures(ctx, loginID); err != nil {
			return fmt.Errorf("clear login failures: %w", err)
		}
		return nil
	})
	if err != nil {
		return LoginLock{}, err
	}
	lock.PersonID, err = s.personOf(ctx, loginID)
	return lock, err
}

// loginSucceeded clears the failures of a 학번·교번 that just logged in, and
// drops failures and locks that no longer count (of every ID).
func (s *Service) loginSucceeded(ctx context.Context, loginID string, now time.Time) error {
	if err := s.q.ClearLoginFailures(ctx, loginID); err != nil {
		return fmt.Errorf("clear login failures: %w", err)
	}
	return prune(ctx, s.q, now)
}

// lockedUntil returns when loginID opens again if it is locked at now.
func lockedUntil(ctx context.Context, q *store.Queries, loginID string, now time.Time) (time.Time, bool, error) {
	until, err := q.GetLoginLock(ctx, store.GetLoginLockParams{LoginID: loginID, Now: now})
	if store.IsNotFound(err) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, fmt.Errorf("get login lock: %w", err)
	}
	return until, true, nil
}

// prune deletes failures older than the window and locks that have ended, so
// entered IDs are not kept longer than they count. It is housekeeping only
// (counting looks at the window anyway), so it runs on its own, outside the
// per-ID transaction, and skips rows another login holds right now.
func prune(ctx context.Context, q *store.Queries, now time.Time) error {
	if err := q.PruneLoginFailures(ctx, now.Add(-LoginFailureWindow)); err != nil {
		return fmt.Errorf("prune login failures: %w", err)
	}
	if err := q.PruneLoginLocks(ctx, now); err != nil {
		return fmt.Errorf("prune login locks: %w", err)
	}
	return nil
}

// personOf returns the id of the person with this 학번·교번, or "".
func (s *Service) personOf(ctx context.Context, loginID string) (string, error) {
	p, err := s.q.GetPersonByLoginID(ctx, loginID)
	if store.IsNotFound(err) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("get person: %w", err)
	}
	return p.ID, nil
}

// countable reports whether loginID could be someone's 학번·교번 at all.
func countable(loginID string) bool {
	return loginID != "" && len(loginID) <= maxLoginIDLen
}
