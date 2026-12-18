package admin

// 운영자의 일 (8-4단계, F23~F28, api/admin.yaml).
//
// Every view and every change is written to the audit log (AD-S002), except
// the counts of the menu. What shows or searches by personal data (학번·이름)
// is recorded first; when that fails the data is not shown.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"campusmobility/internal/domain/billing"
	"campusmobility/internal/domain/ops"
	"campusmobility/internal/domain/rental"
	"campusmobility/internal/shared/audit"
	"campusmobility/internal/shared/feerule"
)

// Targets of admin.viewed rows, beside bikesTarget and the IDs below.
const (
	rentalsTarget  = "rentals"
	faultsTarget   = "faults"
	paymentsTarget = "payments"
	alertsTarget   = "alerts"
	feeRulesTarget = "fee-rules"
	auditTarget    = "audit"
)

func rentalTarget(id string) string { return "rental:" + id }
func personTarget(id string) string { return "person:" + id }

// refused answers any desk operation with a refusal.
type refused struct {
	status int
	body   Error
}

func (r refused) write(w http.ResponseWriter) error {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(r.status)
	return json.NewEncoder(w).Encode(r.body)
}

func (r refused) VisitAdminAttentionResponse(w http.ResponseWriter) error      { return r.write(w) }
func (r refused) VisitAdminSearchRentalsResponse(w http.ResponseWriter) error  { return r.write(w) }
func (r refused) VisitAdminGetRentalResponse(w http.ResponseWriter) error      { return r.write(w) }
func (r refused) VisitAdminRentalPersonResponse(w http.ResponseWriter) error   { return r.write(w) }
func (r refused) VisitAdminEndRideResponse(w http.ResponseWriter) error        { return r.write(w) }
func (r refused) VisitAdminRetryRefundResponse(w http.ResponseWriter) error    { return r.write(w) }
func (r refused) VisitAdminListFaultsResponse(w http.ResponseWriter) error     { return r.write(w) }
func (r refused) VisitAdminResolveFaultResponse(w http.ResponseWriter) error   { return r.write(w) }
func (r refused) VisitAdminListUnpaidResponse(w http.ResponseWriter) error     { return r.write(w) }
func (r refused) VisitAdminListMismatchesResponse(w http.ResponseWriter) error { return r.write(w) }
func (r refused) VisitAdminCheckMismatchResponse(w http.ResponseWriter) error  { return r.write(w) }
func (r refused) VisitAdminListAlertsResponse(w http.ResponseWriter) error     { return r.write(w) }
func (r refused) VisitAdminFeeRulesResponse(w http.ResponseWriter) error       { return r.write(w) }
func (r refused) VisitAdminListAuditResponse(w http.ResponseWriter) error      { return r.write(w) }

// notLoggedIn answers a request without a valid session.
var notLoggedIn = refused{http.StatusUnauthorized, errorOf(ops.ErrUnauthenticated)}

// badRequest answers what the contract does not allow.
func badRequest(message string) refused {
	return refused{http.StatusBadRequest, Error{Code: "BAD_REQUEST", Message: message}}
}

// statusOf maps the refusals that are not 409 (the state does not allow it).
var statusOf = map[string]int{
	ops.ErrReasonRequired.Code:    http.StatusBadRequest,
	ops.ErrPersonNotFound.Code:    http.StatusNotFound,
	ops.ErrMismatchNotFound.Code:  http.StatusNotFound,
	rental.ErrRentalNotFound.Code: http.StatusNotFound,
	rental.ErrFaultNotFound.Code:  http.StatusNotFound,
}

// refusalOf answers with the refusal in err. Any other error goes on to the
// 500 handler.
func refusalOf(err error) (refused, error) {
	e, ok := ops.AsError(err)
	if !ok {
		return refused{}, err
	}
	status, ok := statusOf[e.Code]
	if !ok {
		status = http.StatusConflict
	}
	return refused{status, errorOf(e)}, nil
}

// viewed records that an administrator looked at something without personal
// data; a failure is logged and the view goes on.
func (s *Server) viewed(ctx context.Context, a ops.Admin, target string) {
	if err := s.Audit.Viewed(ctx, a.ID, target); err != nil {
		s.Log.Error("audit record failed", "action", audit.ActionAdminViewed, "err", err)
	}
}

// changed records what an administrator changed. The detail is read on the
// audit screen (F26): words, in the language of the operators.
func (s *Server) changed(ctx context.Context, a ops.Admin, action, target string, detail ...string) {
	s.record(ctx, audit.Entry{Actor: a.ID, Action: action, Target: target, Result: audit.ResultOK, Detail: strings.Join(detail, " · ")})
}

