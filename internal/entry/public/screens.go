package public

// The user screens of step 8-3: history and receipts (F12), credit (F13),
// fault reports (F15), published documents and consent (F16), and the fee
// rule of a new rental (F04).

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	"campusmobility/internal/domain/account"
	"campusmobility/internal/domain/rental"
)

// maxFaultNote is FaultReportRequest.note maxLength, in characters.
const maxFaultNote = 200

// GetFeeRule returns the rule a rental created now is pinned to.
func (s *Server) GetFeeRule(ctx context.Context, _ GetFeeRuleRequestObject) (GetFeeRuleResponseObject, error) {
	v, err := s.Billing.CurrentRule(ctx)
	if err != nil {
		return nil, err
	}
	return GetFeeRule200JSONResponse(feeRuleToAPI(v)), nil
}

// ListRentals returns a page of the person's rentals, the newest first.
func (s *Server) ListRentals(ctx context.Context, req ListRentalsRequestObject) (ListRentalsResponseObject, error) {
	u, ok := userFrom(ctx)
	if !ok {
		return ListRentals401JSONResponse{ProblemJSONResponse(errUnauthenticated)}, nil
	}
	var before string
	if req.Params.Before != nil {
		before = *req.Params.Before
	}
	rentals, next, err := s.Rentals.History(ctx, u.ID, before)
	if err != nil {
		e, _, ok := problem(err)
		if !ok {
			return nil, err
		}
		return ListRentals404JSONResponse(e), nil
	}
	out := ListRentals200JSONResponse{Rentals: make([]Rental, 0, len(rentals))}
	for _, r := range rentals {
		out.Rentals = append(out.Rentals, toAPI(r))
	}
	if next != "" {
		out.NextBefore = &next
	}
	return out, nil
}

// ListCredits returns the person's credit balance and a page of its history.
func (s *Server) ListCredits(ctx context.Context, req ListCreditsRequestObject) (ListCreditsResponseObject, error) {
	u, ok := userFrom(ctx)
	if !ok {
		return ListCredits401JSONResponse{ProblemJSONResponse(errUnauthenticated)}, nil
	}
	var before int64
	if req.Params.Before != nil {
		before = *req.Params.Before
	}
	c, err := s.Billing.Credits(ctx, u.ID, before)
	if err != nil {
		return nil, err
	}
	out := ListCredits200JSONResponse{BalanceKrw: c.BalanceKRW, Entries: make([]CreditEntry, 0, len(c.Entries))}
	for _, e := range c.Entries {
		entry := CreditEntry{
			No: e.No, Kind: Used, AmountKrw: e.AmountKRW, BalanceKrw: e.BalanceKRW, At: e.At, RentalId: e.RentalID, BikeId: e.BikeID,
		}
		if e.Earned {
			entry.Kind = Earned
		}
		if e.Reason != "" {
			reason := CreditEntryReason(e.Reason)
			entry.Reason = &reason
		}
		out.Entries = append(out.Entries, entry)
	}
	if c.Next != 0 {
		out.NextBefore = &c.Next
	}
	return out, nil
}

// ReportFault records a fault of the bike of one of the person's rentals.
// 201 for a new report, 200 for a kind that was reported before.
func (s *Server) ReportFault(ctx context.Context, req ReportFaultRequestObject) (ReportFaultResponseObject, error) {
	u, ok := userFrom(ctx)
	if !ok {
		return ReportFault401JSONResponse(errUnauthenticated), nil
	}
	var note string
	if req.Body.Note != nil {
		note = strings.TrimSpace(*req.Body.Note)
	}
	if msg := badFaultReport(req.Body.Kind, note); msg != "" {
		return ReportFault400JSONResponse{ProblemJSONResponse(badRequest(msg))}, nil
	}
	f, created, err := s.Rentals.ReportFault(ctx, u.ID, req.RentalId, rental.FaultKind(req.Body.Kind), note)
	if err != nil {
		e, status, ok := problem(err)
		if !ok {
			return nil, err
		}
		if status == http.StatusNotFound {
			return ReportFault404JSONResponse(e), nil
		}
		return ReportFault409JSONResponse(e), nil
	}
	if created {
		return ReportFault201JSONResponse(faultToAPI(f)), nil
	}
	return ReportFault200JSONResponse(faultToAPI(f)), nil
}

func badFaultReport(kind FaultKind, note string) string {
	switch {
	case !kind.Valid():
		return "kind: 모르는 고장 종류입니다"
	case utf8.RuneCountInString(note) > maxFaultNote:
		return "note: 200자까지 적을 수 있습니다"
	case strings.ContainsRune(note, 0): // PostgreSQL text cannot hold it
		return "note: 쓸 수 없는 글자가 있습니다"
	case kind == FaultKind(rental.FaultOther) && note == "":
		return "note: 그 밖의 고장은 설명을 적어야 합니다"
	}
	return ""
}

func faultToAPI(f rental.FaultReport) FaultReport {
	out := FaultReport{Kind: FaultKind(f.Kind), ReportedAt: f.ReportedAt, ResolvedAt: f.ResolvedAt}
	if f.Note != "" {
		out.Note = &f.Note
	}
	return out
}

// ListLegalDocuments returns the published documents to anybody.
func (s *Server) ListLegalDocuments(_ context.Context, _ ListLegalDocumentsRequestObject) (ListLegalDocumentsResponseObject, error) {
	docs := s.Accounts.Documents()
	out := ListLegalDocuments200JSONResponse{Documents: make([]LegalDocument, 0, len(docs))}
	for _, d := range docs {
		out.Documents = append(out.Documents, LegalDocument{
			Kind: LegalDocumentKind(d.Kind), Version: d.Version, Title: d.Title, Body: d.Body,
			ConsentRequired: d.ConsentRequired, Draft: d.Draft,
		})
	}
	return out, nil
}

// GiveConsents records which document versions the person agreed to.
func (s *Server) GiveConsents(ctx context.Context, req GiveConsentsRequestObject) (GiveConsentsResponseObject, error) {
	u, ok := userFrom(ctx)
	if !ok {
		return GiveConsents401JSONResponse(errUnauthenticated), nil
	}
	if n := len(req.Body.Documents); n == 0 || n > 10 {
		return GiveConsents400JSONResponse{ProblemJSONResponse(badRequest("documents: 동의한 문서를 1~10개 보내야 합니다"))}, nil
	}
	given := make([]account.DocumentRef, 0, len(req.Body.Documents))
	for _, d := range req.Body.Documents {
		given = append(given, account.DocumentRef{Kind: string(d.Kind), Version: d.Version})
	}
	needed, err := s.Accounts.GiveConsents(ctx, u.ID, given)
	if errors.Is(err, account.ErrDocumentChanged) {
		return GiveConsents409JSONResponse(Error{Code: "DOCUMENT_CHANGED", Message: "문서가 바뀌었습니다. 새 문서를 확인하고 다시 동의해 주세요"}), nil
	}
	if err != nil {
		return nil, err
	}
	return GiveConsents200JSONResponse{Needed: documentKinds(needed)}, nil
}

func documentKinds(kinds []string) []LegalDocumentKind {
	out := make([]LegalDocumentKind, 0, len(kinds))
	for _, k := range kinds {
		out = append(out, LegalDocumentKind(k))
	}
	return out
}

func badRequest(msg string) Error { return Error{Code: "BAD_REQUEST", Message: msg} }
