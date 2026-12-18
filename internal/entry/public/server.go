// Package public is 공개 리스너: the user API generated from api/openapi.yaml.
// It calls domain modules only (architecture.md 5.3 R2) and never the ops module (R3).
package public

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"campusmobility/internal/domain/account"
	"campusmobility/internal/domain/billing"
	"campusmobility/internal/domain/discovery"
	"campusmobility/internal/domain/rental"
	"campusmobility/internal/shared/audit"
	"campusmobility/internal/shared/feerule"
)

// DevUserHeader carries a 학번·교번 in automated tests only (AllowDevHeader);
// the account module maps it to the person id. Browsers log in with the
// school and carry the session cookie.
const DevUserHeader = "X-Dev-User"

// Cookie names.
const (
	SessionCookie   = "cm_session"
	AuthStateCookie = "cm_auth_state"
)

type ctxKey struct{}

// Server implements the generated StrictServerInterface.
type Server struct {
	Rentals        *rental.Service
	Discovery      *discovery.Service
	Accounts       *account.Service
	Billing        *billing.Service // credit balance
	Audit          *audit.Recorder  // rejected logins and sessions (R2 exception)
	Log            *slog.Logger
	AllowDevHeader bool          // tests only: trust X-Dev-User
	SecureCookies  bool          // https only (PUBLIC_BASE_URL starts with https)
	SessionTTL     time.Duration // cookie lifetime, same as the stored session
	MockDevice     bool          // the manufacturer is the mock: the screen may show its "모의:" buttons

	Healthy func(context.Context) bool // can the app serve people now (GET /healthz)
}

var _ StrictServerInterface = (*Server)(nil)

// Handler builds the HTTP handler for /api/v1/..., /auth/... and /healthz.
func (s *Server) Handler() http.Handler {
	strict := NewStrictHandlerWithOptions(s, []StrictMiddlewareFunc{withClientAddr, requireLogin}, StrictHTTPServerOptions{
		RequestErrorHandlerFunc: func(w http.ResponseWriter, _ *http.Request, err error) {
			writeProblem(w, http.StatusBadRequest, "BAD_REQUEST", err.Error())
		},
		ResponseErrorHandlerFunc: func(w http.ResponseWriter, r *http.Request, err error) {
			s.Log.Error("api error", "path", r.URL.Path, "err", err)
			writeProblem(w, http.StatusInternalServerError, "INTERNAL", "잠시 후 다시 시도해 주세요")
		},
	})
	return HandlerWithOptions(strict, StdHTTPServerOptions{
		Middlewares: []MiddlewareFunc{s.identify, cacheHeaders},
		ErrorHandlerFunc: func(w http.ResponseWriter, _ *http.Request, err error) {
			writeProblem(w, http.StatusBadRequest, "BAD_REQUEST", err.Error())
		},
	})
}

// identify attaches the user of the login-session cookie to the context. The
// health check is anonymous: no cookie on it may cost a database lookup, or
// wait for a database that does not answer.
func (s *Server) identify(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == healthPath {
			next.ServeHTTP(w, r)
			return
		}
		if c, err := r.Cookie(SessionCookie); err == nil {
			u, err := s.Accounts.Session(r.Context(), c.Value)
			if err == nil {
				r = r.WithContext(context.WithValue(r.Context(), ctxKey{}, u))
			} else if !errors.Is(err, account.ErrUnauthenticated) {
				s.Log.Error("session lookup", "err", err)
			} else {
				s.sessionRejected(r, c.Value)
				// Drop the dead cookie so one stale session is recorded once,
				// not on every request until the person logs in again.
				w.Header().Add("Set-Cookie", s.cookie(SessionCookie, "", -1, "/"))
			}
		} else if id := r.Header.Get(DevUserHeader); id != "" && s.AllowDevHeader {
			if u, err := s.Accounts.DevLogin(r.Context(), id); err == nil {
				r = r.WithContext(context.WithValue(r.Context(), ctxKey{}, u))
			} else {
				s.Log.Error("dev user", "err", err)
			}
		}
		next.ServeHTTP(w, r)
	})
}

// Login sends the browser to the school login with a fresh state value.
func (s *Server) Login(_ context.Context, _ LoginRequestObject) (LoginResponseObject, error) {
	state := account.NewToken()
	loc := s.Accounts.LoginURL(state, "/auth/callback")
	cookie := s.cookie(AuthStateCookie, state, 10*time.Minute, "/auth/")
	return Login302Response{Headers: Login302ResponseHeaders{Location: &loc, SetCookie: &cookie}}, nil
}