// personViewed records whose personal data is about to be shown. The caller
// shows nothing when it fails.
func (s *Server) personViewed(ctx context.Context, a ops.Admin, personID, detail string) error {
	return s.Audit.Record(ctx, audit.Entry{
		Actor: a.ID, Action: audit.ActionAdminPersonViewed, Target: personTarget(personID), Result: audit.ResultOK, Detail: detail,
	})
}

// AdminAttention returns the counts for the menu. Only counts: not recorded.
func (s *Server) AdminAttention(ctx context.Context, _ AdminAttentionRequestObject) (AdminAttentionResponseObject, error) {
	if _, ok := adminFrom(ctx); !ok {
		return notLoggedIn, nil
	}
	n, err := s.Ops.Attention(ctx)
	if err != nil {
		return nil, err
	}
	return AdminAttention200JSONResponse{
		OpenFaults: n.OpenFaults, OpenAlerts: n.OpenAlerts, UncheckedMismatches: n.UncheckedMismatches,
		UnpaidRentals: n.UnpaidRentals, FeeRuleProblem: n.FeeRuleProblem,
	}, nil
}

// AdminSearchRentals returns a page of rentals. Searching by 학번·교번 tells
// the administrator what one person did, so it is recorded as a view of that
// person, also when there is nobody.
func (s *Server) AdminSearchRentals(ctx context.Context, req AdminSearchRentalsRequestObject) (AdminSearchRentalsResponseObject, error) {
	a, ok := adminFrom(ctx)
	if !ok {
		return notLoggedIn, nil
	}
	f := rental.Filter{BikeID: trimmed(req.Body.BikeId), Before: trimmed(req.Body.Before)}
	if req.Body.States != nil {
		if slices.ContainsFunc(*req.Body.States, func(st RentalState) bool { return !st.Valid() }) {
			return badRequest("모르는 상태입니다"), nil
		}
		f.States = mapped(*req.Body.States, func(st RentalState) rental.State { return rental.State(st) })
	}
	if loginID := trimmed(req.Body.LoginId); loginID != "" {
		id, err := s.Ops.PersonID(ctx, loginID)
		if errors.Is(err, ops.ErrPersonNotFound) { // "nobody" tells something about a person too
			if err := s.Audit.Record(ctx, audit.Entry{ // without the 학번·교번: it is personal data
				Actor: a.ID, Action: audit.ActionAdminPersonViewed, Result: audit.ResultRejected, Detail: "학번·교번으로 찾음: 이용한 사람 없음",
			}); err != nil {
				return nil, err
			}
		}
		if err != nil {
			return refusalOf(err)
		}
		if err := s.personViewed(ctx, a, id, "학번·교번으로 찾음"); err != nil {
			return nil, err
		}
		f.UserID = id
	} else {
		s.viewed(ctx, a, rentalsTarget)
	}
	rentals, next, err := s.Ops.SearchRentals(ctx, f)
	if err != nil {
		return refusalOf(err)
	}
	return AdminSearchRentals200JSONResponse{Rentals: mapped(rentals, rentalToAPI), Next: optional(next)}, nil
}

// AdminGetRental returns one rental with its ledger. Whose it is stays out.
func (s *Server) AdminGetRental(ctx context.Context, req AdminGetRentalRequestObject) (AdminGetRentalResponseObject, error) {
	a, ok := adminFrom(ctx)
	if !ok {
		return notLoggedIn, nil
	}
	d, err := s.Ops.Rental(ctx, req.RentalId)
	if err != nil {
		return refusalOf(err)
	}
	s.viewed(ctx, a, rentalTarget(d.Rental.ID))
	return AdminGetRental200JSONResponse(detailToAPI(d)), nil
}

// AdminRentalPerson shows who the rider of a rental is, after the view is
// recorded.
func (s *Server) AdminRentalPerson(ctx context.Context, req AdminRentalPersonRequestObject) (AdminRentalPersonResponseObject, error) {
	a, ok := adminFrom(ctx)
	if !ok {
		return notLoggedIn, nil
	}
	d, err := s.Ops.Rental(ctx, req.RentalId)
	if err != nil {
		return refusalOf(err)
	}
	if err := s.personViewed(ctx, a, d.Rental.UserID, rentalTarget(d.Rental.ID)); err != nil {
		return nil, err
	}
	u, erased, err := s.Ops.Person(ctx, d.Rental.UserID)
	if err != nil {
		return refusalOf(err)
	}
	return AdminRentalPerson200JSONResponse{
		Kind: AdminPersonKind(u.Kind), LoginId: optional(u.LoginID), Name: optional(u.Name), Erased: erased,
	}, nil
}

