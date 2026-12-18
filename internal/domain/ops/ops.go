// Package ops is 운영 (architecture.md 5.2): administrator login with a phone
// authenticator app, administrator sessions, the bike status view and bike
// suspension (step 6), and the operator's desk: rental history, fault
// reports, payments, abnormal situations and the fee rule (step 8-4, desk.go).
//
// Only the admin listener calls this module; the public listener and the
// notification boundary never do (architecture.md 5.3 R3). It reads and
// writes the store directly for administrators and bikes. Rentals and money
// are changed only by their own modules: ops asks the rental module to end a
// ride or to cancel a payment (운영 → 대여), the billing module about
// mismatches and the ledger (운영 → 정산), and the account module who a person
// is (운영 → 계정).
//
// The server's command line also calls it, to add, stop and repair
// administrator accounts (step 9-1, accounts.go).
package ops

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/bcrypt"

	"campusmobility/internal/domain/rental"
	"campusmobility/internal/port"
	"campusmobility/internal/shared/feerule"
	"campusmobility/internal/shared/store"
	"campusmobility/internal/shared/totp"
)

// Config holds the administrator security values (architecture.md 5.2, step 6).
type Config struct {
	IdleTimeout   time.Duration // 30분 동안 요청이 없으면 로그아웃
	MaxSessionAge time.Duration // 계속 써도 12시간이면 다시 로그인
	MaxFailures   int           // 5번 연속 틀리면
	LockFor       time.Duration // 15분 잠금
	SetupTTL      time.Duration // 인증 앱 등록 안내는 10분 동안 한 번
	SetupAttempts int           // 등록할 때 번호를 5번 틀리면 안내를 지운다
	BcryptCost    int           // 0: bcrypt.DefaultCost. Tests lower it to keep -race fast
	// MockAuthenticator skips the authenticator app: only the password is
	// checked and there is no enrollment. Development only — the production
	// configuration refuses it (ADAPTER_ADMINOTP=mock).
	MockAuthenticator bool
	// Sealer encrypts the stored keys of the authenticator apps
	// (ADMIN_SECRET_KEY). nil stores them plain: development only, the
	// production configuration refuses it.
	Sealer *totp.Sealer
	Log    *slog.Logger // nil: slog.Default()
	Campus Campus       // the campus area on the map (campus.go); the zero value marks no bike as outside
}

// DefaultConfig returns the values decided for step 6.
func DefaultConfig() Config {
	return Config{
		IdleTimeout:   30 * time.Minute,
		MaxSessionAge: 12 * time.Hour,
		MaxFailures:   5,
		LockFor:       15 * time.Minute,
		SetupTTL:      10 * time.Minute,
		SetupAttempts: 5,
		BcryptCost:    bcrypt.DefaultCost,
	}
}

// MaxReasonRunes is the longest suspension or resumption reason.
const MaxReasonRunes = 200

