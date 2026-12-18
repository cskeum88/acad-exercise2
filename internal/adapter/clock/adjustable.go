package clock

import (
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"time"

	"campusmobility/internal/port"
)

// Adjustable is the development-only clock (DEV_CLOCK_ADJUSTABLE=true): the
// base clock plus an offset that only grows while tests run, so a 47-minute
// ride can be shown on screen and in browser tests without waiting. The
// wiring gives this one clock to every module and mock adapter, so the
// rental times, the mock manufacturer's lock time, notification signatures
// and the periodic jobs all move together. The production server refuses
// the setting (wiring.Config.Check).
type Adjustable struct {
	base port.Clock

	mu     sync.Mutex
	offset time.Duration
}

var _ port.Clock = (*Adjustable)(nil)

// MaxAdvance is the most one request may move the clock: a day.
const MaxAdvance = 24 * time.Hour

// ErrBadAdvance means the clock was asked to move by a duration outside 1 minute .. MaxAdvance.
var ErrBadAdvance = errors.New("advance by 1 to 1440 whole minutes")

// NewAdjustable starts at the base clock's time.
func NewAdjustable(base port.Clock) *Adjustable {
	return &Adjustable{base: base}
}

// Now returns the base time plus the offset.
func (c *Adjustable) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.base.Now().Add(c.offset)
}

// Advance moves the clock forward by d (1 minute to MaxAdvance) and returns the new time.
func (c *Adjustable) Advance(d time.Duration) (time.Time, error) {
	if d < time.Minute || d > MaxAdvance {
		return time.Time{}, ErrBadAdvance
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.offset += d
	return c.base.Now().Add(c.offset), nil
}

// Reset brings the clock back to the base time and returns it. Rows written
// while the clock was ahead keep their later times, so it is for cleaning
// up after a test that has finished what it started, not for going back in
// the middle of a ride.
func (c *Adjustable) Reset() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.offset = 0
	return c.base.Now()
}

// Paths of the development routes. They exist only when the setting is on.
const (
	AdvancePath = "POST /dev/clock/advance"
	ResetPath   = "POST /dev/clock/reset"
)

type advanceRequest struct {
	Minutes *int `json:"minutes"`
}

type nowResponse struct {
	Now string `json:"now"` // RFC 3339
}

type problem struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// AdvanceHandler serves POST /dev/clock/advance with {"minutes": n}, 1..1440,
// and answers {"now": "<RFC 3339>"}.
func (c *Adjustable) AdvanceHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req advanceRequest
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10))
		dec.DisallowUnknownFields()
		// The range is checked on the minutes, before multiplying, so a huge
		// number cannot wrap around into a valid duration.
		if err := dec.Decode(&req); err != nil || req.Minutes == nil || *req.Minutes < 1 || *req.Minutes > int(MaxAdvance/time.Minute) {
			writeJSON(w, http.StatusBadRequest, problem{Code: "BAD_REQUEST", Message: `send {"minutes": n} with a whole n from 1 to 1440`})
			return
		}
		now, _ := c.Advance(time.Duration(*req.Minutes) * time.Minute) // in range: cannot fail
		writeJSON(w, http.StatusOK, nowResponse{Now: now.Format(time.RFC3339)})
	})
}

// ResetHandler serves POST /dev/clock/reset: browser tests put the clock
// back when they finish, so later tests (and their real-time checks such as
// the administrator's authenticator codes) see the real time again.
func (c *Adjustable) ResetHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, nowResponse{Now: c.Reset().Format(time.RFC3339)})
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
