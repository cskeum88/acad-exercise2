package audit

// 감사 기록 조회 (8-4단계, F26, AD-S002)

import (
	"context"
	"fmt"
	"time"

	"campusmobility/internal/shared/store/auditlog"
)

// SearchPage is how many entries Search returns at a time.
const SearchPage = 100

// Category groups entries by the question an operator asks.
type Category string

const (
	All      Category = "all"
	Personal Category = "personal" // who looked at whose personal data
	Changes  Category = "changes"  // what operators changed
	Rejected Category = "rejected" // refused requests of riders, notifications and operators
	Access   Category = "access"   // operators logging in and out, and server starts
)

// actionsOf lists the actions of a category; a nil list means every action.
var actionsOf = map[Category][]string{
	All:      nil,
	Rejected: nil, // by result
	Personal: {ActionAdminPersonViewed},
	Changes: {
		ActionAdminBikeSuspended, ActionAdminBikeResumed, ActionAdminRideEnded,
		ActionAdminFaultResolved, ActionAdminRefundRetried, ActionAdminMismatchChecked,
		ActionAdminAccountAdded, ActionAdminAccountDisabled, ActionAdminAccountEnabled, ActionAdminPasswordReset, ActionAdminOTPReset,
	},
	Access: {
		ActionAdminLoginOK, ActionAdminLoginRejected, ActionAdminOTPSetupIssued, ActionAdminOTPEnrolled,
		ActionAdminLogout, ActionServerStarted,
	},
}

// Filter narrows Search. Empty fields do not narrow.
type Filter struct {
	Category Category
	Actor    string
	From, To *time.Time // From <= At < To
	Before   int64      // the last entry of the previous page
}

// Valid reports whether the category is known; empty means All.
func (c Category) Valid() bool {
	_, ok := actionsOf[c]
	return ok || c == ""
}

// Search returns the newest entries first. next is the Before of the next
// page, 0 when there is none.
func (r *Recorder) Search(ctx context.Context, f Filter) (found []Entry, next int64, err error) {
	if !f.Category.Valid() {
		return nil, 0, fmt.Errorf("audit: unknown category %q", f.Category)
	}
	p := auditlog.SearchAuditParams{FromAt: f.From, ToAt: f.To, Actions: actionsOf[f.Category], MaxRows: SearchPage + 1}
	if f.Category == Rejected {
		rejected := ResultRejected
		p.Result = &rejected
	}
	if f.Actor != "" {
		p.Actor = &f.Actor
	}
	if f.Before > 0 {
		p.Before = &f.Before
	}
	rows, err := r.q.SearchAudit(ctx, p)
	if err != nil {
		return nil, 0, fmt.Errorf("search audit: %w", err)
	}
	if len(rows) > SearchPage {
		rows = rows[:SearchPage]
		next = rows[SearchPage-1].ID
	}
	return entries(rows), next, nil
}