// LoginCallback checks the state value and creates the login session.
func (s *Server) LoginCallback(ctx context.Context, req LoginCallbackRequestObject) (LoginCallbackResponseObject, error) {
	failed := "/?login=failed"
	p := req.Params
	if p.CmAuthState == nil || p.State == "" || subtle.ConstantTimeCompare([]byte(*p.CmAuthState), []byte(p.State)) != 1 {
		s.loginRejected(ctx, "state mismatch")
		return LoginCallback302Response{Headers: LoginCallback302ResponseHeaders{Location: &failed}}, nil
	}
	token, _, err := s.Accounts.Login(ctx, p.Code)
	var locked *account.LockedError
	if errors.As(err, &locked) { // the login-attempt limit, even with a valid code
		s.loginRejected(ctx, detailLocked+" until "+locked.Until.Format(time.RFC3339))
		return LoginCallback302Response{Headers: LoginCallback302ResponseHeaders{Location: &failed}}, nil
	}
	if errors.Is(err, account.ErrUnauthenticated) {
		s.loginRejected(ctx, "code rejected")
		return LoginCallback302Response{Headers: LoginCallback302ResponseHeaders{Location: &failed}}, nil
	}
	if err != nil {
		return nil, err
	}
	home := "/"
	cookie := s.cookie(SessionCookie, token, s.SessionTTL, "/")
	return LoginCallback302Response{Headers: LoginCallback302ResponseHeaders{Location: &home, SetCookie: &cookie}}, nil
}

// Logout deletes the session and the cookie.
func (s *Server) Logout(ctx context.Context, req LogoutRequestObject) (LogoutResponseObject, error) {
	if req.Params.CmSession != nil {
		if err := s.Accounts.Logout(ctx, *req.Params.CmSession); err != nil {
			return nil, err
		}
	}
	cookie := s.cookie(SessionCookie, "", -1, "/")
	return Logout204Response{Headers: Logout204ResponseHeaders{SetCookie: &cookie}}, nil
}

// GetMe returns the logged-in person: the 학번·교번 they know as userId,
// their credit balance and the documents they have not agreed to yet. The
// internal person id never leaves the server.
func (s *Server) GetMe(ctx context.Context, _ GetMeRequestObject) (GetMeResponseObject, error) {
	u, ok := userFrom(ctx)
	if !ok {
		return GetMe401JSONResponse{ProblemJSONResponse(errUnauthenticated)}, nil
	}
	balance, err := s.Billing.CreditBalance(ctx, u.ID)
	if err != nil {
		return nil, err
	}
	needed, err := s.Accounts.ConsentsNeeded(ctx, u.ID)
	if err != nil {
		return nil, err
	}
	return GetMe200JSONResponse{
		UserId: u.LoginID, Name: u.Name, CreditBalanceKrw: balance, MockDevice: s.MockDevice, ConsentsNeeded: documentKinds(needed),
	}, nil
}

// CancelRental cancels a reservation; what was paid becomes credit (F08).
func (s *Server) CancelRental(ctx context.Context, req CancelRentalRequestObject) (CancelRentalResponseObject, error) {
	u, ok := userFrom(ctx)
	if !ok {
		return CancelRental401JSONResponse{ProblemJSONResponse(errUnauthenticated)}, nil
	}
	r, err := s.Rentals.Cancel(ctx, u.ID, req.RentalId)
	if err != nil {
		e, status, ok := problem(err)
		if !ok {
			return nil, err
		}
		if status == http.StatusNotFound {
			return CancelRental404JSONResponse(e), nil
		}
		return CancelRental409JSONResponse(e), nil
	}
	return CancelRental200JSONResponse(toAPI(r)), nil
}

// GetRental returns one of the user's rentals (the receipt after the return).
func (s *Server) GetRental(ctx context.Context, req GetRentalRequestObject) (GetRentalResponseObject, error) {
	u, ok := userFrom(ctx)
	if !ok {
		return GetRental401JSONResponse{ProblemJSONResponse(errUnauthenticated)}, nil
	}
	r, err := s.Rentals.Get(ctx, u.ID, req.RentalId)
	if err != nil {
		e, _, ok := problem(err)
		if !ok {
			return nil, err
		}
		return GetRental404JSONResponse(e), nil
	}
	return GetRental200JSONResponse(toAPI(r)), nil
}