// AdminEndRide ends a ride whose bike cannot be locked.
func (s *Server) AdminEndRide(ctx context.Context, req AdminEndRideRequestObject) (AdminEndRideResponseObject, error) {
	a, ok := adminFrom(ctx)
	if !ok {
		return notLoggedIn, nil
	}
	d, err := s.Ops.EndRide(ctx, a.ID, req.RentalId, req.Body.Reason, req.Body.FaultId)
	if err != nil {
		return refusalOf(err)
	}
	until := "요금: 지금까지"
	if req.Body.FaultId != nil {
		until = fmt.Sprintf("요금: 고장 신고 %d번 시각까지", *req.Body.FaultId)
	}
	s.changed(ctx, a, audit.ActionAdminRideEnded, rentalTarget(d.Rental.ID), d.Rental.BikeID, until, strings.TrimSpace(req.Body.Reason))
	return AdminEndRide200JSONResponse(detailToAPI(d)), nil
}

// AdminRetryRefund starts a stuck card cancel again.
func (s *Server) AdminRetryRefund(ctx context.Context, req AdminRetryRefundRequestObject) (AdminRetryRefundResponseObject, error) {
	a, ok := adminFrom(ctx)
	if !ok {
		return notLoggedIn, nil
	}
	d, err := s.Ops.RetryRefund(ctx, req.RentalId)
	if err != nil {
		return refusalOf(err)
	}
	result := "아직 확인되지 않음"
	if d.Rental.State == rental.Refunded {
		result = "취소됨"
	}
	s.changed(ctx, a, audit.ActionAdminRefundRetried, rentalTarget(d.Rental.ID), result)
	return AdminRetryRefund200JSONResponse(detailToAPI(d)), nil
}

// AdminListFaults returns the fault reports.
func (s *Server) AdminListFaults(ctx context.Context, _ AdminListFaultsRequestObject) (AdminListFaultsResponseObject, error) {
	a, ok := adminFrom(ctx)
	if !ok {
		return notLoggedIn, nil
	}
	open, resolved, err := s.Ops.Faults(ctx)
	if err != nil {
		return nil, err
	}
	s.viewed(ctx, a, faultsTarget)
	return AdminListFaults200JSONResponse{Open: mapped(open, faultToAPI), Resolved: mapped(resolved, faultToAPI)}, nil
}

// AdminResolveFault closes a fault report and cancels the payment when the
// administrator accepts it.
func (s *Server) AdminResolveFault(ctx context.Context, req AdminResolveFaultRequestObject) (AdminResolveFaultResponseObject, error) {
	a, ok := adminFrom(ctx)
	if !ok {
		return notLoggedIn, nil
	}
	if req.Body.Refund == nil { // never taken as "no refund": the decision is final
		return badRequest("결제를 취소할지 정해 주세요"), nil
	}
	refund := *req.Body.Refund
	f, err := s.Ops.ResolveFault(ctx, a.ID, req.FaultId, refund, req.Body.Note)
	if err != nil {
		return refusalOf(err)
	}
	decision := "결제 그대로"
	if refund {
		decision = "결제 취소"
	}
	s.changed(ctx, a, audit.ActionAdminFaultResolved, fmt.Sprintf("fault:%d", f.Report.ID),
		decision, rentalTarget(f.Rental.ID), strings.TrimSpace(req.Body.Note))
	return AdminResolveFault200JSONResponse(faultToAPI(f)), nil
}

// AdminListUnpaid returns the extra fares riders still owe.
func (s *Server) AdminListUnpaid(ctx context.Context, _ AdminListUnpaidRequestObject) (AdminListUnpaidResponseObject, error) {
	a, ok := adminFrom(ctx)
	if !ok {
		return notLoggedIn, nil
	}
	u, err := s.Ops.Unpaid(ctx)
	if err != nil {
		return nil, err
	}
	s.viewed(ctx, a, paymentsTarget)
	return AdminListUnpaid200JSONResponse{Rentals: mapped(u.Rentals, rentalToAPI), Total: u.Total, TotalKrw: u.TotalKRW}, nil
}

