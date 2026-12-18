// Package account is 계정: school login, login sessions, consent and usage
// limits. The screen-flow extension (12-10) adds login sessions on the mock
// school login; step 5 adds the login-attempt limit (attempts.go) and the
// real school login comes in step 10. Step 2 adds the first usage limit, the
// re-reservation limit (ReservationLimit), which the rental module asks
// before every reservation (implementation-plan.md 3.6). Step 8-3 adds the
// published documents and who agreed to them when (documents.go).
//
// Personal data and transaction records are stored apart (AD-CON006,
// AD-CON008, F38). This module is the only one that reads or writes the
// people table, which holds the 학번·교번 and name. Everything else — the
// rental and billing modules, rentals and ledger_entries (kept 5 years) —
// knows a person only by the opaque person id, so personal data can be
// destroyed after its retention period without touching transaction records.
package account

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"campusmobility/internal/port"
	"campusmobility/internal/shared/store"
)

// ErrUnauthenticated means the request has no valid identity.
var ErrUnauthenticated = errors.New("unauthenticated")

// ErrPersonNotFound means no person has the given person id.
var ErrPersonNotFound = errors.New("person not found")

// Kinds of people.
const (
	Student = "student"
	Staff   = "staff"
)

// User is a logged-in student or staff member.
//
// ID is the person id: an opaque random value ('p_' + 16 hex digits) that
// other modules and transaction records use. Outside the server only the
// audit log screen shows it. LoginID and Name are personal data, shown to the
// person themself, and to an administrator who asks for one person (Person),
// which the caller writes to the audit log first (AD-S002).
type User struct {
	ID      string // person id
	LoginID string // 학번·교번
	Name    string
	Kind    string // Student or Staff
}

// ReserveCooldown is how long a person may not reserve a bike again after
// their rental of it was cancelled or expired: by them, by not paying within
// the 3-minute window, or by not unlocking within the 5-minute hold
// (arch-story.md 예약·반납 규칙, architecture.md 6.5 빈틈을 막는 규칙).
// It stops holding a bike over and over without riding it.
const ReserveCooldown = 5 * time.Minute

// Service is the account module.
type Service struct {
	auth  port.Auth
	clock port.Clock
	pool  *pgxpool.Pool
	q     *store.Queries
	ttl   time.Duration
	docs  []Document // published now; set once by Publish before the app serves (documents.go)
}

// New creates the account module. ttl is how long a login session lasts.
func New(auth port.Auth, pool *pgxpool.Pool, clock port.Clock, ttl time.Duration) *Service {
	return &Service{auth: auth, clock: clock, pool: pool, q: store.New(pool), ttl: ttl}
}

// Limit is the answer to "may this person reserve this bike now?".
type Limit struct {
	Allowed       bool
	ConsentNeeded bool      // not allowed until the published documents are agreed to (F16)
	UnpaidFare    bool      // not allowed until the extra fare of an earlier ride is paid (F36)
	RetryAt       time.Time // not allowed otherwise: the first moment it is allowed again
}

// ReservationLimit says whether the person may reserve the bike at now
// (대여 → 계정: 예약 가능 여부). A published document the person has not agreed
// to (F16) refuses every bike, and so does an unpaid extra fare (미수금) until
// it is paid. The re-reservation limit refuses one bike: a rental
// of it by this person that ended as cancelled or expired less than
// ReserveCooldown ago refuses it until ended + ReserveCooldown. Other bikes
// and other people are not limited. Only new reservations ask here, so a new
// document version never stops a rental in progress.
func (s *Service) ReservationLimit(ctx context.Context, personID, bikeID string, now time.Time) (Limit, error) {
	needed, err := s.ConsentsNeeded(ctx, personID)
	if err != nil {
		return Limit{}, err
	}
	if len(needed) > 0 {
		return Limit{ConsentNeeded: true}, nil
	}
	unpaid, err := s.q.HasUnpaidFare(ctx, personID)
	if err != nil {
		return Limit{}, fmt.Errorf("unpaid fare: %w", err)
	}
	if unpaid {
		return Limit{UnpaidFare: true}, nil
	}
	ended, err := s.q.LastEndedRental(ctx, store.LastEndedRentalParams{
		UserID: personID, BikeID: bikeID, Since: now.Add(-ReserveCooldown),
	})
	if store.IsNotFound(err) {
		return Limit{Allowed: true}, nil
	}
	if err != nil {
		return Limit{}, fmt.Errorf("last ended rental: %w", err)
	}
	return Limit{RetryAt: ended.Add(ReserveCooldown)}, nil
}

// LoginURL is where the browser goes to log in with the school.
func (s *Service) LoginURL(state, redirectURI string) string {
	return s.auth.LoginURL(state, redirectURI)
}

// Login turns the school's one-time code into a login session for the
// person: found by 학번·교번 (or created on the first login), with the name
// and kind the school reports now. The returned token goes into a cookie;
// only its hash is stored, and the session refers to the person id.
//
// A 학번·교번 locked by the login-attempt limit is refused with a
// *LockedError even with a valid code (attempts.go); a successful login
// clears its failures.
func (s *Service) Login(ctx context.Context, code string) (string, User, error) {
	if code == "" {
		return "", User{}, ErrUnauthenticated
	}
	id, err := s.auth.Authenticate(ctx, code)
	if err != nil {
		return "", User{}, ErrUnauthenticated
	}
	if id.UserID == "" || id.Name == "" || (id.Role != Student && id.Role != Staff) {
		return "", User{}, fmt.Errorf("%w: incomplete identity from the school login", ErrUnauthenticated)
	}
	now := s.clock.Now()
	if until, locked, err := lockedUntil(ctx, s.q, id.UserID, now); err != nil {
		return "", User{}, err
	} else if locked {
		return "", User{}, &LockedError{Until: until}
	}
	u, err := s.upsert(ctx, id.UserID, id.Name, id.Role, now)
	if err != nil {
		return "", User{}, err
	}
	if err := s.loginSucceeded(ctx, id.UserID, now); err != nil {
		return "", User{}, err
	}
	token := NewToken()
	err = s.q.InsertSession(ctx, store.InsertSessionParams{
		TokenHash: hashToken(token),
		UserID:    u.ID,
		CreatedAt: now,
		ExpiresAt: now.Add(s.ttl),
	})
	if err != nil {
		return "", User{}, fmt.Errorf("insert session: %w", err)
	}
	return token, u, nil
}

