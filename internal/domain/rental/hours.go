package rental

import "time"

// koreaTime is Korean Standard Time. Korea has no daylight saving time, so a
// fixed +09:00 zone is exact and needs no time zone database on the server.
var koreaTime = time.FixedZone("KST", 9*60*60)

// Hours is when reservations are taken: Monday to Friday, Open ≤ time of day
// < Close in Korean time, except on public holidays (arch-story.md 예약·반납
// 규칙: 예약은 공휴일을 뺀 평일 08~22시, 반납은 언제나). Only new reservations are limited. Payment, unlock, the
// ride, the return and expiry go on at any hour, so a ride that started
// before Close ends whenever the rider locks the bike.
type Hours struct {
	Open  time.Duration // time of day in Korean time: 08:00
	Close time.Duration // 22:00, not included
	// Holidays take no reservations all day. The wiring fills them from the
	// holiday file; DefaultHours has none.
	Holidays Holidays
	// Anytime takes reservations at every hour. Development only
	// (RESERVE_ANYTIME): browser tests run at whatever time it is. The
	// production server refuses to start with it (wiring.Config.Check).
	Anytime bool
}

// DefaultHours returns weekdays 08:00 to 22:00, without any holiday.
func DefaultHours() Hours {
	return Hours{Open: 8 * time.Hour, Close: 22 * time.Hour}
}

// Allows reports whether a reservation may be made at t.
func (h Hours) Allows(t time.Time) bool {
	if h.Anytime {
		return true
	}
	k := t.In(koreaTime)
	if k.Weekday() == time.Saturday || k.Weekday() == time.Sunday || h.Holidays.Name(t) != "" {
		return false
	}
	midnight := time.Date(k.Year(), k.Month(), k.Day(), 0, 0, 0, 0, koreaTime)
	since := k.Sub(midnight)
	return since >= h.Open && since < h.Close
}
