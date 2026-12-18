// Package audit is 감사 기록 (architecture.md 8장, AD-S002): which admin saw
// which personal data and when, which requests were rejected, and server
// starts. The entry layer may call it directly, because rejected requests
// never reach the domain modules (architecture.md 5.3 R2). Rows are
// append-only; the backup job copies them to AWS (a later step).
package audit

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"campusmobility/internal/port"
	"campusmobility/internal/shared/store/auditlog"
)

// Actors that are not a person. People are recorded by their ID.
const (
	ActorAnonymous = "anonymous" // no valid login
	ActorSystem    = "system"    // the server itself
	ActorVendor    = "vendor"    // the manufacturer's notification endpoint (claimed, not proven)
	ActorPG        = "pg"        // the PG's notification endpoint (claimed, not proven)
	// ActorCommandLine is somebody on the server itself, at its command line.
	ActorCommandLine = "server-cli"
)

// Actions.
const (
	ActionHookSignatureRejected = "hook.signature_rejected"
	ActionLoginRejected         = "login.rejected"
	ActionSessionRejected       = "session.rejected"
	ActionServerStarted         = "server.started"
	ActionAdminViewed           = "admin.viewed"

	// The admin listener (step 6). Actor is the administrator ID when known.
	ActionAdminIPRejected      = "admin.ip_rejected"      // from outside the allowed operator PCs and VPN
	ActionAdminRequestRejected = "admin.request_rejected" // cross-site request (Content-Type, Origin)
	ActionAdminLoginOK         = "admin.login_ok"         // session started
	ActionAdminLoginRejected   = "admin.login_rejected"   // detail: failed, otp, otp_key, locked (+locked: this failure locked it)
	ActionAdminOTPSetupIssued  = "admin.otp_setup_issued" // right password, authenticator app not registered yet
	ActionAdminOTPEnrolled     = "admin.otp_enrolled"     // authenticator app registered, session started
	ActionAdminBikeSuspended   = "admin.bike_suspended"   // target bike ID, detail reason
	ActionAdminBikeResumed     = "admin.bike_resumed"     // target bike ID, detail reason
	ActionAdminLogout          = "admin.logout"

	// The admin screens (step 8-4).
	ActionAdminPersonViewed    = "admin.person_viewed"    // 학번·이름을 봄. target person:<id>, detail where
	ActionAdminRideEnded       = "admin.ride_ended"       // target rental:<id>, detail bike, report, reason
	ActionAdminFaultResolved   = "admin.fault_resolved"   // target fault:<id>, detail refund or not, rental, note
	ActionAdminRefundRetried   = "admin.refund_retried"   // target rental:<id>, detail its state afterwards
	ActionAdminMismatchChecked = "admin.mismatch_checked" // target mismatch:<id>, detail note

	// The server's command line (step 9-1). Target admin:<id>, detail the
	// account of the operating system the command ran as.
	ActionAdminAccountAdded    = "admin.account_added"
	ActionAdminAccountDisabled = "admin.account_disabled"
	ActionAdminAccountEnabled  = "admin.account_enabled"
	ActionAdminPasswordReset   = "admin.password_reset"
	ActionAdminOTPReset        = "admin.otp_reset"
)

// Results.
const (
	ResultOK       = "ok"
	ResultRejected = "rejected"
)

// maxText bounds every text field so a crafted request cannot bloat the log.
// A detail may hold an operator's reason of 200 characters, up to 4 bytes
// each, and the IDs in front of it.
const (
	maxText   = 200
	maxDetail = 900
)

// writeTimeout bounds one insert. The write ignores the request's
// cancellation: a client that hangs up at once must still be recorded.
const writeTimeout = 5 * time.Second

// Entry is one audit row. Detail is a short reason and must never hold
// secrets, tokens, cookie values or personal data beyond IDs.
type Entry struct {
	ID         int64     // set when read back
	At         time.Time // set by Record from the clock port
	Actor      string    // person ID, admin ID or one of the Actor constants
	Action     string
	Target     string // request path or the ID of the record looked at
	Result     string
	RemoteAddr string // empty: taken from the context (WithRemoteAddr)
	Detail     string
}