// cookie builds a Set-Cookie value. maxAge < 0 deletes the cookie.
func (s *Server) cookie(name, value string, maxAge time.Duration, path string) string {
	c := &http.Cookie{Name: name, Value: value, Path: path, HttpOnly: true, Secure: s.SecureCookies, SameSite: http.SameSiteLaxMode}
	if maxAge < 0 {
		c.MaxAge = -1
	} else {
		c.MaxAge = int(maxAge / time.Second)
	}
	return c.String()
}

// cacheHeaders lets browsers revalidate the shared list with ETag and keeps
// personal responses out of caches.
func cacheHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/bikes" {
			w.Header().Set("Cache-Control", "no-cache")
		} else {
			w.Header().Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}

// publicOperations answer without a login: the shared bike list (AD-P001),
// the fee rule, the published documents, the login itself and the health
// check. Every other operation needs a logged-in person.
var publicOperations = map[string]bool{
	"ListBikes":          true,
	"GetFeeRule":         true,
	"ListLegalDocuments": true,
	"Login":              true,
	"LoginCallback":      true,
	"Logout":             true,
	"GetHealth":          true,
}

// requireLogin answers 401 UNAUTHENTICATED to every operation outside
// publicOperations when the request has no logged-in person (no session
// cookie, or one that is forged or expired). "로그인 없이는 예약 불가" (step 5)
// then holds for operations added later too; the handlers still check.
func requireLogin(f StrictHandlerFunc, operationID string) StrictHandlerFunc {
	if publicOperations[operationID] {
		return f
	}
	return func(ctx context.Context, w http.ResponseWriter, r *http.Request, req any) (any, error) {
		if _, ok := userFrom(ctx); !ok {
			writeProblem(w, http.StatusUnauthorized, errUnauthenticated.Code, errUnauthenticated.Message)
			return nil, nil // answered: the generated handler writes nothing more
		}
		return f(ctx, w, r, req)
	}
}

func userFrom(ctx context.Context) (account.User, bool) {
	u, ok := ctx.Value(ctxKey{}).(account.User)
	return u, ok
}

var errUnauthenticated = Error{Code: "UNAUTHENTICATED", Message: "로그인이 필요합니다"}

// ListBikes returns the shared in-memory list and whether new reservations
// are taken now. Neither asks the DB or the outside (AD-P001).
func (s *Server) ListBikes(_ context.Context, req ListBikesRequestObject) (ListBikesResponseObject, error) {
	snap, paused := s.Discovery.Snapshot(), s.Rentals.ReservationsPaused()
	etag := snap.ETag
	if paused {
		etag = strings.TrimSuffix(etag, `"`) + `-paused"`
	}
	if req.Params.IfNoneMatch != nil && *req.Params.IfNoneMatch == etag {
		return ListBikes304Response{}, nil
	}
	bikes := make([]Bike, 0, len(snap.Bikes))
	for _, b := range snap.Bikes {
		bikes = append(bikes, Bike{
			Id: b.ID, Name: b.Name, MapX: b.MapX, MapY: b.MapY,
			BatteryPercent: b.BatteryPercent, Available: b.Available,
		})
	}
	return ListBikes200JSONResponse{
		Body:    BikeList{Version: snap.Version, Bikes: bikes, ReservationsPaused: paused},
		Headers: ListBikes200ResponseHeaders{ETag: &etag},
	}, nil
}

// CreateRental reserves a bike.
func (s *Server) CreateRental(ctx context.Context, req CreateRentalRequestObject) (CreateRentalResponseObject, error) {
	u, ok := userFrom(ctx)
	if !ok {
		return CreateRental401JSONResponse{ProblemJSONResponse(errUnauthenticated)}, nil
	}
	r, err := s.Rentals.Reserve(ctx, u.ID, req.Body.BikeId)
	if err != nil {
		e, status, ok := problem(err)
		if !ok {
			return nil, err
		}
		switch status {
		case http.StatusNotFound:
			return CreateRental404JSONResponse(e), nil
		case http.StatusForbidden:
			return CreateRental403JSONResponse(e), nil
		case http.StatusServiceUnavailable:
			return CreateRental503JSONResponse(e), nil
		default:
			return CreateRental409JSONResponse(e), nil
		}
	}
	return CreateRental201JSONResponse(toAPI(r)), nil
}

