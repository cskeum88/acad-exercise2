// Package clock holds the clock adapters.
package clock

import (
	"time"

	"campusmobility/internal/port"
)

// System is the real clock.
type System struct{}

var _ port.Clock = System{}

// Now returns the current time.
func (System) Now() time.Time { return time.Now() }
