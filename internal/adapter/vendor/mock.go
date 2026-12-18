// Package vendor holds the bike-manufacturer adapters. Mock follows the API
// shape assumed in arch-story.md A1 until the real API is confirmed (과제 2).
package vendor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"sync"
	"time"

	"campusmobility/internal/port"
	"campusmobility/internal/shared/hooksig"
)

// Notice is the body of a manufacturer notification.
type Notice struct {
	BikeID    string    `json:"bikeId"`
	RequestID string    `json:"requestId"`
	Event     string    `json:"event"` // unlocked | locked
	At        time.Time `json:"at"`
}

// MockConfig configures the mock manufacturer.
type MockConfig struct {
	Secret      []byte        // shared notification signing secret
	NotifyURL   string        // where to POST notifications (…/hooks/vendor)
	NotifyDelay time.Duration // delay before sending the unlock notification
	Clock       port.Clock
	Log         *slog.Logger
	HTTPClient  *http.Client
}

// The battery of a bike being ridden drops RideDrainPerMinute percent for
// every full minute of the ride (measured with the clock port), but not below
// RideDrainFloor. A battery already at or below the floor stays as it is.
// Deterministic on purpose: demos and tests can predict it.
const (
	RideDrainPerMinute = 1
	RideDrainFloor     = 5
)

// ErrUnknownBike means the manufacturer has no bike with that number.
var ErrUnknownBike = errors.New("mock vendor: unknown bike")

// ErrDown is what every request gets during a simulated outage (SetDown).
var ErrDown = errors.New("mock vendor: no answer (simulated outage)")

// Mock is an in-memory manufacturer that unlocks bikes and sends signed notices.
type Mock struct {
	cfg MockConfig

	mu     sync.Mutex
	bikes  map[string]*port.BikeStatus
	riding map[string]time.Time // unlocked bike → since when its battery drains from BatteryPercent
	jammed map[string]bool      // bikes whose lock does not open at the next request
	drop   bool
	down   bool // a simulated outage: no answers and no notices
	wg     sync.WaitGroup
}

var _ port.Device = (*Mock)(nil)

// NewMock creates the mock with all bikes locked.
func NewMock(cfg MockConfig, bikes []port.BikeStatus) *Mock {
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: 5 * time.Second}
	}
	m := &Mock{cfg: cfg, bikes: map[string]*port.BikeStatus{}, riding: map[string]time.Time{}, jammed: map[string]bool{}}
	for _, b := range bikes {
		b.Locked = true
		bb := b
		m.bikes[b.BikeID] = &bb
	}
	return m
}

// SetNotifyURL sets the notification target (known only after the server starts in tests).
func (m *Mock) SetNotifyURL(u string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cfg.NotifyURL = u
}

// DropNotifications makes the mock unlock bikes without notifying.
func (m *Mock) DropNotifications(v bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.drop = v
}

// SetDown starts or ends a simulated outage (demos and tests). While down,
// the manufacturer answers no request (ErrDown) and sends no notice. A notice
// missed this way is never sent later: the system has to ask. The bikes
// themselves go on: the rider can lock one by hand, and the time is kept.
func (m *Mock) SetDown(down bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.down = down
}

// isDown reports whether a simulated outage is on.
func (m *Mock) isDown() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.down
}

// OutageHandler serves POST /dev/vendor/outage with the body
// {"down": true|false}. Mock only, like LockHandler.
func (m *Mock) OutageHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Down *bool `json:"down"`
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&body); err != nil || body.Down == nil {
			http.Error(w, `body must be {"down": true or false}`, http.StatusBadRequest)
			return
		}
		m.SetDown(*body.Down)
		w.WriteHeader(http.StatusNoContent)
	})
}

// Wait blocks until in-flight notifications are sent. For tests and shutdown.
func (m *Mock) Wait() { m.wg.Wait() }