// DevLogin maps the 학번·교번 of the test-only X-Dev-User header to its
// person, creating one (named after the 학번) on first use. It has no school
// login and no session; the public listener honors the header only when
// AllowDevHeader is set, which the production server never does.
func (s *Service) DevLogin(ctx context.Context, loginID string) (User, error) {
	if loginID == "" {
		return User{}, ErrUnauthenticated
	}
	p, err := s.q.GetPersonByLoginID(ctx, loginID)
	if err == nil {
		return userOf(p), nil
	}
	if !store.IsNotFound(err) {
		return User{}, fmt.Errorf("get person: %w", err)
	}
	// Staff numbers start with S (S2026001); same rule as migration 0004.
	kind := Student
	if strings.HasPrefix(loginID, "S") {
		kind = Staff
	}
	return s.upsert(ctx, loginID, loginID, kind, s.clock.Now())
}

// Session returns the user of a login-session token.
func (s *Service) Session(ctx context.Context, token string) (User, error) {
	if token == "" {
		return User{}, ErrUnauthenticated
	}
	row, err := s.q.GetSession(ctx, store.GetSessionParams{TokenHash: hashToken(token), Now: s.clock.Now()})
	if store.IsNotFound(err) {
		return User{}, ErrUnauthenticated
	}
	if err != nil {
		return User{}, fmt.Errorf("get session: %w", err)
	}
	return User{ID: row.UserID, LoginID: deref(row.LoginID), Name: deref(row.Name), Kind: row.Kind}, nil
}

// Erase destroys a person's personal data (F38; the retention job that calls
// it comes in Phase 2). The 학번·교번 and name become NULL and the erasure
// time is recorded; the person row and id stay, so transaction records
// (rentals, ledger_entries, kept 5 years) are neither edited nor deleted.
// The consents stay too: they name only the person id and the document
// version. The person's login sessions end. Erasing again keeps the first
// time. A later login with the same 학번·교번 creates a new person, who agrees
// to the documents anew.
func (s *Service) Erase(ctx context.Context, personID string) error {
	now := s.clock.Now()
	return store.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		n, err := q.ErasePerson(ctx, store.ErasePersonParams{ID: personID, Now: now})
		if err != nil {
			return fmt.Errorf("erase person: %w", err)
		}
		if n == 0 {
			return ErrPersonNotFound
		}
		if err := q.DeleteSessionsOfPerson(ctx, personID); err != nil {
			return fmt.Errorf("delete sessions: %w", err)
		}
		return nil
	})
}

// Logout deletes the login session. Unknown tokens are fine.
func (s *Service) Logout(ctx context.Context, token string) error {
	if token == "" {
		return nil
	}
	if err := s.q.DeleteSession(ctx, hashToken(token)); err != nil {
		return fmt.Errorf("delete session: %w", err)
	}
	return nil
}

// NewToken returns a random URL-safe token for sessions and login state.
func NewToken() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// upsert finds the person by 학번·교번 among people not erased, updating the
// name, kind and last login time, or creates the person with a new id.
func (s *Service) upsert(ctx context.Context, loginID, name, kind string, now time.Time) (User, error) {
	p, err := s.q.UpsertPerson(ctx, store.UpsertPersonParams{
		ID: newPersonID(), LoginID: loginID, Name: name, Kind: kind, Now: now,
	})
	if err != nil {
		return User{}, fmt.Errorf("upsert person: %w", err)
	}
	return userOf(p), nil
}

// newPersonID returns 'p_' and 16 random hex digits. It carries no meaning,
// so transaction records that keep it hold no personal data.
func newPersonID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return "p_" + hex.EncodeToString(b)
}

// PersonID returns the person id of a 학번·교번 (관리자 이력 조회, F23). It
// reveals nothing but that the person has used the service.
func (s *Service) PersonID(ctx context.Context, loginID string) (string, error) {
	p, err := s.q.GetPersonByLoginID(ctx, strings.TrimSpace(loginID))
	if store.IsNotFound(err) {
		return "", ErrPersonNotFound
	}
	if err != nil {
		return "", fmt.Errorf("get person by login id: %w", err)
	}
	return p.ID, nil
}

// Person returns who a person id is. erased means the personal data was
// destroyed after its retention period (F38): only the kind is left.
func (s *Service) Person(ctx context.Context, personID string) (u User, erased bool, err error) {
	p, err := s.q.GetPerson(ctx, personID)
	if store.IsNotFound(err) {
		return User{}, false, ErrPersonNotFound
	}
	if err != nil {
		return User{}, false, fmt.Errorf("get person: %w", err)
	}
	return userOf(p), p.ErasedAt != nil, nil
}

func userOf(p store.Person) User {
	return User{ID: p.ID, LoginID: deref(p.LoginID), Name: deref(p.Name), Kind: p.Kind}
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}