// AdminListMismatches returns the disagreements between the PG and the ledger.
func (s *Server) AdminListMismatches(ctx context.Context, _ AdminListMismatchesRequestObject) (AdminListMismatchesResponseObject, error) {
	a, ok := adminFrom(ctx)
	if !ok {
		return notLoggedIn, nil
	}
	open, resolved, err := s.Ops.Mismatches(ctx)
	if err != nil {
		return nil, err
	}
	s.viewed(ctx, a, paymentsTarget)
	return AdminListMismatches200JSONResponse{Open: mapped(open, mismatchToAPI), Resolved: mapped(resolved, mismatchToAPI)}, nil
}

// AdminCheckMismatch notes what an administrator found out about one.
func (s *Server) AdminCheckMismatch(ctx context.Context, req AdminCheckMismatchRequestObject) (AdminCheckMismatchResponseObject, error) {
	a, ok := adminFrom(ctx)
	if !ok {
		return notLoggedIn, nil
	}
	m, err := s.Ops.CheckMismatch(ctx, a.ID, req.MismatchId, req.Body.Reason)
	if err != nil {
		return refusalOf(err)
	}
	s.changed(ctx, a, audit.ActionAdminMismatchChecked, fmt.Sprintf("mismatch:%d", m.ID), m.CheckNote)
	return AdminCheckMismatch200JSONResponse(mismatchToAPI(m)), nil
}

// AdminListAlerts returns the abnormal situations.
func (s *Server) AdminListAlerts(ctx context.Context, _ AdminListAlertsRequestObject) (AdminListAlertsResponseObject, error) {
	a, ok := adminFrom(ctx)
	if !ok {
		return notLoggedIn, nil
	}
	open, resolved, err := s.Ops.Alerts(ctx)
	if err != nil {
		return nil, err
	}
	s.viewed(ctx, a, alertsTarget)
	return AdminListAlerts200JSONResponse{Open: mapped(open, alertToAPI), Resolved: mapped(resolved, alertToAPI)}, nil
}

// AdminFeeRules returns the fee rule in use and what is wrong with the file.
func (s *Server) AdminFeeRules(ctx context.Context, _ AdminFeeRulesRequestObject) (AdminFeeRulesResponseObject, error) {
	a, ok := adminFrom(ctx)
	if !ok {
		return notLoggedIn, nil
	}
	r, err := s.Ops.FeeRules(ctx)
	if err != nil {
		return nil, err
	}
	s.viewed(ctx, a, feeRulesTarget)
	return AdminFeeRules200JSONResponse{
		Current: feeRuleToAPI(r.Current), Problem: optional(r.Problem), Versions: mapped(r.Versions, feeRuleToAPI),
		Errors: mapped(r.Errors, func(e feerule.FileError) FeeRuleError { return FeeRuleError{At: e.At, Message: e.Message} }),
	}, nil
}

// AdminListAudit returns a page of the audit log.
func (s *Server) AdminListAudit(ctx context.Context, req AdminListAuditRequestObject) (AdminListAuditResponseObject, error) {
	a, ok := adminFrom(ctx)
	if !ok {
		return notLoggedIn, nil
	}
	f := audit.Filter{Actor: trimmed(req.Params.Actor), From: req.Params.From, To: req.Params.To}
	if req.Params.Category != nil {
		f.Category = audit.Category(*req.Params.Category)
	}
	if req.Params.Before != nil {
		f.Before = *req.Params.Before
	}
	if !f.Category.Valid() {
		return badRequest("모르는 종류입니다"), nil
	}
	found, next, err := s.Audit.Search(ctx, f)
	if err != nil {
		return nil, err
	}
	s.viewed(ctx, a, auditTarget)
	out := AdminListAudit200JSONResponse{Entries: mapped(found, entryToAPI)}
	if next != 0 {
		out.Next = &next
	}
	return out, nil
}

func detailToAPI(d ops.RentalDetail) AdminRentalDetail {
	return AdminRentalDetail{
		Rental: rentalToAPI(d.Rental), CanEndRide: d.Rental.CanEndRide(), CanRetryRefund: d.Rental.CanRetryRefund(),
		Ledger: mapped(d.Ledger, func(e billing.Entry) LedgerEntry {
			return LedgerEntry{Kind: LedgerEntryKind(e.Kind), AmountKrw: e.AmountKRW, ApprovalNo: optional(e.ApprovalNo), RecordedAt: e.RecordedAt}
		}),
	}
}