// Error is a rejection the administrator can see. Code goes to the API as-is.
type Error struct {
	Code    string
	Message string
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

// Rejections. The admin listener maps codes to HTTP statuses.
var (
	ErrLoginFailed     = &Error{"LOGIN_FAILED", "아이디, 비밀번호, 인증 앱 번호를 확인해 주세요"}
	ErrLoginLocked     = &Error{"LOGIN_LOCKED", "로그인에 연속으로 실패해 15분 동안 잠겼습니다"}
	ErrOtpSetupFailed  = &Error{"OTP_SETUP_FAILED", "인증 앱 번호가 맞지 않거나 등록 시간이 지났습니다"}
	ErrUnauthenticated = &Error{"UNAUTHENTICATED", "로그인이 필요합니다"}
	ErrReasonRequired  = &Error{"REASON_REQUIRED", "사유를 1~200자로 적어 주세요"}
	ErrBikeNotFound    = &Error{"BIKE_NOT_FOUND", "자전거를 찾을 수 없습니다"}
	ErrPersonNotFound  = &Error{"PERSON_NOT_FOUND", "그 학번·교번으로 이용한 사람이 없습니다"}
	// ErrMismatchNotFound is the refusal of a note about no mismatch.
	ErrMismatchNotFound = &Error{"MISMATCH_NOT_FOUND", "결제 불일치를 찾을 수 없습니다"}
)

// AsError extracts an ops rejection from err.
func AsError(err error) (*Error, bool) {
	var e *Error
	if errors.As(err, &e) {
		return e, true
	}
	return nil, false
}

// Why a login was refused, for the audit log only. The administrator always
// sees LOGIN_FAILED, never which part was wrong.
const (
	FailCredentials = "failed"  // unknown ID, wrong password or disabled account
	FailOTP         = "otp"     // right password, authenticator code missing, wrong or reused
	FailLocked      = "locked"  // too many failures; the password was not checked
	FailOTPKey      = "otp_key" // right password, but the stored key of the app cannot be opened (the server log says why)
)

// LoginError is a refused login. It wraps ErrLoginFailed or ErrLoginLocked.
type LoginError struct {
	Err     *Error
	AdminID string // the known administrator, or "" for an unknown ID
	Reason  string // FailCredentials, FailOTP, FailLocked or FailOTPKey
}

func (e *LoginError) Error() string { return e.Err.Error() + " (" + e.Detail() + ")" }
func (e *LoginError) Unwrap() error { return e.Err }

// Detail is the audit log text: the reason, and "+locked" when this very
// failure locked the account.
func (e *LoginError) Detail() string {
	if e.Err == ErrLoginLocked && e.Reason != FailLocked {
		return e.Reason + "+locked"
	}
	return e.Reason
}

// Admin is a logged-in administrator.
type Admin struct {
	ID   string
	Name string
}

// Setup is what a not-yet-enrolled administrator needs to register the
// authenticator app. Token finishes the enrollment (ConfirmSetup).
type Setup struct {
	Token  string
	Secret string // Base32
	URI    string // otpauth://
}

// LoginResult is a successful password check: either a session (Token) or,
// for an administrator without an authenticator app yet, a Setup.
type LoginResult struct {
	Admin Admin
	Token string // session token for the cookie; "" when Setup is set
	Setup *Setup
}

// BikeStatus is what the bike status view shows for a bike.
type BikeStatus string

const (
	StatusAvailable BikeStatus = "available"
	StatusReserved  BikeStatus = "reserved" // 결제 확인 중·예약됨·잠금 해제 중
	StatusInUse     BikeStatus = "in_use"   // 이용 중·반납 처리 중
	StatusSuspended BikeStatus = "suspended"
)

// Bike is one row of the bike status view.
type Bike struct {
	ID              string
	Name            string
	MapX, MapY      int
	OutsideCampus   bool // the position is outside Config.Campus; shown only, nothing is blocked
	BatteryPercent  int
	BatteryLow      bool     // rental.LowBatteryPercent or less; shown only, nothing is blocked
	OpenFaults      []string // kinds of fault reports no operator has decided yet, the oldest first
	Status          BikeStatus
	Suspended       bool
	SuspendedReason *string
	SuspendedAt     *time.Time
	SuspendedBy     *string
}

// Service is the ops module.
type Service struct {
	pool  *pgxpool.Pool
	q     *store.Queries
	clock port.Clock
	cfg   Config
	log   *slog.Logger
	book  *feerule.Book
	m     Modules

	dummyOnce sync.Once
	dummyHash []byte
}

// New creates the ops module. Login and the bike status work on their own;
// the desk (desk.go) also needs Connect.
func New(pool *pgxpool.Pool, clock port.Clock, cfg Config) *Service {
	if cfg.BcryptCost == 0 {
		cfg.BcryptCost = bcrypt.DefaultCost
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	return &Service{pool: pool, q: store.New(pool), clock: clock, cfg: cfg, log: cfg.Log, book: feerule.NewBook(pool)}
}

// IdleTimeout is how long a session lasts without requests.
func (s *Service) IdleTimeout() time.Duration { return s.cfg.IdleTimeout }

// Login checks the administrator ID, password and authenticator code.
//
//   - Any wrong part is ErrLoginFailed without saying which (LoginError tells the audit log).
//   - MaxFailures failures in a row lock the account for LockFor (ErrLoginLocked);
//     while locked even the right password is refused.
//   - An administrator without an authenticator app gets a Setup instead of a
//     session after the right password.
//   - A code is accepted only for a time step after the last accepted one.
//   - A stored key that cannot be opened lets nobody in and stays as it is;
//     the server log says why, and `admin reset-otp` is the way out.
func (s *Service) Login(ctx context.Context, id, password, otp string) (LoginResult, error) {
	now := s.clock.Now()
	a, err := s.q.GetAdmin(ctx, id)
	if store.IsNotFound(err) {
		// Spend the same bcrypt time as for a real account, so the answer
		// time does not tell which IDs exist.
		_ = bcrypt.CompareHashAndPassword(s.dummy(), []byte(password))
		return LoginResult{}, &LoginError{Err: ErrLoginFailed, Reason: FailCredentials}
	}
	if err != nil {
		return LoginResult{}, fmt.Errorf("get admin: %w", err)
	}
	if a.LockedUntil != nil && now.Before(*a.LockedUntil) {
		return LoginResult{}, &LoginError{Err: ErrLoginLocked, AdminID: a.ID, Reason: FailLocked}
	}
	pwErr := bcrypt.CompareHashAndPassword([]byte(a.PasswordHash), []byte(password))
	if a.DisabledAt != nil {
		return LoginResult{}, &LoginError{Err: ErrLoginFailed, AdminID: a.ID, Reason: FailCredentials}
	}
	if pwErr != nil {
		return LoginResult{}, s.failed(ctx, a.ID, FailCredentials, now)
	}

	if s.cfg.MockAuthenticator {
		return s.loggedIn(ctx, a, now)
	}

	if a.TotpSecret == nil {
		setup, err := s.newSetup(ctx, a, now)
		if err != nil {
			return LoginResult{}, err
		}
		return LoginResult{Admin: Admin{ID: a.ID, Name: a.Name}, Setup: setup}, nil
	}

	secret, err := s.cfg.Sealer.Open(*a.TotpSecret, a.ID)
	if err != nil {
		s.log.Error("administrator refused: the stored key of the authenticator app cannot be opened; check ADMIN_SECRET_KEY, or run `admin reset-otp`",
			"admin", a.ID, "reason", err)
		return LoginResult{}, s.failed(ctx, a.ID, FailOTPKey, now)
	}
	step, ok := totp.Verify(secret, otp, now, a.TotpLastStep)
	if !ok {
		return LoginResult{}, s.failed(ctx, a.ID, FailOTP, now)
	}
	// Claim the step atomically: of two requests with the same code only one wins.
	n, err := s.q.UseAdminTotpStep(ctx, store.UseAdminTotpStepParams{ID: a.ID, Step: step})
	if err != nil {
		return LoginResult{}, fmt.Errorf("use totp step: %w", err)
	}
	if n == 0 {
		return LoginResult{}, s.failed(ctx, a.ID, FailOTP, now)
	}
	return s.loggedIn(ctx, a, now)
}

// loggedIn clears the failure count and starts a session for a, the account
// whose password and code were checked.
func (s *Service) loggedIn(ctx context.Context, a store.Admin, now time.Time) (LoginResult, error) {
	var token string
	err := store.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		if err := welcome(ctx, q, a); err != nil {
			return err
		}
		var err error
		token, err = s.newSession(ctx, q, a.ID, now)
		return err
	})
	if err != nil {
		return LoginResult{}, err
	}
	return LoginResult{Admin: Admin{ID: a.ID, Name: a.Name}, Token: token}, nil
}