// GetCurrentRental returns the user's rental in progress.
func (s *Server) GetCurrentRental(ctx context.Context, _ GetCurrentRentalRequestObject) (GetCurrentRentalResponseObject, error) {
	u, ok := userFrom(ctx)
	if !ok {
		return GetCurrentRental401JSONResponse{ProblemJSONResponse(errUnauthenticated)}, nil
	}
	r, found, err := s.Rentals.Current(ctx, u.ID)
	if err != nil {
		return nil, err
	}
	if !found {
		return GetCurrentRental204Response{}, nil
	}
	return GetCurrentRental200JSONResponse(toAPI(r)), nil
}

// ConfirmPayment passes the card authentication result.
func (s *Server) ConfirmPayment(ctx context.Context, req ConfirmPaymentRequestObject) (ConfirmPaymentResponseObject, error) {
	u, ok := userFrom(ctx)
	if !ok {
		return ConfirmPayment401JSONResponse{ProblemJSONResponse(errUnauthenticated)}, nil
	}
	r, err := s.Rentals.ConfirmPayment(ctx, u.ID, req.RentalId, req.Body.AuthToken)
	if err != nil {
		e, status, ok := problem(err)
		if !ok {
			return nil, err
		}
		switch status {
		case http.StatusPaymentRequired:
			return ConfirmPayment402JSONResponse(e), nil
		case http.StatusNotFound:
			return ConfirmPayment404JSONResponse(e), nil
		case http.StatusGone:
			return ConfirmPayment410JSONResponse(e), nil
		default:
			return ConfirmPayment409JSONResponse(e), nil
		}
	}
	if r.State == rental.PaymentPending {
		return ConfirmPayment202JSONResponse(toAPI(r)), nil
	}
	return ConfirmPayment200JSONResponse(toAPI(r)), nil
}

// PayExtraFare pays the extra fare of a due rental by card (step 3). 200 when
// settled, 202 while the approval result is unknown (the job settles it).
func (s *Server) PayExtraFare(ctx context.Context, req PayExtraFareRequestObject) (PayExtraFareResponseObject, error) {
	u, ok := userFrom(ctx)
	if !ok {
		return PayExtraFare401JSONResponse{ProblemJSONResponse(errUnauthenticated)}, nil
	}
	r, err := s.Rentals.PayExtraFare(ctx, u.ID, req.RentalId, req.Body.AuthToken)
	if err != nil {
		e, status, ok := problem(err)
		if !ok {
			return nil, err
		}
		switch status {
		case http.StatusPaymentRequired:
			return PayExtraFare402JSONResponse(e), nil
		case http.StatusNotFound:
			return PayExtraFare404JSONResponse(e), nil
		case http.StatusServiceUnavailable:
			return PayExtraFare503JSONResponse(e), nil
		default:
			return PayExtraFare409JSONResponse(e), nil
		}
	}
	if r.State == rental.Due {
		return PayExtraFare202JSONResponse(toAPI(r)), nil
	}
	return PayExtraFare200JSONResponse(toAPI(r)), nil
}

// RequestUnlock is the QR scan.
func (s *Server) RequestUnlock(ctx context.Context, req RequestUnlockRequestObject) (RequestUnlockResponseObject, error) {
	u, ok := userFrom(ctx)
	if !ok {
		return RequestUnlock401JSONResponse{ProblemJSONResponse(errUnauthenticated)}, nil
	}
	r, err := s.Rentals.RequestUnlock(ctx, u.ID, req.RentalId, req.Body.BikeId)
	if err != nil {
		e, status, ok := problem(err)
		if !ok {
			return nil, err
		}
		if status == http.StatusNotFound {
			return RequestUnlock404JSONResponse(e), nil
		}
		return RequestUnlock409JSONResponse(e), nil
	}
	return RequestUnlock202JSONResponse(toAPI(r)), nil
}

