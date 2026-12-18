package rental

// 연동 장애 (8-2단계, F43, AD-A002): 제조사나 PG가 응답하지 않으면 새 예약을 막고, 다시 응답하면 저절로 푼다.
//
//   - Both are asked every 20 seconds (주기 작업). OutageAfter failures in a
//     row pause new reservations, one answer takes the pause back.
//   - Only Reserve looks at the pause. Rentals in progress go on: paying,
//     unlocking, returning and their checks keep asking the outside as before.
//   - The pause is kept in memory, because every screen reads it every 3
//     seconds. The open alert (alerts.go) carries it over a restart.

import (
	"context"
	"sync"
	"time"

	"campusmobility/internal/port"
)

// OutageWithin is the design's limit for pausing reservations after an
// outside system stopped answering (AD-A002: 1분 이내).
const OutageWithin = time.Minute

// link is the connection to one outside system a new rental needs.
type link struct {
	name string // in the log
	kind AlertKind
	ping func(context.Context) error

	mu    sync.Mutex
	fails int // in a row
	down  bool
}

func (l *link) isDown() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.down
}

// ReservationsPaused reports whether new reservations are refused because
// the manufacturer or the PG does not answer.
func (s *Service) ReservationsPaused() bool {
	for _, l := range s.links {
		if l.isDown() {
			return true
		}
	}
	return false
}

// CheckConnections asks the manufacturer and the PG, both at once, whether
// they answer. The periodic job calls it every 20 seconds.
func (s *Service) CheckConnections(ctx context.Context) {
	var wg sync.WaitGroup
	for _, l := range s.links {
		wg.Go(func() { s.checkConnection(ctx, l) })
	}
	wg.Wait()
}

func (s *Service) checkConnection(ctx context.Context, l *link) {
	pingCtx, cancel := context.WithTimeout(ctx, s.cfg.PingTimeout)
	defer cancel()
	err := l.ping(pingCtx)
	if err != nil && ctx.Err() != nil {
		return // the server is stopping: not an outage
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if err == nil {
		if l.down {
			s.Log.Warn("the outside system answers again", "system", l.name)
		}
		l.fails, l.down = 0, false
		return
	}
	l.fails++
	if l.down {
		return
	}
	s.Log.Warn("an outside system does not answer", "system", l.name, "in_a_row", l.fails, "err", err)
	if l.fails >= s.cfg.OutageAfter {
		l.down = true
		s.Log.Error("new reservations are paused until the outside system answers", "system", l.name)
	}
}

// resumeOutages takes over an outage that was open when the server stopped,
// so reservations stay paused until the system answers.
func (s *Service) resumeOutages(ctx context.Context) error {
	open, err := s.q.ListOpenAlerts(ctx)
	if err != nil {
		return err
	}
	for _, a := range open {
		for _, l := range s.links {
			if AlertKind(a.Kind) == l.kind {
				l.mu.Lock()
				l.down = true
				l.mu.Unlock()
			}
		}
	}
	return nil
}

// limitedDevice gives the calls about one rental a time limit, so a
// manufacturer that accepts a call and never answers holds up nothing. The
// callers of ListBikes and Ping set their own.
type limitedDevice struct {
	port.Device
	limit time.Duration
}

func (d limitedDevice) Unlock(ctx context.Context, bikeID, requestID string) error {
	ctx, cancel := context.WithTimeout(ctx, d.limit)
	defer cancel()
	return d.Device.Unlock(ctx, bikeID, requestID)
}

func (d limitedDevice) GetStatus(ctx context.Context, bikeID string) (port.BikeStatus, error) {
	ctx, cancel := context.WithTimeout(ctx, d.limit)
	defer cancel()
	return d.Device.GetStatus(ctx, bikeID)
}