// welcome locks the administrator's row and clears the failure count. It
// refuses the login when the account was stopped, or its password or app
// changed, since a was read: checking a password takes a moment, and a
// session started after `admin disable` or a reset must not slip through.
func welcome(ctx context.Context, q *store.Queries, a store.Admin) error {
	cur, err := q.LockAdmin(ctx, a.ID)
	if err != nil && !store.IsNotFound(err) {
		return fmt.Errorf("lock admin: %w", err)
	}
	if err != nil || cur.DisabledAt != nil || cur.PasswordHash != a.PasswordHash || !same(cur.TotpSecret, a.TotpSecret) {
		return &LoginError{Err: ErrLoginFailed, AdminID: a.ID, Reason: FailCredentials}
	}
	if err := q.ResetAdminLoginFailures(ctx, a.ID); err != nil {
		return fmt.Errorf("reset failures: %w", err)
	}
	return nil
}

func same(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// MockAuthenticator tells whether the authenticator app is skipped (development only).
func (s *Service) MockAuthenticator() bool { return s.cfg.MockAuthenticator }

// failed counts one more failure and returns the refusal: ErrLoginLocked
// when this failure locked the account.
func (s *Service) failed(ctx context.Context, adminID, reason string, now time.Time) error {
	row, err := s.q.RecordAdminLoginFailure(ctx, store.RecordAdminLoginFailureParams{
		ID: adminID, MaxFailures: int32(s.cfg.MaxFailures), LockUntil: now.Add(s.cfg.LockFor),
	})
	if err != nil {
		return fmt.Errorf("record login failure: %w", err)
	}
	if row.LockedUntil != nil && now.Before(*row.LockedUntil) {
		return &LoginError{Err: ErrLoginLocked, AdminID: adminID, Reason: reason}
	}
	return &LoginError{Err: ErrLoginFailed, AdminID: adminID, Reason: reason}
}

// newSetup replaces the administrator's pending enrollment with a new key.
func (s *Service) newSetup(ctx context.Context, a store.Admin, now time.Time) (*Setup, error) {
	secret, err := totp.NewSecret()
	if err != nil {
		return nil, err
	}
	token := newToken()
	err = store.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		if err := welcome(ctx, q, a); err != nil {
			return err
		}
		if err := q.DeleteAdminOtpSetupsOf(ctx, a.ID); err != nil {
			return err
		}
		return q.InsertAdminOtpSetup(ctx, store.InsertAdminOtpSetupParams{
			TokenHash: hashToken(token), AdminID: a.ID, Secret: s.cfg.Sealer.Seal(secret, a.ID),
			CreatedAt: now, ExpiresAt: now.Add(s.cfg.SetupTTL),
		})
	})
	if err != nil {
		return nil, fmt.Errorf("insert otp setup: %w", err)
	}
	return &Setup{Token: token, Secret: secret, URI: totp.URI(secret, a.ID)}, nil
}