// statusOf maps rejection codes to HTTP statuses.
var statusOf = map[string]int{
	rental.ErrBikeNotFound.Code:       http.StatusNotFound,
	rental.ErrRentalNotFound.Code:     http.StatusNotFound,
	rental.ErrBikeUnavailable.Code:    http.StatusForbidden,
	rental.ErrOutsideHours.Code:       http.StatusForbidden,
	rental.ErrConsentRequired.Code:    http.StatusForbidden,
	rental.ErrUnpaidFare.Code:         http.StatusConflict,
	rental.ErrReserveCooldown.Code:    http.StatusConflict,
	rental.ErrReservationExpired.Code: http.StatusConflict,
	rental.ErrPaymentInProgress.Code:  http.StatusConflict,
	rental.ErrBikeTaken.Code:          http.StatusConflict,
	rental.ErrAlreadyRenting.Code:     http.StatusConflict,
	rental.ErrInvalidState.Code:       http.StatusConflict,
	rental.ErrWrongBike.Code:          http.StatusConflict,
	rental.ErrNoExtraFare.Code:        http.StatusConflict,
	rental.ErrFaultReportClosed.Code:  http.StatusConflict,
	rental.ErrPaymentDeadline.Code:    http.StatusGone,
	rental.ErrPaymentDeclined.Code:    http.StatusPaymentRequired,
	rental.ErrPaymentUnavailable.Code: http.StatusServiceUnavailable,
	rental.ErrReservationsPaused.Code: http.StatusServiceUnavailable,
}

func problem(err error) (Error, int, bool) {
	e, ok := rental.AsError(err)
	if !ok {
		return Error{}, 0, false
	}
	status, ok := statusOf[e.Code]
	if !ok {
		status = http.StatusConflict
	}
	return Error{Code: e.Code, Message: e.Message, RetryAt: e.RetryAt}, status, true
}

func toAPI(r rental.Rental) Rental {
	out := Rental{
		Id:              r.ID,
		BikeId:          r.BikeID,
		State:           RentalState(r.State),
		CreatedAt:       r.CreatedAt,
		PrepayKrw:       r.PrepayKRW,
		CreditUsedKrw:   &r.CreditUsedKRW,
		CardKrw:         &r.CardKRW,
		PaymentDeadline: r.PaymentDeadline,
		ReservedUntil:   r.ReservedUntil,
		StartedAt:       r.StartedAt,
		LockedAt:        r.LockedAt,
		RideMinutes:     r.RideMinutes,
		FareKrw:         r.FareKRW,
		ExtraKrw:        r.ExtraKRW,
		CurrentFareKrw:  r.CurrentFareKRW,
		EndedAt:         r.EndedAt,
		CreditedKrw:     r.CreditedKRW,
		FeeRule:         feeRuleToAPI(r.FeeRule),
	}
	if r.EndReason != "" {
		reason := RentalEndReason(r.EndReason)
		out.EndReason = &reason
	}
	if r.OperatorEndedAt != nil {
		ended := true
		out.EndedByOperator = &ended
	}
	if r.Checkout != nil {
		out.Checkout = &Checkout{OrderId: r.Checkout.OrderID, AmountKrw: r.Checkout.AmountKRW, Token: r.Checkout.Token}
	}
	if r.ExtraCheckout != nil {
		c := r.ExtraCheckout
		out.ExtraCheckout = &Checkout{OrderId: c.OrderID, AmountKrw: c.AmountKRW, Token: c.Token}
	}
	out.ExtraPaidAt = r.ExtraPaidAt
	if r.RefundReason != "" {
		reason, delayed := RentalRefundReason(r.RefundReason), r.State == rental.Refunding && r.RefundFailedAt != nil
		out.RefundReason, out.RefundDelayed, out.RefundedAt = &reason, &delayed, r.RefundedAt
	}
	if len(r.Faults) > 0 {
		reports := make([]FaultReport, 0, len(r.Faults))
		for _, f := range r.Faults {
			reports = append(reports, faultToAPI(f))
		}
		out.FaultReports = &reports
	}
	return out
}

// feeRuleToAPI shows a fee rule version: the one pinned to a rental, for the
// receipt's fare explanation, or the current one.
func feeRuleToAPI(v feerule.Version) FeeRule {
	b := v.Bike
	return FeeRule{
		Version:     v.Number,
		BaseMinutes: int(b.Base / time.Minute),
		BaseKrw:     b.BaseKRW,
		UnitMinutes: int(b.Unit / time.Minute),
		UnitKrw:     b.UnitKRW,
		MaxKrw:      b.MaxKRW,
		HoldMinutes: int(b.Hold / time.Minute),
	}
}

func writeProblem(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(Error{Code: code, Message: msg})
}
