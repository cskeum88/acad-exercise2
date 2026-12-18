// Package admin is 관리자 리스너 (architecture.md 5.2): the admin API generated
// from api/admin.yaml and the admin screen, served only on the admin port
// (architecture.md 4장 조정 1). It accepts requests only from the allowed
// operator PCs and VPN, checks the phone authenticator app at login and logs
// an administrator out after 30 minutes without requests.
//
// It calls the ops module and the audit log only (architecture.md 5.3 R2). The
// rental and billing packages are imported for the types ops answers with.
package admin

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"campusmobility/internal/domain/ops"
	"campusmobility/internal/shared/audit"
)

// SessionCookie holds the administrator session token. It is sent only to
// the admin API (Path /admin/) and never to another site (SameSite=Strict).
const SessionCookie = "cm_admin"

// Paths named in audit rows.
const (
	loginPath    = "/admin/api/v1/login"
	otpSetupPath = "/admin/api/v1/login/otp-setup"
	logoutPath   = "/admin/api/v1/logout"
	bikesTarget  = "bikes" // admin.viewed target of the bike status list
)

type ctxKey struct{}

// Server implements the generated StrictServerInterface.
type Server struct {
	Ops           *ops.Service
	Audit         *audit.Recorder
	Log           *slog.Logger
	Allow         []netip.Prefix // operator PCs and VPN (ADMIN_ALLOW_CIDRS); empty refuses everyone
	SecureCookies bool           // https only
	Files         fs.FS          // the admin screen (web.AdminFiles); nil serves none
}

var _ StrictServerInterface = (*Server)(nil)

// Handler builds the whole admin listener: allow list first, for every path
// including the screen files, then the cross-site check for unsafe methods,
// then the API (with the session) or the screen.
func (s *Server) Handler() http.Handler {
	strict := NewStrictHandlerWithOptions(s, nil, StrictHTTPServerOptions{
		RequestErrorHandlerFunc: func(w http.ResponseWriter, _ *http.Request, err error) {
			writeError(w, http.StatusBadRequest, "BAD_REQUEST", err.Error())
		},
		ResponseErrorHandlerFunc: func(w http.ResponseWriter, r *http.Request, err error) {
			s.Log.Error("admin api error", "path", r.URL.Path, "err", err)
			writeError(w, http.StatusInternalServerError, "INTERNAL", "잠시 후 다시 시도해 주세요")
		},
	})
	mux := http.NewServeMux()
	HandlerWithOptions(strict, StdHTTPServerOptions{
		BaseRouter:  mux,
		Middlewares: []MiddlewareFunc{s.identify},
		ErrorHandlerFunc: func(w http.ResponseWriter, _ *http.Request, err error) {
			writeError(w, http.StatusBadRequest, "BAD_REQUEST", err.Error())
		},
	})
	// Unknown admin API paths answer in JSON instead of falling back to the screen.
	mux.HandleFunc("/admin/", func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "없는 주소입니다")
	})
	if s.Files != nil {
		mux.Handle("/", StaticHandler(s.Files))
	} else {
		mux.Handle("/", http.NotFoundHandler())
	}
	return s.allowlist(securityHeaders(s.sameOrigin(mux)))
}

// identify attaches the administrator of the session cookie to the context.
// Every request with a valid session counts as activity.
func (s *Server) identify(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(SessionCookie)
		if err != nil || c.Value == "" {
			next.ServeHTTP(w, r)
			return
		}
		a, err := s.Ops.Session(r.Context(), c.Value)
		switch {
		case err == nil:
			r = r.WithContext(context.WithValue(r.Context(), ctxKey{}, a))
		case errors.Is(err, ops.ErrUnauthenticated):
			// Idle for 30 minutes, past 12 hours, logged out or forged.
			// Recorded once: the dead cookie is dropped.
			s.record(r.Context(), audit.Entry{
				Actor: audit.ActorAnonymous, Action: audit.ActionSessionRejected, Target: r.URL.Path,
				Result: audit.ResultRejected, Detail: "unknown or expired admin session",
			})
			w.Header().Add("Set-Cookie", s.cookie("", true))
		default:
			s.Log.Error("admin session lookup", "err", err)
		}
		next.ServeHTTP(w, r)
	})
}

func adminFrom(ctx context.Context) (ops.Admin, bool) {
	a, ok := ctx.Value(ctxKey{}).(ops.Admin)
	return a, ok
}

// AdminLoginOptions tells the login screen whether it needs the authenticator code.
func (s *Server) AdminLoginOptions(_ context.Context, _ AdminLoginOptionsRequestObject) (AdminLoginOptionsResponseObject, error) {
	if s.Ops.MockAuthenticator() {
		return AdminLoginOptions200JSONResponse{Authenticator: Mock}, nil
	}
	return AdminLoginOptions200JSONResponse{Authenticator: App}, nil
}