// ConfirmSetup finishes the authenticator app enrollment with a code the app
// shows, stores the key and starts a session. The setup token works once,
// within SetupTTL; after SetupAttempts wrong codes it is gone. The returned
// admin ID is set whenever the token was valid, also on a wrong code, so the
// audit log can name the administrator.
func (s *Service) ConfirmSetup(ctx context.Context, setupToken, otp string) (Admin, string, error) {
	if setupToken == "" {
		return Admin{}, "", ErrOtpSetupFailed
	}
	now := s.clock.Now()
	th := hashToken(setupToken)
	setup, err := s.q.GetAdminOtpSetup(ctx, store.GetAdminOtpSetupParams{TokenHash: th, Now: now})
	if store.IsNotFound(err) {
		return Admin{}, "", ErrOtpSetupFailed
	}
	if err != nil {
		return Admin{}, "", fmt.Errorf("get otp setup: %w", err)
	}
	who := Admin{ID: setup.AdminID}
	secret, err := s.cfg.Sealer.Open(setup.Secret, setup.AdminID)
	if err != nil {
		s.log.Error("authenticator app not registered: the stored key cannot be opened; logging in again makes a new one",
			"admin", setup.AdminID, "reason", err)
		return who, "", ErrOtpSetupFailed
	}
	step, ok := totp.Verify(secret, otp, now, 0)
	if !ok {
		attempts, err := s.q.FailAdminOtpSetup(ctx, th)
		if err != nil && !store.IsNotFound(err) {
			return who, "", fmt.Errorf("count otp setup failure: %w", err)
		}
		if err == nil && int(attempts) >= s.cfg.SetupAttempts {
			if err := s.q.DeleteAdminOtpSetup(ctx, th); err != nil {
				return who, "", fmt.Errorf("delete otp setup: %w", err)
			}
		}
		return who, "", ErrOtpSetupFailed
	}

	var token string
	sealed := s.cfg.Sealer.Seal(secret, setup.AdminID)
	err = store.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		// The account first, as the account commands do, so neither waits for
		// the other's rows in turn. What they ended is then gone here too.
		if _, err := q.LockAdmin(ctx, setup.AdminID); err != nil {
			return fmt.Errorf("lock admin: %w", err)
		}
		if _, err := q.TakeAdminOtpSetup(ctx, store.TakeAdminOtpSetupParams{TokenHash: th, Now: now}); err != nil {
			if store.IsNotFound(err) {
				return ErrOtpSetupFailed // used by a concurrent request
			}
			return fmt.Errorf("take otp setup: %w", err)
		}
		n, err := q.EnrollAdminTotp(ctx, store.EnrollAdminTotpParams{ID: setup.AdminID, Secret: &sealed, Step: step})
		if err != nil {
			return fmt.Errorf("enroll totp: %w", err)
		}
		if n == 0 {
			return ErrOtpSetupFailed // already enrolled, or the account was disabled
		}
		token, err = s.newSession(ctx, q, setup.AdminID, now)
		return err
	})
	if err != nil {
		return who, "", err
	}
	a, err := s.q.GetAdmin(ctx, setup.AdminID)
	if err != nil {
		return who, "", fmt.Errorf("get admin: %w", err)
	}
	return Admin{ID: a.ID, Name: a.Name}, token, nil
}