// Unlock accepts the request, unlocks the bike and notifies asynchronously.
// A jammed bike accepts it too, but stays locked and says nothing, once.
func (m *Mock) Unlock(_ context.Context, bikeID, requestID string) error {
	m.mu.Lock()
	if m.down {
		m.mu.Unlock()
		return ErrDown
	}
	b, ok := m.bikes[bikeID]
	if !ok {
		m.mu.Unlock()
		return fmt.Errorf("%w %s", ErrUnknownBike, bikeID)
	}
	if m.jammed[bikeID] {
		delete(m.jammed, bikeID)
		m.mu.Unlock()
		return nil
	}
	if _, riding := m.riding[bikeID]; !riding {
		m.riding[bikeID] = m.cfg.Clock.Now() // the ride's drain starts now
	}
	b.Locked = false
	b.LockedAt = nil
	drop, url := m.drop, m.cfg.NotifyURL
	m.mu.Unlock()

	if drop || url == "" {
		return nil
	}
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		time.Sleep(m.cfg.NotifyDelay)
		m.notify(url, Notice{BikeID: bikeID, RequestID: requestID, Event: "unlocked", At: m.cfg.Clock.Now()})
	}()
	return nil
}

// Lock imitates the rider locking the bike by hand at the end of a ride. The
// manufacturer records the lock time and notifies without a request ID.
// During an outage the lock still closes, but nobody is told.
func (m *Mock) Lock(bikeID string) error {
	m.mu.Lock()
	b, ok := m.bikes[bikeID]
	if !ok {
		m.mu.Unlock()
		return fmt.Errorf("%w %s", ErrUnknownBike, bikeID)
	}
	if b.Locked {
		m.mu.Unlock()
		return nil
	}
	now := m.cfg.Clock.Now()
	b.BatteryPercent = m.battery(bikeID, b, now) // the ride's drain ends here
	delete(m.riding, bikeID)
	b.Locked = true
	b.LockedAt = &now
	drop, url := m.drop || m.down, m.cfg.NotifyURL
	m.mu.Unlock()

	if drop || url == "" {
		return nil
	}
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		time.Sleep(m.cfg.NotifyDelay)
		m.notify(url, Notice{BikeID: bikeID, Event: "locked", At: now})
	}()
	return nil
}

// LockHandler serves POST /dev/vendor/bikes/{id}/lock: the "lock the bike"
// button of the screen in mock mode. It stands in for the rider's hand.
func (m *Mock) LockHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := m.Lock(r.PathValue("id")); err != nil {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	})
}

// Jam makes a bike's lock stay shut the next time it is asked to open, or
// takes that back (demos and tests of the automatic payment cancellation).
// It fails once only, so a bike the operator resumes works again.
func (m *Mock) Jam(bikeID string, jammed bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.bikes[bikeID]; !ok {
		return fmt.Errorf("%w %s", ErrUnknownBike, bikeID)
	}
	if jammed {
		m.jammed[bikeID] = true
	} else {
		delete(m.jammed, bikeID)
	}
	return nil
}