func rentalToAPI(r rental.Rental) AdminRental {
	return AdminRental{
		Id: r.ID, BikeId: r.BikeID, State: RentalState(r.State),
		CreatedAt: r.CreatedAt, PaymentDeadline: r.PaymentDeadline, ReservedAt: r.ReservedAt, ReservedUntil: r.ReservedUntil,
		UnlockRequestedAt: r.UnlockAskedAt, StartedAt: r.StartedAt, LockedAt: r.LockedAt, OperatorEndedAt: r.OperatorEndedAt,
		RideMinutes: r.RideMinutes, EndedAt: r.EndedAt, EndReason: optional(AdminRentalEndReason(r.EndReason)),
		PrepayKrw: r.PrepayKRW, CreditUsedKrw: r.CreditUsedKRW, CardKrw: r.CardKRW, CurrentFareKrw: r.CurrentFareKRW,
		FareKrw: r.FareKRW, ExtraKrw: r.ExtraKRW, ExtraPaidAt: r.ExtraPaidAt, ExtraApprovalPending: r.ExtraApprovalAsked != nil,
		CreditedKrw:  r.CreditedKRW,
		RefundReason: optional(AdminRentalRefundReason(r.RefundReason)), RefundRequestedAt: r.RefundAskedAt,
		RefundAttempts: r.RefundAttempts, RefundFailedAt: r.RefundFailedAt, RefundedAt: r.RefundedAt,
		FeeRuleVersion: r.FeeRule.Number, FaultReports: mapped(r.Faults, reportToAPI),
	}
}

func reportToAPI(f rental.FaultReport) AdminFaultReport {
	out := AdminFaultReport{
		Id: f.ID, RentalId: f.RentalID, BikeId: f.BikeID, Kind: FaultKind(f.Kind), Note: optional(f.Note), ReportedAt: f.ReportedAt,
		ResolvedAt: f.ResolvedAt, ResolvedBy: optional(f.ResolvedBy), ResolutionNote: optional(f.ResolutionNote),
	}
	if f.ResolvedAt != nil {
		out.Refunded = &f.Refunded
	}
	return out
}

func faultToAPI(f rental.Fault) AdminFault {
	return AdminFault{
		Report: reportToAPI(f.Report), Rental: rentalToAPI(f.Rental), BikeSuspended: f.BikeSuspended,
		CanResolve: f.CanResolve(), CanRefund: f.CanRefund(),
	}
}

func mismatchToAPI(m billing.PaymentMismatch) Mismatch {
	return Mismatch{
		Id: m.ID, OrderId: m.OrderID, RentalId: optional(m.RentalID), Kind: MismatchKind(m.Kind), PgKrw: m.PGKRW, LedgerKrw: m.LedgerKRW,
		Detail: m.Detail, FirstSeenAt: m.FirstSeenAt, LastSeenAt: m.LastSeenAt, ResolvedAt: m.ResolvedAt,
		CheckedAt: m.CheckedAt, CheckedBy: optional(m.CheckedBy), CheckNote: optional(m.CheckNote),
	}
}

func alertToAPI(a ops.Alert) Alert {
	return Alert{
		Id: a.ID, Kind: AlertKind(a.Kind), RentalId: optional(a.RentalID), BikeId: optional(a.BikeID),
		Detail: a.Detail, DetectedAt: a.DetectedAt, ResolvedAt: a.ResolvedAt,
	}
}

func feeRuleToAPI(v feerule.Version) FeeRuleVersion {
	b := v.Bike
	return FeeRuleVersion{
		Version: v.Number, AppliedAt: v.AppliedAt, BaseMinutes: int(b.Base.Minutes()), BaseKrw: b.BaseKRW,
		UnitMinutes: int(b.Unit.Minutes()), UnitKrw: b.UnitKRW, MaxKrw: b.MaxKRW, HoldMinutes: int(b.Hold.Minutes()),
	}
}

func entryToAPI(e audit.Entry) AuditEntry {
	return AuditEntry{
		Id: e.ID, At: e.At, Actor: e.Actor, Action: e.Action, Target: e.Target,
		Result: AuditEntryResult(e.Result), RemoteAddr: e.RemoteAddr, Detail: e.Detail,
	}
}

// mapped converts a list; an empty one stays a list in JSON, never null.
func mapped[T, U any](in []T, f func(T) U) []U {
	out := make([]U, 0, len(in))
	for _, v := range in {
		out = append(out, f(v))
	}
	return out
}

// optional leaves an empty string out of the JSON.
func optional[T ~string](s T) *T {
	if s == "" {
		return nil
	}
	return &s
}

func trimmed(s *string) string {
	if s == nil {
		return ""
	}
	return strings.TrimSpace(*s)
}