func (s *Service) newSession(ctx context.Context, q *store.Queries, adminID string, now time.Time) (string, error) {
	if err := q.DeleteExpiredAdminSessions(ctx, now); err != nil {
		return "", fmt.Errorf("delete expired admin sessions: %w", err)
	}
	token := newToken()
	if err := q.InsertAdminSession(ctx, store.InsertAdminSessionParams{
		TokenHash: hashToken(token), AdminID: adminID, CreatedAt: now, ExpiresAt: s.expiry(now, now),
	}); err != nil {
		return "", fmt.Errorf("insert admin session: %w", err)
	}
	return token, nil
}

// expiry is the end of a session last used at lastSeen: IdleTimeout later,
// but never past MaxSessionAge after it was created.
func (s *Service) expiry(created, lastSeen time.Time) time.Time {
	idle := lastSeen.Add(s.cfg.IdleTimeout)
	if limit := created.Add(s.cfg.MaxSessionAge); limit.Before(idle) {
		return limit
	}
	return idle
}

// Session returns the administrator of a session token and counts the
// request as activity, moving the idle limit forward.
func (s *Service) Session(ctx context.Context, token string) (Admin, error) {
	if token == "" {
		return Admin{}, ErrUnauthenticated
	}
	now := s.clock.Now()
	th := hashToken(token)
	row, err := s.q.GetAdminSession(ctx, store.GetAdminSessionParams{TokenHash: th, Now: now})
	if store.IsNotFound(err) {
		return Admin{}, ErrUnauthenticated
	}
	if err != nil {
		return Admin{}, fmt.Errorf("get admin session: %w", err)
	}
	if err := s.q.TouchAdminSession(ctx, store.TouchAdminSessionParams{
		TokenHash: th, Now: now, ExpiresAt: s.expiry(row.CreatedAt, now),
	}); err != nil {
		return Admin{}, fmt.Errorf("touch admin session: %w", err)
	}
	return Admin{ID: row.AdminID, Name: row.Name}, nil
}

// Logout deletes the session. Unknown tokens are fine.
func (s *Service) Logout(ctx context.Context, token string) error {
	if token == "" {
		return nil
	}
	if err := s.q.DeleteAdminSession(ctx, hashToken(token)); err != nil {
		return fmt.Errorf("delete admin session: %w", err)
	}
	return nil
}