// AdminLogin checks ID, password and authenticator code. An administrator
// without an authenticator app gets the enrollment (202) instead of a session.
func (s *Server) AdminLogin(ctx context.Context, req AdminLoginRequestObject) (AdminLoginResponseObject, error) {
	otp := ""
	if req.Body.Otp != nil {
		otp = *req.Body.Otp
	}
	res, err := s.Ops.Login(ctx, req.Body.AdminId, req.Body.Password, otp)
	var le *ops.LoginError
	if errors.As(err, &le) {
		actor := le.AdminID
		if actor == "" {
			// An unknown ID is not recorded: people type passwords into the ID field.
			actor = audit.ActorAnonymous
		}
		s.record(ctx, audit.Entry{
			Actor: actor, Action: audit.ActionAdminLoginRejected, Target: loginPath,
			Result: audit.ResultRejected, Detail: le.Detail(),
		})
		if le.Err == ops.ErrLoginLocked {
			return AdminLogin429JSONResponse(errorOf(le.Err)), nil
		}
		return AdminLogin401JSONResponse{ErrorJSONResponse(errorOf(le.Err))}, nil
	}
	if err != nil {
		return nil, err
	}
	if res.Setup != nil {
		s.record(ctx, audit.Entry{
			Actor: res.Admin.ID, Action: audit.ActionAdminOTPSetupIssued, Target: loginPath, Result: audit.ResultOK,
		})
		return AdminLogin202JSONResponse{SetupToken: res.Setup.Token, OtpauthUri: res.Setup.URI, Secret: res.Setup.Secret}, nil
	}
	s.record(ctx, audit.Entry{Actor: res.Admin.ID, Action: audit.ActionAdminLoginOK, Target: loginPath, Result: audit.ResultOK})
	cookie := s.cookie(res.Token, false)
	return AdminLogin200JSONResponse{Body: s.toAPI(res.Admin), Headers: AdminLogin200ResponseHeaders{SetCookie: &cookie}}, nil
}

// AdminOtpSetup finishes the authenticator app enrollment and logs in.
func (s *Server) AdminOtpSetup(ctx context.Context, req AdminOtpSetupRequestObject) (AdminOtpSetupResponseObject, error) {
	a, token, err := s.Ops.ConfirmSetup(ctx, req.Body.SetupToken, req.Body.Otp)
	if errors.Is(err, ops.ErrOtpSetupFailed) {
		actor := a.ID
		if actor == "" {
			actor = audit.ActorAnonymous
		}
		s.record(ctx, audit.Entry{
			Actor: actor, Action: audit.ActionAdminLoginRejected, Target: otpSetupPath,
			Result: audit.ResultRejected, Detail: ops.FailOTP,
		})
		return AdminOtpSetup401JSONResponse{ErrorJSONResponse(errorOf(ops.ErrOtpSetupFailed))}, nil
	}
	if err != nil {
		return nil, err
	}
	s.record(ctx, audit.Entry{Actor: a.ID, Action: audit.ActionAdminOTPEnrolled, Target: otpSetupPath, Result: audit.ResultOK})
	cookie := s.cookie(token, false)
	return AdminOtpSetup200JSONResponse{Body: s.toAPI(a), Headers: AdminOtpSetup200ResponseHeaders{SetCookie: &cookie}}, nil
}

// AdminLogout deletes the session and the cookie.
func (s *Server) AdminLogout(ctx context.Context, req AdminLogoutRequestObject) (AdminLogoutResponseObject, error) {
	if a, ok := adminFrom(ctx); ok {
		s.record(ctx, audit.Entry{Actor: a.ID, Action: audit.ActionAdminLogout, Target: logoutPath, Result: audit.ResultOK})
	}
	if req.Params.CmAdmin != nil {
		if err := s.Ops.Logout(ctx, *req.Params.CmAdmin); err != nil {
			return nil, err
		}
	}
	cookie := s.cookie("", true)
	return AdminLogout204Response{Headers: AdminLogout204ResponseHeaders{SetCookie: &cookie}}, nil
}

// AdminMe returns the logged-in administrator.
func (s *Server) AdminMe(ctx context.Context, _ AdminMeRequestObject) (AdminMeResponseObject, error) {
	a, ok := adminFrom(ctx)
	if !ok {
		return AdminMe401JSONResponse{ErrorJSONResponse(errorOf(ops.ErrUnauthenticated))}, nil
	}
	return AdminMe200JSONResponse(s.toAPI(a)), nil
}

