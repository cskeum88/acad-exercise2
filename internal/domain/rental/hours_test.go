package rental

import (
	"testing"
	"time"
)

// 예약은 평일 08~22시(한국 시각). 서버가 어느 시간대로 시각을 받든 한국 시각으로 판단한다.
func TestHoursAllows(t *testing.T) {
	h := DefaultHours()
	utc := time.UTC
	tests := []struct {
		name string
		at   time.Time
		want bool
	}{
		{"Mon 08:00:00", time.Date(2026, 12, 14, 8, 0, 0, 0, koreaTime), true},
		{"Mon 07:59:59.999", time.Date(2026, 12, 14, 7, 59, 59, 999e6, koreaTime), false},
		{"Wed 13:00", time.Date(2026, 12, 16, 13, 0, 0, 0, koreaTime), true},
		{"Fri 21:59:59.999", time.Date(2026, 12, 18, 21, 59, 59, 999e6, koreaTime), true},
		{"Fri 22:00:00", time.Date(2026, 12, 18, 22, 0, 0, 0, koreaTime), false},
		{"Fri 23:30", time.Date(2026, 12, 18, 23, 30, 0, 0, koreaTime), false},
		{"Sat 10:00", time.Date(2026, 12, 19, 10, 0, 0, 0, koreaTime), false},
		{"Sun 10:00", time.Date(2026, 12, 20, 10, 0, 0, 0, koreaTime), false},
		{"Tue 00:00", time.Date(2026, 12, 15, 0, 0, 0, 0, koreaTime), false},
		// The same instants given in UTC: KST is UTC+9.
		{"Sun 23:00 UTC = Mon 08:00 KST", time.Date(2026, 12, 20, 23, 0, 0, 0, utc), true},
		{"Sun 22:59:59 UTC = Mon 07:59:59 KST", time.Date(2026, 12, 20, 22, 59, 59, 0, utc), false},
		{"Fri 12:59:59 UTC = Fri 21:59:59 KST", time.Date(2026, 12, 18, 12, 59, 59, 0, utc), true},
		{"Fri 13:00 UTC = Fri 22:00 KST", time.Date(2026, 12, 18, 13, 0, 0, 0, utc), false},
		{"Fri 23:30 UTC = Sat 08:30 KST", time.Date(2026, 12, 18, 23, 30, 0, 0, utc), false},
	}
	for _, tt := range tests {
		if got := h.Allows(tt.at); got != tt.want {
			t.Errorf("%s: Allows = %v, want %v", tt.name, got, tt.want)
		}
		anytime := h
		anytime.Anytime = true
		if !anytime.Allows(tt.at) {
			t.Errorf("%s: Anytime must allow every hour", tt.name)
		}
	}
}

func TestDefaultConfigTakesReservationsOnWeekdays8To22(t *testing.T) {
	h := DefaultConfig().Hours
	if h.Open != 8*time.Hour || h.Close != 22*time.Hour || h.Anytime {
		t.Fatalf("default hours %+v", h)
	}
}
