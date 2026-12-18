package billing

// 결제 대조 (4단계, F35, AD-I002): 3분마다 PG 거래 목록과 원장을 맞춰 보고 어긋난 건을 표시한다.
//
//   - 주문마다: PG가 승인했다고 하는 금액·승인번호와 원장의 카드 결제(선결제, 추가 요금)가 같은가
//   - 이용 건마다: 금액 식이 맞는가 (CheckFareIdentity)
//
// 대조는 찾아서 표시만 한다. 금액·상태·원장은 바꾸지 않는다. 결과를 기다리는 결제를 마무리하는 것은
// 대여 모듈의 1분 확인이고, 잘못 빠져나간 돈을 돌려주는 것은 대조 바로 뒤에 도는 대여 모듈의
// 결제 취소 흐름이다 (rental.SettleMismatches, 8단계).
// 다시 대조해 맞으면 저절로 해결됨이 된다.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"campusmobility/internal/port"
	"campusmobility/internal/shared/feerule"
	"campusmobility/internal/shared/store"
	"campusmobility/internal/shared/store/ledger"
)

// DetectWithin is the design's limit for finding a mismatch (AD-I002: 5분 이내 탐지).
const DetectWithin = 5 * time.Minute

// MismatchKind says how an order or a rental disagrees (db/migrations 0010).
type MismatchKind string

const (
	MismatchPGOnly      MismatchKind = "pg_only"      // approved at the PG, not in the ledger
	MismatchLedgerOnly  MismatchKind = "ledger_only"  // in the ledger, unknown to the PG
	MismatchAmount      MismatchKind = "amount"       // both, with different amounts
	MismatchApprovalNo  MismatchKind = "approval_no"  // both, with different approval numbers
	MismatchPGCancelled MismatchKind = "pg_cancelled" // in the ledger, cancelled at the PG
	MismatchFare        MismatchKind = "fare"         // the rental breaks its money identity
	// refunded in the ledger, still approved at the PG
	MismatchPGNotCancelled MismatchKind = "pg_not_cancelled"
)

// PaymentMismatch is one disagreement the reconciliation found.
type PaymentMismatch struct {
	ID          int64
	OrderID     string // PG order number; the rental ID for MismatchFare
	RentalID    string // empty: the PG knows an order that is no rental of ours
	Kind        MismatchKind
	PGKRW       *int64 // nil: not at the PG, or MismatchFare
	LedgerKRW   *int64 // nil: not in the ledger
	Detail      string // for the operator
	FirstSeenAt time.Time
	LastSeenAt  time.Time
	ResolvedAt  *time.Time // nil: still open
	// What an operator noted about it last (CheckMismatch), nil: nobody looked yet.
	CheckedAt *time.Time
	CheckedBy string // admin ID
	CheckNote string
}

// ReconcileConfig holds the reconciliation's time values.
type ReconcileConfig struct {
	// Grace leaves out approvals younger than this that are not in the ledger
	// yet: their answer may be on its way, and a lost answer is asked again
	// within a minute (대여 모듈). The job's interval plus Grace must stay
	// within DetectWithin.
	Grace time.Duration
	// Overlap is how far each run looks back before the last covered time, so
	// a PG clock that differs from ours or a late row hides nothing.
	Overlap time.Duration
	// FirstLookback is how far the very first run looks back.
	FirstLookback time.Duration
	// PGTimeout bounds each call to the PG.
	PGTimeout time.Duration
	// PGSince is when the PG's records begin; zero: the PG keeps everything.
	// Only the mock PG sets it: it forgets its orders at a restart, so ledger
	// entries from before are not compared with it.
	PGSince time.Time
}

// DefaultReconcileConfig returns the step-4 values.
func DefaultReconcileConfig() ReconcileConfig {
	return ReconcileConfig{
		Grace:         time.Minute,
		Overlap:       10 * time.Minute,
		FirstLookback: 24 * time.Hour,
		PGTimeout:     10 * time.Second,
	}
}

// Reconciler compares the PG transaction list with the ledger. Only the
// periodic job runs it (architecture.md 그림 5: 주기 작업 → 정산, 3분마다 대조).
type Reconciler struct {
	s     *Service
	clock port.Clock
	cfg   ReconcileConfig
}