// AdminListBikes returns the bike status view. Every view is recorded (AD-S002).
func (s *Server) AdminListBikes(ctx context.Context, _ AdminListBikesRequestObject) (AdminListBikesResponseObject, error) {
	a, ok := adminFrom(ctx)
	if !ok {
		return AdminListBikes401JSONResponse{ErrorJSONResponse(errorOf(ops.ErrUnauthenticated))}, nil
	}
	bikes, asOf, err := s.Ops.Bikes(ctx)
	if err != nil {
		return nil, err
	}
	s.viewed(ctx, a, bikesTarget)
	return AdminListBikes200JSONResponse{AsOf: asOf, Bikes: mapped(bikes, bikeToAPI)}, nil
}

// AdminSuspendBike stops new reservations of a bike. Rentals in progress go on.
func (s *Server) AdminSuspendBike(ctx context.Context, req AdminSuspendBikeRequestObject) (AdminSuspendBikeResponseObject, error) {
	a, ok := adminFrom(ctx)
	if !ok {
		return AdminSuspendBike401JSONResponse(errorOf(ops.ErrUnauthenticated)), nil
	}
	b, err := s.Ops.Suspend(ctx, a.ID, req.BikeId, req.Body.Reason)
	if e, ok := ops.AsError(err); ok {
		if e == ops.ErrBikeNotFound {
			return AdminSuspendBike404JSONResponse(errorOf(e)), nil
		}
		return AdminSuspendBike400JSONResponse{ErrorJSONResponse(errorOf(e))}, nil
	}
	if err != nil {
		return nil, err
	}
	s.record(ctx, audit.Entry{
		Actor: a.ID, Action: audit.ActionAdminBikeSuspended, Target: b.ID,
		Result: audit.ResultOK, Detail: strings.TrimSpace(req.Body.Reason),
	})
	return AdminSuspendBike200JSONResponse(bikeToAPI(b)), nil
}

// AdminResumeBike takes a bike back into service.
func (s *Server) AdminResumeBike(ctx context.Context, req AdminResumeBikeRequestObject) (AdminResumeBikeResponseObject, error) {
	a, ok := adminFrom(ctx)
	if !ok {
		return AdminResumeBike401JSONResponse(errorOf(ops.ErrUnauthenticated)), nil
	}
	b, err := s.Ops.Resume(ctx, req.BikeId, req.Body.Reason)
	if e, ok := ops.AsError(err); ok {
		if e == ops.ErrBikeNotFound {
			return AdminResumeBike404JSONResponse(errorOf(e)), nil
		}
		return AdminResumeBike400JSONResponse{ErrorJSONResponse(errorOf(e))}, nil
	}
	if err != nil {
		return nil, err
	}
	s.record(ctx, audit.Entry{
		Actor: a.ID, Action: audit.ActionAdminBikeResumed, Target: b.ID,
		Result: audit.ResultOK, Detail: strings.TrimSpace(req.Body.Reason),
	})
	return AdminResumeBike200JSONResponse(bikeToAPI(b)), nil
}

func (s *Server) toAPI(a ops.Admin) Admin {
	return Admin{AdminId: a.ID, Name: a.Name, IdleTimeoutSeconds: int(s.Ops.IdleTimeout() / time.Second)}
}

func bikeToAPI(b ops.Bike) AdminBike {
	return AdminBike{
		Id: b.ID, Name: b.Name, MapX: b.MapX, MapY: b.MapY, BatteryPercent: b.BatteryPercent,
		BatteryLow: b.BatteryLow, OpenFaults: mapped(b.OpenFaults, func(k string) FaultKind { return FaultKind(k) }),
		OutsideCampus: b.OutsideCampus, Status: AdminBikeStatus(b.Status), Suspended: b.Suspended,
		SuspendedReason: b.SuspendedReason, SuspendedAt: b.SuspendedAt, SuspendedBy: b.SuspendedBy,
	}
}

func errorOf(e *ops.Error) Error { return Error{Code: e.Code, Message: e.Message} }

// cookie builds the session Set-Cookie value. It lasts as long as the
// browser; the server ends the session after 30 idle minutes or 12 hours.
func (s *Server) cookie(value string, remove bool) string {
	c := &http.Cookie{
		Name: SessionCookie, Value: value, Path: "/admin/",
		HttpOnly: true, Secure: s.SecureCookies, SameSite: http.SameSiteStrictMode,
	}
	if remove {
		c.MaxAge = -1
	}
	return c.String()
}

// record writes e; a failure is logged and the request goes on.
func (s *Server) record(ctx context.Context, e audit.Entry) {
	if err := s.Audit.Record(ctx, e); err != nil {
		s.Log.Error("audit record failed", "action", e.Action, "err", err)
	}
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(Error{Code: code, Message: msg})
}