// Bikes returns the bike status view and the time it was read.
func (s *Service) Bikes(ctx context.Context) ([]Bike, time.Time, error) {
	rows, err := s.q.ListAdminBikes(ctx)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("list bikes: %w", err)
	}
	out := make([]Bike, 0, len(rows))
	for _, r := range rows {
		out = append(out, s.bikeOf(store.GetAdminBikeRow(r)))
	}
	return out, s.clock.Now(), nil
}

// Suspend stops new reservations of a bike (F21). A rental already in
// progress on it goes on to the end; the user list shows the bike as
// unavailable after the next sync (every second).
func (s *Service) Suspend(ctx context.Context, adminID, bikeID, reason string) (Bike, error) {
	reason, err := checkReason(reason)
	if err != nil {
		return Bike{}, err
	}
	n, err := s.q.SuspendBike(ctx, store.SuspendBikeParams{
		ID: bikeID, Reason: &reason, Now: ptr(s.clock.Now()), AdminID: &adminID,
	})
	if err != nil {
		return Bike{}, fmt.Errorf("suspend bike: %w", err)
	}
	if n == 0 {
		return Bike{}, ErrBikeNotFound
	}
	return s.bike(ctx, bikeID)
}

// Resume takes a bike back into service. The reason goes to the audit log.
func (s *Service) Resume(ctx context.Context, bikeID, reason string) (Bike, error) {
	if _, err := checkReason(reason); err != nil {
		return Bike{}, err
	}
	n, err := s.q.ResumeBike(ctx, bikeID)
	if err != nil {
		return Bike{}, fmt.Errorf("resume bike: %w", err)
	}
	if n == 0 {
		return Bike{}, ErrBikeNotFound
	}
	return s.bike(ctx, bikeID)
}

// checkReason returns the trimmed reason, or ErrReasonRequired unless it has
// 1 to MaxReasonRunes characters.
func checkReason(reason string) (string, error) {
	r := strings.TrimSpace(reason)
	if r == "" || !utf8.ValidString(r) || utf8.RuneCountInString(r) > MaxReasonRunes {
		return "", ErrReasonRequired
	}
	return r, nil
}

func (s *Service) bike(ctx context.Context, id string) (Bike, error) {
	r, err := s.q.GetAdminBike(ctx, id)
	if store.IsNotFound(err) {
		return Bike{}, ErrBikeNotFound
	}
	if err != nil {
		return Bike{}, fmt.Errorf("get bike: %w", err)
	}
	return s.bikeOf(r), nil
}

// bikeOf applies the status rule of the contract: a rental in progress shows
// as reserved or in_use even on a suspended bike; otherwise suspended or available.
// Standing outside the campus is told separately and changes no status.
func (s *Service) bikeOf(r store.GetAdminBikeRow) Bike {
	b := Bike{
		ID: r.ID, Name: r.Name, MapX: int(r.MapX), MapY: int(r.MapY), BatteryPercent: int(r.BatteryPercent),
		BatteryLow: r.BatteryPercent <= rental.LowBatteryPercent, OpenFaults: r.OpenFaults,
		OutsideCampus: !s.cfg.Campus.Contains(int(r.MapX), int(r.MapY)),
		Suspended:     r.Suspended, SuspendedReason: r.SuspendedReason, SuspendedAt: r.SuspendedAt, SuspendedBy: r.SuspendedBy,
	}
	switch r.CurrentState {
	case "payment_pending", "reserved", "unlocking":
		b.Status = StatusReserved
	case "in_use", "returning":
		b.Status = StatusInUse
	default:
		if r.Suspended {
			b.Status = StatusSuspended
		} else {
			b.Status = StatusAvailable
		}
	}
	return b
}

// dummy is a bcrypt hash of a random password at the configured cost, used
// to spend the same time on unknown IDs.
func (s *Service) dummy() []byte {
	s.dummyOnce.Do(func() {
		h, err := bcrypt.GenerateFromPassword([]byte(newToken()), s.cfg.BcryptCost)
		if err == nil {
			s.dummyHash = h
		}
	})
	return s.dummyHash
}

// newToken returns a random URL-safe token for sessions and setups.
func newToken() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func ptr[T any](v T) *T { return &v }