// NewReconciler creates the reconciliation of a billing module.
func NewReconciler(s *Service, clock port.Clock, cfg ReconcileConfig) *Reconciler {
	return &Reconciler{s: s, clock: clock, cfg: cfg}
}

// findings collects what one run looked at. Open mismatches of a key that was
// looked at and not found again are resolved; the others are left alone.
type findings struct {
	found   []ledger.SaveMismatchParams
	orders  map[string]bool // PG orders compared
	rentals map[string]bool // rentals whose money identity was checked
}

func (f *findings) has(orderID, kind string) bool {
	return slices.ContainsFunc(f.found, func(m ledger.SaveMismatchParams) bool { return m.OrderID == orderID && m.Kind == kind })
}

// lookedAt reports whether the run judged the subject of an open mismatch.
func (f *findings) lookedAt(m ledger.PaymentMismatch) bool {
	if m.Kind == string(MismatchFare) {
		return f.rentals[m.OrderID]
	}
	return f.orders[m.OrderID]
}

// Reconcile runs once: it compares everything since the last complete run and
// every mismatch still open. An unreachable PG or an unclear answer flags and
// resolves nothing for the orders concerned, and the next run covers the same
// time again; the money identity of the rentals is checked all the same.
func (r *Reconciler) Reconcile(ctx context.Context) error {
	now := r.clock.Now()
	q := ledger.New(r.s.pool)
	from, err := r.from(ctx, q, now)
	if err != nil {
		return err
	}
	open, err := q.ListOpenMismatches(ctx)
	if err != nil {
		return fmt.Errorf("open mismatches: %w", err)
	}

	f := &findings{orders: map[string]bool{}, rentals: map[string]bool{}}
	pgErr := r.compareOrders(ctx, q, f, open, from, now)
	fareErr := r.checkFares(ctx, q, f, open, from, now)
	complete := pgErr == nil && fareErr == nil
	saveErr := r.save(ctx, f, open, now, complete)
	return errors.Join(pgErr, fareErr, saveErr)
}

// from is where this run starts looking.
func (r *Reconciler) from(ctx context.Context, q *ledger.Queries, now time.Time) (time.Time, error) {
	covered, err := q.CoveredUntil(ctx)
	if store.IsNotFound(err) {
		return now.Add(-r.cfg.FirstLookback), nil
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("covered until: %w", err)
	}
	if covered.After(now) { // the clock went back (the development clock's reset)
		covered = now
	}
	return covered.Add(-r.cfg.Overlap), nil
}

// order is one PG order number with what both sides say about it.
type order struct {
	listed   []port.Transaction // its rows in the PG transaction list
	entry    *ledger.ListCardEntriesRow
	refunded bool // the ledger has its cancel too
}