// JamHandler serves POST /dev/vendor/bikes/{id}/jam with the body
// {"jammed": true|false}. Mock only, like LockHandler.
func (m *Mock) JamHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Jammed *bool `json:"jammed"`
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&body); err != nil || body.Jammed == nil {
			http.Error(w, `body must be {"jammed": true or false}`, http.StatusBadRequest)
			return
		}
		if err := m.Jam(r.PathValue("id"), *body.Jammed); err != nil {
			http.Error(w, err.Error(), http.StatusNotFound) // only an unknown bike is left
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

// SetBattery sets a bike's battery as if the manufacturer had measured it
// (demos and tests). The system sees it at its next status collection. During
// a ride the drain goes on from the new value.
func (m *Mock) SetBattery(bikeID string, percent int) error {
	if percent < 0 || percent > 100 {
		return fmt.Errorf("mock vendor: battery %d%% is outside 0-100", percent)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.bikes[bikeID]
	if !ok {
		return fmt.Errorf("%w %s", ErrUnknownBike, bikeID)
	}
	b.BatteryPercent = percent
	if _, riding := m.riding[bikeID]; riding {
		m.riding[bikeID] = m.cfg.Clock.Now()
	}
	return nil
}

// BatteryHandler serves POST /dev/vendor/bikes/{id}/battery with the body
// {"percent": 0..100}: the battery changes at the manufacturer, and the map
// shows it after the next status collection. Mock only, like LockHandler.
func (m *Mock) BatteryHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Percent *int `json:"percent"`
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&body); err != nil || body.Percent == nil || *body.Percent < 0 || *body.Percent > 100 {
			http.Error(w, `body must be {"percent": an integer 0-100}`, http.StatusBadRequest)
			return
		}
		if err := m.SetBattery(r.PathValue("id"), *body.Percent); err != nil {
			http.Error(w, err.Error(), http.StatusNotFound) // only an unknown bike is left: the range is checked above
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

// SetPosition moves a bike to a position on the campus map image, in pixels
// (demos and tests). It may lie outside the campus or the image. The system
// sees it at its next status collection.
func (m *Mock) SetPosition(bikeID string, x, y int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.bikes[bikeID]
	if !ok {
		return fmt.Errorf("%w %s", ErrUnknownBike, bikeID)
	}
	b.MapX, b.MapY = x, y
	return nil
}

// PositionHandler serves POST /dev/vendor/bikes/{id}/position with the body
// {"mapX": n, "mapY": n}: the bike moves at the manufacturer, and the screens
// show it after the next status collection. Mock only, like LockHandler.
func (m *Mock) PositionHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			MapX *int32 `json:"mapX"` // int32 like the bikes table
			MapY *int32 `json:"mapY"`
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&body); err != nil || body.MapX == nil || body.MapY == nil {
			http.Error(w, `body must be {"mapX": an integer, "mapY": an integer}`, http.StatusBadRequest)
			return
		}
		if err := m.SetPosition(r.PathValue("id"), int(*body.MapX), int(*body.MapY)); err != nil {
			http.Error(w, err.Error(), http.StatusNotFound) // only an unknown bike is left
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

// GetStatus returns the current state of one bike.
func (m *Mock) GetStatus(_ context.Context, bikeID string) (port.BikeStatus, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.down {
		return port.BikeStatus{}, ErrDown
	}
	b, ok := m.bikes[bikeID]
	if !ok {
		return port.BikeStatus{}, fmt.Errorf("%w %s", ErrUnknownBike, bikeID)
	}
	return m.status(bikeID, b, m.cfg.Clock.Now()), nil
}

// ListBikes returns all bikes.
func (m *Mock) ListBikes(_ context.Context) ([]port.BikeStatus, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.down {
		return nil, ErrDown
	}
	now := m.cfg.Clock.Now()
	out := make([]port.BikeStatus, 0, len(m.bikes))
	for id, b := range m.bikes {
		out = append(out, m.status(id, b, now))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].BikeID < out[j].BikeID })
	return out, nil
}

// Ping answers while the mock manufacturer is up.
func (m *Mock) Ping(context.Context) error {
	if m.isDown() {
		return ErrDown
	}
	return nil
}

// status is what the manufacturer reports for b at now. Callers hold m.mu.
func (m *Mock) status(id string, b *port.BikeStatus, now time.Time) port.BikeStatus {
	st := *b
	st.BatteryPercent = m.battery(id, b, now)
	return st
}

// battery is b's battery at now, after the drain of a ride in progress.
// Callers hold m.mu.
func (m *Mock) battery(id string, b *port.BikeStatus, now time.Time) int {
	since, riding := m.riding[id]
	if !riding {
		return b.BatteryPercent
	}
	return drained(b.BatteryPercent, now.Sub(since))
}

// drained is a battery of start percent after riding for ride.
func drained(start int, ride time.Duration) int {
	if start <= RideDrainFloor || ride <= 0 {
		return start
	}
	return max(RideDrainFloor, start-int(ride/time.Minute)*RideDrainPerMinute)
}

// notify sends n, unless an outage started while it waited for NotifyDelay.
func (m *Mock) notify(url string, n Notice) {
	if m.isDown() {
		return
	}
	body, _ := json.Marshal(n)
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		m.cfg.Log.Error("mock vendor notify", "err", err)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(hooksig.Header, hooksig.Sign(m.cfg.Secret, m.cfg.Clock.Now(), body))
	resp, err := m.cfg.HTTPClient.Do(req)
	if err != nil {
		m.cfg.Log.Warn("mock vendor notify failed", "err", err)
		return
	}
	_ = resp.Body.Close()
}
