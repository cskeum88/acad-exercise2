// Package discovery is 탐색: one bike list shared by everyone, kept in memory
// and matched against the DB every second (AD-P001). List requests never
// touch the reservation or payment path.
//
// Step 5 adds the bike status collection (F33): every minute the periodic
// job asks the manufacturer for all bikes (기기 포트 ListBikes) and this
// module keeps the battery, map position and lock state it reports. Of the
// bikes columns this module writes only those and the reported time;
// suspension belongs to the ops module. The lock state is not shown here: the
// rental module looks for bikes open without a ride in it (step 8-2).
package discovery

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"campusmobility/internal/port"
	"campusmobility/internal/shared/store"
)

// collectTimeout bounds one ListBikes call to the manufacturer. Every outside
// call has a time limit (implementation-plan.md 3.1).
const collectTimeout = 10 * time.Second

// Bike is one entry of the shared list.
type Bike struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	MapX           int    `json:"mapX"`
	MapY           int    `json:"mapY"`
	BatteryPercent int    `json:"batteryPercent"`
	Available      bool   `json:"available"`
}

// Snapshot is the current list. Version changes only when the content changes.
type Snapshot struct {
	Version int64
	ETag    string
	Bikes   []Bike
}

// Service is the discovery module.
type Service struct {
	q      *store.Queries
	device port.Device // the manufacturer, for the status collection
	clock  port.Clock

	mu   sync.RWMutex
	snap Snapshot
	sum  [sha256.Size]byte
}

// New creates the discovery module. device and clock are used by
// CollectStatus only; the list itself never calls outside (AD-P001).
func New(pool *pgxpool.Pool, device port.Device, clock port.Clock) *Service {
	return &Service{q: store.New(pool), device: device, clock: clock, snap: Snapshot{ETag: `"v0"`, Bikes: []Bike{}}}
}

// Snapshot returns the in-memory list. It never queries the DB.
func (s *Service) Snapshot() Snapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.snap
}

// Sync rebuilds the list from the DB. Called every second and after changes.
func (s *Service) Sync(ctx context.Context) error {
	rows, err := s.q.ListBikesWithAvailability(ctx)
	if err != nil {
		return fmt.Errorf("list bikes: %w", err)
	}
	bikes := make([]Bike, 0, len(rows))
	for _, r := range rows {
		bikes = append(bikes, Bike{
			ID:             r.ID,
			Name:           r.Name,
			MapX:           int(r.MapX),
			MapY:           int(r.MapY),
			BatteryPercent: int(r.BatteryPercent),
			Available:      !r.Suspended && !r.Busy,
		})
	}
	raw, err := json.Marshal(bikes)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(raw)

	s.mu.Lock()
	defer s.mu.Unlock()
	if sum == s.sum && s.snap.Version > 0 {
		return nil
	}
	v := s.snap.Version + 1
	s.snap = Snapshot{Version: v, ETag: fmt.Sprintf(`"v%d"`, v), Bikes: bikes}
	s.sum = sum
	return nil
}

// Refresh updates the list right away after a reservation change.
func (s *Service) Refresh(ctx context.Context) error { return s.Sync(ctx) }

// CollectStatus asks the manufacturer for the status of every bike (F33,
// 주기 작업 → 탐색 every minute) and keeps the battery, map position and lock
// state it reports, with the clock port's time as the time of the report. The list is
// rebuilt right away, so its version (ETag) moves and screens see the change
// at their next 3-second poll.
//
// When the manufacturer fails, nothing is written: the previous status stays
// and the next tick tries again (implementation-plan.md 3.5 ListBikes).
// Bikes the manufacturer did not report keep their previous status; reported
// numbers that are not in the bikes table are ignored. A report with a
// battery outside 0-100 is skipped and named in the returned error after the
// valid ones are saved, so one bad bike does not hold back the others.
func (s *Service) CollectStatus(ctx context.Context) error {
	callCtx, cancel := context.WithTimeout(ctx, collectTimeout)
	list, err := s.device.ListBikes(callCtx)
	cancel()
	if err != nil {
		return fmt.Errorf("collect bike status: manufacturer: %w (keeping the previous status)", err)
	}
	now := s.clock.Now()

	// The last report of a number wins, so a doubled entry is not ambiguous.
	latest := make(map[string]port.BikeStatus, len(list))
	order := make([]string, 0, len(list))
	var skipped []error
	for _, b := range list {
		if b.BatteryPercent < 0 || b.BatteryPercent > 100 {
			skipped = append(skipped, fmt.Errorf("bike %s: battery %d%% is outside 0-100", b.BikeID, b.BatteryPercent))
			continue
		}
		if _, seen := latest[b.BikeID]; !seen {
			order = append(order, b.BikeID)
		}
		latest[b.BikeID] = b
	}
	p := store.SaveBikeStatusesParams{ReportedAt: now}
	for _, id := range order {
		b := latest[id]
		p.Ids = append(p.Ids, id)
		p.BatteryPercents = append(p.BatteryPercents, int32(b.BatteryPercent))
		p.MapXs = append(p.MapXs, int32(b.MapX))
		p.MapYs = append(p.MapYs, int32(b.MapY))
		p.Locked = append(p.Locked, b.Locked)
	}
	if len(p.Ids) > 0 {
		if _, err := s.q.SaveBikeStatuses(ctx, p); err != nil {
			return fmt.Errorf("collect bike status: save: %w", err)
		}
	}
	if err := s.Sync(ctx); err != nil {
		return fmt.Errorf("collect bike status: %w", err)
	}
	if len(skipped) > 0 {
		return fmt.Errorf("collect bike status: skipped %d report(s): %w", len(skipped), errors.Join(skipped...))
	}
	return nil
}