// Recorder writes audit rows with the clock port's time.
type Recorder struct {
	q     *auditlog.Queries
	clock port.Clock
}

// New creates a Recorder on db (the pool).
func New(db auditlog.DBTX, clock port.Clock) *Recorder {
	return &Recorder{q: auditlog.New(db), clock: clock}
}

// Record appends e. A caller that is rejecting a request logs a returned
// error and still rejects the request.
func (r *Recorder) Record(ctx context.Context, e Entry) error {
	if e.Actor == "" || e.Action == "" || e.Result == "" {
		return errors.New("audit: actor, action and result are required")
	}
	if e.RemoteAddr == "" {
		e.RemoteAddr = RemoteAddrFrom(ctx)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
	defer cancel()
	_, err := r.q.AppendAudit(ctx, auditlog.AppendAuditParams{
		At:         r.clock.Now(),
		Actor:      clean(e.Actor, maxText),
		Action:     clean(e.Action, maxText),
		Target:     clean(e.Target, maxText),
		Result:     clean(e.Result, maxText),
		RemoteAddr: clean(e.RemoteAddr, maxText),
		Detail:     clean(e.Detail, maxDetail),
	})
	if err != nil {
		return fmt.Errorf("audit %s: %w", e.Action, err)
	}
	return nil
}

// Viewed records which admin screen or record an admin looked at (AD-S002).
// target names it by ID only, e.g. "bikes" or "rental:R123". Seeing who a
// person is has its own action, ActionAdminPersonViewed. The remote address
// comes from the context (WithRemoteAddr).
func (r *Recorder) Viewed(ctx context.Context, adminID, target string) error {
	return r.Record(ctx, Entry{Actor: adminID, Action: ActionAdminViewed, Target: target, Result: ResultOK})
}

// Between returns at most limit entries with from <= At < to, oldest first
// (AD-S002: who saw what within the last 72 hours).
func (r *Recorder) Between(ctx context.Context, from, to time.Time, limit int32) ([]Entry, error) {
	rows, err := r.q.ListAuditBetween(ctx, auditlog.ListAuditBetweenParams{FromAt: from, ToAt: to, MaxRows: limit})
	if err != nil {
		return nil, fmt.Errorf("audit list: %w", err)
	}
	return entries(rows), nil
}

func entries(rows []auditlog.AuditLog) []Entry {
	out := make([]Entry, 0, len(rows))
	for _, row := range rows {
		out = append(out, Entry{
			ID: row.ID, At: row.At, Actor: row.Actor, Action: row.Action, Target: row.Target,
			Result: row.Result, RemoteAddr: row.RemoteAddr, Detail: row.Detail,
		})
	}
	return out
}

// ClientAddr returns the address a request came from. Behind the reverse
// proxy the wiring has put the client's address there (wiring/proxy.go). The
// forwarded header itself is never read here: anybody can send one.
func ClientAddr(req *http.Request) string {
	return req.RemoteAddr
}

type remoteAddrKey struct{}

// WithRemoteAddr keeps the request's address for Record calls made with ctx.
func WithRemoteAddr(ctx context.Context, addr string) context.Context {
	return context.WithValue(ctx, remoteAddrKey{}, addr)
}

// RemoteAddrFrom returns the address stored by WithRemoteAddr, or "".
func RemoteAddrFrom(ctx context.Context) string {
	s, _ := ctx.Value(remoteAddrKey{}).(string)
	return s
}

// RemoteAddrMiddleware stores ClientAddr in the request context, so handlers
// that only get a context (for example the admin listener's) can record.
func RemoteAddrMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		next.ServeHTTP(w, req.WithContext(WithRemoteAddr(req.Context(), ClientAddr(req))))
	})
}

// clean replaces control characters (no forged line breaks in exports) and
// cuts s to limit bytes on a rune boundary.
func clean(s string, limit int) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == utf8.RuneError {
			return '?'
		}
		return r
	}, s)
	if len(s) <= limit {
		return s
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}