// compareOrders compares each order the PG list, the ledger or an open
// mismatch names. The list is read before the ledger: a payment is recorded
// after its approval, so one finished in between is not taken for missing.
func (r *Reconciler) compareOrders(ctx context.Context, q *ledger.Queries, f *findings, open []ledger.PaymentMismatch, from, now time.Time) error {
	listed, err := r.list(ctx, from, now)
	if err != nil {
		return err
	}
	orders := map[string]*order{}
	at := func(id string) *order {
		if orders[id] == nil {
			orders[id] = &order{}
		}
		return orders[id]
	}
	for _, t := range listed {
		o := at(t.OrderID)
		o.listed = append(o.listed, t)
	}
	recent, err := q.ListCardEntriesSince(ctx, from)
	if err != nil {
		return fmt.Errorf("recent card entries: %w", err)
	}
	for _, e := range recent {
		at(orderOf(e.RentalID, e.Kind))
	}
	for _, m := range open {
		if m.Kind != string(MismatchFare) {
			at(m.OrderID)
		}
	}

	ids := make([]string, 0, len(orders))
	rentalIDs := make([]string, 0, len(orders))
	for id := range orders {
		ids = append(ids, id)
		rentalID, _ := RentalOfOrder(id)
		rentalIDs = append(rentalIDs, rentalID)
	}
	slices.Sort(ids)
	entries, err := q.ListCardEntries(ctx, rentalIDs)
	if err != nil {
		return fmt.Errorf("card entries: %w", err)
	}
	for _, e := range entries {
		switch o := orders[orderOf(e.RentalID, e.Kind)]; {
		case o == nil:
		case e.Kind == KindPrepayRefunded || e.Kind == KindExtraRefunded:
			o.refunded = true
		default:
			o.entry = &e
		}
	}
	rows, err := q.ListRentalStates(ctx, rentalIDs)
	if err != nil {
		return fmt.Errorf("rental states: %w", err)
	}
	states := make(map[string]string, len(rows))
	for _, row := range rows {
		states[row.ID] = row.State
	}

	var errs []error
	for _, id := range ids {
		if err := r.compareOrder(ctx, f, id, orders[id], states, now); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// compareOrder judges one order. One row in the list that agrees with the
// ledger settles it. Anything else is asked again with Get before it is
// flagged, so neither an old list nor its edges raise a false alarm.
func (r *Reconciler) compareOrder(ctx context.Context, f *findings, id string, o *order, states map[string]string, now time.Time) error {
	if o.entry != nil && len(o.listed) == 0 && o.entry.RecordedAt.Before(r.cfg.PGSince) {
		return nil // from before the mock PG's memory: nothing to compare with
	}
	var kind MismatchKind
	var info port.PaymentInfo
	if len(o.listed) == 1 {
		t := o.listed[0]
		info = port.PaymentInfo{State: t.State, AmountKRW: t.AmountKRW, ApprovalNo: t.ApprovalNo}
		var err error
		if kind, err = compare(info, o); err != nil {
			return fmt.Errorf("order %s in the PG list: %w", id, err)
		}
	}
	if len(o.listed) != 1 || kind != "" {
		var err error
		if info, err = r.get(ctx, id); err != nil {
			return err
		}
		if kind, err = compare(info, o); err != nil {
			return fmt.Errorf("order %s at the PG: %w", id, err)
		}
	}
	rentalID, _ := RentalOfOrder(id)
	state, known := states[rentalID]
	// An approval, or the cancel of a refund, may be about to be recorded.
	recording := kind == MismatchPGOnly || (kind == MismatchPGCancelled && state == "refunding")
	if recording && r.onItsWay(o.listed, now) {
		return nil // the next run looks again
	}
	f.orders[id] = true
	if kind == "" {
		return nil
	}

	m := ledger.SaveMismatchParams{OrderID: id, Kind: string(kind), SeenAt: now}
	if known {
		m.RentalID = &rentalID
	}
	if info.State != port.PaymentNone {
		m.PgKrw = &info.AmountKRW
	}
	if o.entry != nil {
		m.LedgerKrw = &o.entry.AmountKrw
	}
	m.Detail = describe(kind, info, o.entry, state, known)
	f.found = append(f.found, m)
	return nil
}

// onItsWay reports whether an approval or a cancel missing from the ledger is
// so young that its answer may still arrive.
func (r *Reconciler) onItsWay(listed []port.Transaction, now time.Time) bool {
	return slices.ContainsFunc(listed, func(t port.Transaction) bool { return t.At.After(now.Add(-r.cfg.Grace)) })
}

// compare returns how the PG and the ledger disagree about an order, or "".
func compare(info port.PaymentInfo, o *order) (MismatchKind, error) {
	entry := o.entry
	switch info.State {
	case port.PaymentApproved:
		switch {
		case entry == nil:
			return MismatchPGOnly, nil
		case entry.AmountKrw != info.AmountKRW:
			return MismatchAmount, nil
		case entry.PgApprovalNo == nil || *entry.PgApprovalNo != info.ApprovalNo:
			return MismatchApprovalNo, nil
		case o.refunded:
			return MismatchPGNotCancelled, nil
		}
	case port.PaymentCancelled:
		if entry != nil && !o.refunded {
			return MismatchPGCancelled, nil
		}
	case port.PaymentNone:
		if entry != nil {
			return MismatchLedgerOnly, nil
		}
	default:
		return "", fmt.Errorf("unknown payment state %q", info.State)
	}
	return "", nil
}

// describe words a mismatch for the operator.
func describe(kind MismatchKind, info port.PaymentInfo, entry *ledger.ListCardEntriesRow, state string, known bool) string {
	var s string
	switch kind {
	case MismatchPGOnly:
		s = fmt.Sprintf("PG는 %s을 승인했는데(승인번호 %s) 원장에 없음", feerule.Won(info.AmountKRW), info.ApprovalNo)
	case MismatchLedgerOnly:
		s = fmt.Sprintf("원장에는 카드 결제 %s이 있는데 PG에 없음", feerule.Won(entry.AmountKrw))
	case MismatchAmount:
		s = fmt.Sprintf("금액이 다름: PG %s, 원장 %s", feerule.Won(info.AmountKRW), feerule.Won(entry.AmountKrw))
	case MismatchApprovalNo:
		ours := "없음"
		if entry.PgApprovalNo != nil {
			ours = *entry.PgApprovalNo
		}
		s = fmt.Sprintf("승인번호가 다름: PG %s, 원장 %s", info.ApprovalNo, ours)
	case MismatchPGCancelled:
		s = fmt.Sprintf("PG에서 취소됐는데 원장에는 카드 결제 %s이 남아 있음", feerule.Won(entry.AmountKrw))
	case MismatchPGNotCancelled:
		s = fmt.Sprintf("원장에는 카드 결제 %s을 취소했다고 적었는데 PG에는 승인으로 남아 있음", feerule.Won(entry.AmountKrw))
	}
	if !known {
		return s + " (모르는 주문번호)"
	}
	return s + " (이용 건 상태: " + stateName(state) + ")"
}

// checkFares checks the money identity of every rental that changed since
// from and of every rental flagged before.
func (r *Reconciler) checkFares(ctx context.Context, q *ledger.Queries, f *findings, open []ledger.PaymentMismatch, from, now time.Time) error {
	ids, err := q.ListRentalsChangedSince(ctx, from)
	if err != nil {
		return fmt.Errorf("changed rentals: %w", err)
	}
	for _, m := range open {
		if m.Kind == string(MismatchFare) {
			ids = append(ids, m.OrderID)
		}
	}
	for _, id := range ids {
		if f.rentals[id] {
			continue
		}
		got, err := r.s.CheckFareIdentity(ctx, id)
		if err != nil {
			return err
		}
		f.rentals[id] = true
		if got.Holds() {
			continue
		}
		paid := got.PaidKRW()
		detail := "금액 식이 맞지 않음 (이용 건 상태: " + stateName(got.State) + "): " + strings.Join(got.Problems, "; ")
		f.found = append(f.found, ledger.SaveMismatchParams{
			OrderID: id, RentalID: &id, Kind: string(MismatchFare), LedgerKrw: &paid, Detail: detail, SeenAt: now,
		})
	}
	return nil
}

// save stores the findings, resolves open mismatches that are gone and, after
// a complete run, moves the covered time. Then it logs what changed.
func (r *Reconciler) save(ctx context.Context, f *findings, open []ledger.PaymentMismatch, now time.Time, complete bool) error {
	var resolved []ledger.PaymentMismatch
	for _, m := range open {
		if f.lookedAt(m) && !f.has(m.OrderID, m.Kind) {
			resolved = append(resolved, m)
		}
	}
	err := store.InTx(ctx, r.s.pool, func(tx pgx.Tx) error {
		q := ledger.New(tx)
		for _, m := range f.found {
			if err := q.SaveMismatch(ctx, m); err != nil {
				return fmt.Errorf("save mismatch %s of %s: %w", m.Kind, m.OrderID, err)
			}
		}
		for _, m := range resolved {
			if err := q.ResolveMismatch(ctx, ledger.ResolveMismatchParams{ID: m.ID, Now: now}); err != nil {
				return fmt.Errorf("resolve mismatch %d: %w", m.ID, err)
			}
		}
		if !complete {
			return nil
		}
		if err := q.SetCoveredUntil(ctx, now); err != nil {
			return fmt.Errorf("set covered until: %w", err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, m := range f.found {
		known := slices.ContainsFunc(open, func(o ledger.PaymentMismatch) bool { return o.OrderID == m.OrderID && o.Kind == m.Kind })
		if !known {
			r.s.log.Error("payment mismatch found", "order", m.OrderID, "kind", m.Kind, "detail", m.Detail)
		}
	}
	for _, m := range resolved {
		r.s.log.Info("payment mismatch resolved", "order", m.OrderID, "kind", m.Kind, "since", m.FirstSeenAt)
	}
	return nil
}

// list reads the PG transaction list of [from, to).
func (r *Reconciler) list(ctx context.Context, from, to time.Time) ([]port.Transaction, error) {
	ctx, cancel := context.WithTimeout(ctx, r.cfg.PGTimeout)
	defer cancel()
	txs, err := r.s.pay.ListTransactions(ctx, from, to)
	if err != nil {
		return nil, fmt.Errorf("PG transaction list: %w", err)
	}
	return txs, nil
}

func (r *Reconciler) get(ctx context.Context, orderID string) (port.PaymentInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, r.cfg.PGTimeout)
	defer cancel()
	info, err := r.s.pay.Get(ctx, orderID)
	if err != nil {
		return port.PaymentInfo{}, fmt.Errorf("ask the PG about order %s: %w", orderID, err)
	}
	return info, nil
}

// orderOf is the PG order number a card ledger entry was paid with.
func orderOf(rentalID, kind string) string {
	if kind == KindExtraPaid || kind == KindExtraRefunded {
		return ExtraOrderID(rentalID)
	}
	return rentalID
}

// OpenMismatches lists the mismatches found and not resolved yet, oldest
// first.
func (s *Service) OpenMismatches(ctx context.Context) ([]PaymentMismatch, error) {
	rows, err := ledger.New(s.pool).ListOpenMismatches(ctx)
	if err != nil {
		return nil, fmt.Errorf("open mismatches: %w", err)
	}
	return mismatches(rows), nil
}

// ResolvedMismatches lists the mismatches that agree again, the latest first,
// at most limit.
func (s *Service) ResolvedMismatches(ctx context.Context, limit int) ([]PaymentMismatch, error) {
	rows, err := ledger.New(s.pool).ListResolvedMismatches(ctx, int32(limit))
	if err != nil {
		return nil, fmt.Errorf("resolved mismatches: %w", err)
	}
	return mismatches(rows), nil
}

// ErrMismatchNotFound means there is no mismatch with that ID.
var ErrMismatchNotFound = errors.New("no such mismatch")

// CheckMismatch keeps what an operator noted about a mismatch (F24). It
// changes no money, state or ledger: the mismatch resolves itself when the PG
// and the ledger agree again.
func (s *Service) CheckMismatch(ctx context.Context, adminID string, id int64, note string, at time.Time) (PaymentMismatch, error) {
	row, err := ledger.New(s.pool).CheckMismatch(ctx, ledger.CheckMismatchParams{ID: id, CheckedBy: adminID, CheckNote: note, Now: at})
	if store.IsNotFound(err) {
		return PaymentMismatch{}, ErrMismatchNotFound
	}
	if err != nil {
		return PaymentMismatch{}, fmt.Errorf("check mismatch %d: %w", id, err)
	}
	return mismatchOf(row), nil
}

func mismatches(rows []ledger.PaymentMismatch) []PaymentMismatch {
	out := make([]PaymentMismatch, 0, len(rows))
	for _, row := range rows {
		out = append(out, mismatchOf(row))
	}
	return out
}

func mismatchOf(row ledger.PaymentMismatch) PaymentMismatch {
	return PaymentMismatch{
		ID: row.ID, OrderID: row.OrderID, RentalID: text(row.RentalID), Kind: MismatchKind(row.Kind),
		PGKRW: row.PgKrw, LedgerKRW: row.LedgerKrw, Detail: row.Detail,
		FirstSeenAt: row.FirstSeenAt, LastSeenAt: row.LastSeenAt, ResolvedAt: row.ResolvedAt,
		CheckedAt: row.CheckedAt, CheckedBy: text(row.CheckedBy), CheckNote: text(row.CheckNote),
	}
}

func text(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
