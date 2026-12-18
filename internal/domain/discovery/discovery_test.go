package discovery_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"campusmobility/internal/domain/discovery"
	"campusmobility/internal/port"
	"campusmobility/internal/shared/store"
	"campusmobility/internal/testkit"
)

// maker is a fake manufacturer: ListBikes returns list or fails with err.
type maker struct {
	mu    sync.Mutex
	list  []port.BikeStatus
	err   error
	calls int
	ctxOK func(context.Context) // optional check of the call's context
}

func (m *maker) set(list []port.BikeStatus, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.list, m.err = list, err
}

func (*maker) Ping(context.Context) error { return nil }

func (m *maker) ListBikes(ctx context.Context) ([]port.BikeStatus, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	if m.ctxOK != nil {
		m.ctxOK(ctx)
	}
	return append([]port.BikeStatus(nil), m.list...), m.err
}

func (m *maker) Unlock(context.Context, string, string) error { return errors.New("not used") }
func (m *maker) GetStatus(context.Context, string) (port.BikeStatus, error) {
	return port.BikeStatus{}, errors.New("not used")
}

type fixture struct {
	t     *testing.T
	pool  *pgxpool.Pool
	clock *testkit.Clock
	dev   *maker
	disc  *discovery.Service
}

// setup seeds two bikes: B1 (battery 80 at 10,20) and B2 (battery 60 at 30,40).
func setup(t *testing.T) *fixture {
	t.Helper()
	pool := testkit.DB(t)
	q := store.New(pool)
	for _, b := range []store.InsertBikeParams{
		{ID: "B1", Name: "정문", MapX: 10, MapY: 20, BatteryPercent: 80},
		{ID: "B2", Name: "도서관", MapX: 30, MapY: 40, BatteryPercent: 60},
	} {
		if err := q.InsertBike(context.Background(), b); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	f := &fixture{t: t, pool: pool, clock: testkit.NewClock(), dev: &maker{}}
	f.disc = discovery.New(pool, f.dev, f.clock)
	if err := f.disc.Sync(context.Background()); err != nil {
		t.Fatalf("sync: %v", err)
	}
	return f
}

func (f *fixture) bike(id string) discovery.Bike {
	f.t.Helper()
	for _, b := range f.disc.Snapshot().Bikes {
		if b.ID == id {
			return b
		}
	}
	f.t.Fatalf("bike %s not in the list", id)
	return discovery.Bike{}
}

// reportedAt reads bikes.status_reported_at (nil: never reported).
func (f *fixture) reportedAt(id string) *time.Time {
	f.t.Helper()
	var at *time.Time
	if err := f.pool.QueryRow(context.Background(), `SELECT status_reported_at FROM bikes WHERE id = $1`, id).Scan(&at); err != nil {
		f.t.Fatalf("reported at: %v", err)
	}
	return at
}

func TestCollectStatusSavesBatteryAndPositionAndMovesTheVersion(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	before := f.disc.Snapshot()

	f.dev.set([]port.BikeStatus{
		{BikeID: "B1", Locked: true, MapX: 11, MapY: 22, BatteryPercent: 42},
		{BikeID: "B9", Locked: true, MapX: 1, MapY: 1, BatteryPercent: 50}, // not ours: ignored
	}, nil)
	if err := f.disc.CollectStatus(ctx); err != nil {
		t.Fatalf("collect: %v", err)
	}

	after := f.disc.Snapshot()
	if after.Version != before.Version+1 || after.ETag == before.ETag {
		t.Fatalf("version %d→%d etag %s→%s: the list must change", before.Version, after.Version, before.ETag, after.ETag)
	}
	if b := f.bike("B1"); b.BatteryPercent != 42 || b.MapX != 11 || b.MapY != 22 || !b.Available {
		t.Fatalf("B1 = %+v, want battery 42 at 11,22", b)
	}
	// B2 was not reported: it keeps its previous status and has no report time.
	if b := f.bike("B2"); b.BatteryPercent != 60 || b.MapX != 30 || b.MapY != 40 {
		t.Fatalf("B2 = %+v, want unchanged", b)
	}
	if at := f.reportedAt("B1"); at == nil || !at.Equal(f.clock.Now()) {
		t.Fatalf("B1 reported at %v, want the clock's %v", at, f.clock.Now())
	}
	if at := f.reportedAt("B2"); at != nil {
		t.Fatalf("B2 reported at %v, want never", at)
	}
	if len(after.Bikes) != 2 {
		t.Fatalf("list has %d bikes, want 2 (an unknown number is not added)", len(after.Bikes))
	}
}

func TestCollectStatusWithoutChangeKeepsTheVersion(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	same := []port.BikeStatus{
		{BikeID: "B1", MapX: 10, MapY: 20, BatteryPercent: 80},
		{BikeID: "B2", MapX: 30, MapY: 40, BatteryPercent: 60},
	}
	f.dev.set(same, nil)
	before := f.disc.Snapshot()
	if err := f.disc.CollectStatus(ctx); err != nil {
		t.Fatalf("collect: %v", err)
	}
	if got := f.disc.Snapshot(); got.Version != before.Version || got.ETag != before.ETag {
		t.Fatalf("version moved %d→%d without a change: screens would download the list again", before.Version, got.Version)
	}
	// The report time still moves: it says when the manufacturer last answered.
	f.clock.Advance(time.Minute)
	if err := f.disc.CollectStatus(ctx); err != nil {
		t.Fatalf("collect: %v", err)
	}
	if at := f.reportedAt("B2"); at == nil || !at.Equal(f.clock.Now()) {
		t.Fatalf("B2 reported at %v, want %v", at, f.clock.Now())
	}
}

func TestCollectStatusFailureKeepsThePreviousStatus(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	f.dev.set([]port.BikeStatus{{BikeID: "B1", MapX: 10, MapY: 20, BatteryPercent: 70}}, nil)
	if err := f.disc.CollectStatus(ctx); err != nil {
		t.Fatalf("collect: %v", err)
	}
	reported := f.reportedAt("B1")
	before := f.disc.Snapshot()

	f.clock.Advance(time.Minute)
	down := errors.New("manufacturer timeout")
	f.dev.set([]port.BikeStatus{{BikeID: "B1", MapX: 10, MapY: 20, BatteryPercent: 1}}, down)
	err := f.disc.CollectStatus(ctx)
	if !errors.Is(err, down) || !strings.Contains(err.Error(), "keeping the previous status") {
		t.Fatalf("err = %v, want the manufacturer's error", err)
	}
	if got := f.disc.Snapshot(); got.Version != before.Version || f.bike("B1").BatteryPercent != 70 {
		t.Fatalf("a failed collection changed the list: %+v", got)
	}
	if at := f.reportedAt("B1"); at == nil || !at.Equal(*reported) {
		t.Fatalf("reported at %v, want the previous %v", at, reported)
	}

	// The next tick works again.
	f.dev.set([]port.BikeStatus{{BikeID: "B1", MapX: 10, MapY: 20, BatteryPercent: 69}}, nil)
	if err := f.disc.CollectStatus(ctx); err != nil {
		t.Fatalf("collect after recovery: %v", err)
	}
	if b := f.bike("B1"); b.BatteryPercent != 69 {
		t.Fatalf("after recovery B1 battery %d, want 69", b.BatteryPercent)
	}
}

func TestCollectStatusSkipsImpossibleBatteriesButSavesTheRest(t *testing.T) {
	f := setup(t)
	f.dev.set([]port.BikeStatus{
		{BikeID: "B1", MapX: 10, MapY: 20, BatteryPercent: 150},
		{BikeID: "B2", MapX: 30, MapY: 40, BatteryPercent: -1},
		{BikeID: "B2", MapX: 31, MapY: 41, BatteryPercent: 0}, // a valid report of B2 too
	}, nil)
	err := f.disc.CollectStatus(context.Background())
	if err == nil || !strings.Contains(err.Error(), "skipped 2 report(s)") ||
		!strings.Contains(err.Error(), "bike B1: battery 150%") || !strings.Contains(err.Error(), "bike B2: battery -1%") {
		t.Fatalf("err = %v, want both impossible reports named", err)
	}
	if b := f.bike("B1"); b.BatteryPercent != 80 {
		t.Fatalf("B1 battery %d, want the previous 80", b.BatteryPercent)
	}
	if b := f.bike("B2"); b.BatteryPercent != 0 || b.MapX != 31 {
		t.Fatalf("B2 = %+v, want its valid report (0%% at 31,41)", b)
	}
}

func TestCollectStatusTakesTheLastReportOfABike(t *testing.T) {
	f := setup(t)
	f.dev.set([]port.BikeStatus{
		{BikeID: "B1", MapX: 1, MapY: 1, BatteryPercent: 10},
		{BikeID: "B1", MapX: 2, MapY: 2, BatteryPercent: 20},
	}, nil)
	if err := f.disc.CollectStatus(context.Background()); err != nil {
		t.Fatalf("collect: %v", err)
	}
	if b := f.bike("B1"); b.BatteryPercent != 20 || b.MapX != 2 {
		t.Fatalf("B1 = %+v, want the last report", b)
	}
}

func TestCollectStatusWithAnEmptyListChangesNothing(t *testing.T) {
	f := setup(t)
	before := f.disc.Snapshot()
	f.dev.set(nil, nil)
	if err := f.disc.CollectStatus(context.Background()); err != nil {
		t.Fatalf("collect: %v", err)
	}
	if got := f.disc.Snapshot(); got.Version != before.Version || f.reportedAt("B1") != nil {
		t.Fatalf("an empty report changed the list: %+v", got)
	}
}

// Suspension columns belong to the ops module: the collection leaves them alone.
func TestCollectStatusLeavesSuspensionAlone(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	at := f.clock.Now()
	if _, err := f.pool.Exec(ctx,
		`UPDATE bikes SET suspended = true, suspended_reason = '브레이크 점검', suspended_at = $1, suspended_by = 'admin' WHERE id = 'B1'`, at); err != nil {
		t.Fatal(err)
	}
	f.dev.set([]port.BikeStatus{{BikeID: "B1", MapX: 10, MapY: 20, BatteryPercent: 33}}, nil)
	if err := f.disc.CollectStatus(ctx); err != nil {
		t.Fatalf("collect: %v", err)
	}
	var suspended bool
	var reason, by string
	var since time.Time
	if err := f.pool.QueryRow(ctx, `SELECT suspended, suspended_reason, suspended_at, suspended_by FROM bikes WHERE id = 'B1'`).
		Scan(&suspended, &reason, &since, &by); err != nil {
		t.Fatal(err)
	}
	if !suspended || reason != "브레이크 점검" || !since.Equal(at) || by != "admin" {
		t.Fatalf("suspension changed: %v %q %v %q", suspended, reason, since, by)
	}
	if b := f.bike("B1"); b.Available || b.BatteryPercent != 33 {
		t.Fatalf("B1 = %+v, want suspended (unavailable) with the new battery", b)
	}
}

// Every outside call has a time limit (implementation-plan.md 3.1).
func TestCollectStatusBoundsTheManufacturerCall(t *testing.T) {
	f := setup(t)
	var deadline time.Time
	var hasDeadline bool
	f.dev.ctxOK = func(ctx context.Context) { deadline, hasDeadline = ctx.Deadline() }
	start := time.Now()
	if err := f.disc.CollectStatus(context.Background()); err != nil {
		t.Fatalf("collect: %v", err)
	}
	if !hasDeadline || deadline.Sub(start) > 11*time.Second || deadline.Sub(start) < 9*time.Second {
		t.Fatalf("ListBikes deadline %v after the start (set: %v), want about 10s", deadline.Sub(start), hasDeadline)
	}
}

func TestCollectStatusReportsADatabaseFailure(t *testing.T) {
	f := setup(t)
	f.dev.set([]port.BikeStatus{{BikeID: "B1", MapX: 10, MapY: 20, BatteryPercent: 50}}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	f.dev.ctxOK = func(context.Context) { cancel() } // the server stops while the manufacturer answers
	err := f.disc.CollectStatus(ctx)
	if err == nil || !strings.Contains(err.Error(), "collect bike status: save") {
		t.Fatalf("err = %v, want the failed save", err)
	}
	f.dev.ctxOK = nil
	if b := f.bike("B1"); b.BatteryPercent != 80 {
		t.Fatalf("B1 battery %d, want the previous 80", b.BatteryPercent)
	}
}

// The reported lock state is kept for the rental module (a bike open without
// a ride). It is not shown, so the list does not change.
func TestCollectStatusKeepsTheLockState(t *testing.T) {
	f := setup(t)
	locked := func() (b1, b2 bool) {
		t.Helper()
		if err := f.pool.QueryRow(context.Background(), `SELECT (SELECT reported_locked FROM bikes WHERE id = 'B1'),
			(SELECT reported_locked FROM bikes WHERE id = 'B2')`).Scan(&b1, &b2); err != nil {
			t.Fatal(err)
		}
		return b1, b2
	}
	before := f.disc.Snapshot()
	for _, want := range []bool{false, true} {
		f.dev.set([]port.BikeStatus{
			{BikeID: "B1", Locked: want, MapX: 10, MapY: 20, BatteryPercent: 80},
			{BikeID: "B2", Locked: !want, MapX: 30, MapY: 40, BatteryPercent: 60},
		}, nil)
		if err := f.disc.CollectStatus(context.Background()); err != nil {
			t.Fatal(err)
		}
		if b1, b2 := locked(); b1 != want || b2 == want {
			t.Fatalf("kept B1 locked %v, B2 locked %v, want %v and %v", b1, b2, want, !want)
		}
	}
	if got := f.disc.Snapshot(); got.Version != before.Version {
		t.Fatal("the list changed with a lock state nobody sees")
	}
}
