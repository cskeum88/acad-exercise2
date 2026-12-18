package rental

import (
	"os"
	"strings"
	"testing"
	"time"
)

func shippedHolidays(t *testing.T) Holidays {
	t.Helper()
	raw, err := os.ReadFile("../../../config/holidays.json")
	if err != nil {
		t.Fatal(err)
	}
	h, err := ParseHolidays(raw)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// 함께 나가는 목록이 2027년 월력요항의 수와 맞는다: 공휴일 24일, 일요일과 겹치지 않는 날 20일(일요일 52일과 더해 72일).
func TestShippedHolidayList(t *testing.T) {
	h := shippedHolidays(t)
	all, notSunday := 0, 0
	for d := time.Date(2027, 1, 1, 12, 0, 0, 0, koreaTime); d.Year() == 2027; d = d.AddDate(0, 0, 1) {
		name := h.Name(d)
		if name == "" {
			continue
		}
		all++
		if d.Weekday() != time.Sunday {
			notSunday++
		}
		// 대체공휴일은 쉬는 날이 겹쳐 생기므로 언제나 평일이다.
		if strings.HasPrefix(name, "대체공휴일") && (d.Weekday() == time.Saturday || d.Weekday() == time.Sunday) {
			t.Errorf("%s %s falls on a %s", d.Format(time.DateOnly), name, d.Weekday())
		}
	}
	if all != 24 || notSunday != 20 {
		t.Errorf("2027: %d holidays, %d not on a Sunday; want 24 and 20", all, notSunday)
	}
	if h.CoversUntil != "2027-12-31" || h.Len() != 25 {
		t.Errorf("covers until %s with %d dates", h.CoversUntil, h.Len())
	}
}

func TestHoursOnHolidays(t *testing.T) {
	h := DefaultHours()
	h.Holidays = shippedHolidays(t)
	tests := []struct {
		name string
		at   time.Time
		want bool
	}{
		{"성탄절 전날 (목) 21:59", time.Date(2026, 12, 24, 21, 59, 0, 0, koreaTime), true},
		{"성탄절 (금) 10:00", time.Date(2026, 12, 25, 10, 0, 0, 0, koreaTime), false},
		{"성탄절 다음 월요일 08:00", time.Date(2026, 12, 28, 8, 0, 0, 0, koreaTime), true},
		{"새해 첫날 (금) 10:00", time.Date(2027, 1, 1, 10, 0, 0, 0, koreaTime), false},
		{"설날 대체공휴일 (화) 10:00", time.Date(2027, 2, 9, 10, 0, 0, 0, koreaTime), false},
		{"설 연휴가 끝난 수요일 10:00", time.Date(2027, 2, 10, 10, 0, 0, 0, koreaTime), true},
		// 날짜는 한국 시각으로 본다: UTC로는 아직 12월 24일이다.
		{"Thu 23:30 UTC = 성탄절 08:30 KST", time.Date(2026, 12, 24, 23, 30, 0, 0, time.UTC), false},
		{"Sun 23:30 UTC = 성탄절 다음 월요일 08:30 KST", time.Date(2026, 12, 27, 23, 30, 0, 0, time.UTC), true},
	}
	for _, tt := range tests {
		if got := h.Allows(tt.at); got != tt.want {
			t.Errorf("%s: Allows = %v, want %v", tt.name, got, tt.want)
		}
		anytime := h
		anytime.Anytime = true
		if !anytime.Allows(tt.at) {
			t.Errorf("%s: Anytime must allow holidays too", tt.name)
		}
	}
}

// 틀린 파일은 통째로 거절하고 틀린 곳을 모두 알린다.
func TestParseHolidaysRefusals(t *testing.T) {
	tests := []struct {
		name, raw string
		want      []string
	}{
		{"not JSON", `holidays`, []string{"not a holiday list"}},
		{"unknown field", `{"coversUntil":"2027-12-31","days":[]}`, []string{"days"}},
		{"two documents", `{"coversUntil":"2027-12-31","holidays":[{"date":"2027-01-01","name":"a"}]} {}`, []string{"closing brace"}},
		{"nothing in it", `{}`, []string{"coversUntil", "empty"}},
		{"every mistake at once", `{"coversUntil":"2027-12-31","holidays":[
			{"date":"2027-02-30","name":"a"}, {"date":"2027-1-1","name":"a"}, {"date":"2027-03-01","name":" "},
			{"date":"2027-05-05","name":"a"}, {"date":"2027-05-05","name":"b"}, {"date":"2028-01-01","name":"a"}]}`,
			[]string{`holidays[0] date "2027-02-30"`, `holidays[1] date "2027-1-1"`, "holidays[2] 2027-03-01: has no name",
				"holidays[4] 2027-05-05: is listed twice", "holidays[5] 2028-01-01: is after coversUntil"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, err := ParseHolidays([]byte(tt.raw))
			if err == nil || h.Len() != 0 {
				t.Fatalf("accepted: %+v", h)
			}
			for _, w := range tt.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("missing %q in %q", w, err)
				}
			}
		})
	}
}

func TestHolidayListEndsWithin(t *testing.T) {
	h := shippedHolidays(t)
	const sixty = 60 * 24 * time.Hour
	if h.EndsWithin(time.Date(2027, 11, 1, 12, 0, 0, 0, koreaTime), sixty) {
		t.Error("60 days after 2027-11-01 is 2027-12-31, still covered")
	}
	if !h.EndsWithin(time.Date(2027, 11, 2, 12, 0, 0, 0, koreaTime), sixty) {
		t.Error("60 days after 2027-11-02 is past the list")
	}
}
