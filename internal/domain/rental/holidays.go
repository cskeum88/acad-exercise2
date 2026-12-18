package rental

// 공휴일 (사용자 결정 12-15): 공휴일에는 새 예약을 받지 않는다. 목록은 코드 밖의 파일
// (HOLIDAYS_FILE, 기본 config/holidays.json)이고 앱을 켤 때 읽는다. 임시공휴일·선거일·학교 휴무일은
// 파일에 더하고 앱을 다시 켜면 반영된다.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

// Holidays are the dates without reservations, whatever weekday they fall on.
// The zero value has none.
type Holidays struct {
	// CoversUntil is the last date the list was made for ("2027-12-31").
	// Later holidays are simply not known yet.
	CoversUntil string
	names       map[string]string // "2026-12-25" → 기독탄신일
}

// Name returns the holiday's name at t in Korean time, or "".
func (h Holidays) Name(t time.Time) string { return h.names[koreanDate(t)] }

// Len is the number of dates in the list.
func (h Holidays) Len() int { return len(h.names) }

// EndsWithin reports whether the list runs out within d of now, so the next
// year's holidays must be added.
func (h Holidays) EndsWithin(now time.Time, d time.Duration) bool {
	return koreanDate(now.Add(d)) > h.CoversUntil
}

// ParseHolidays reads a holiday file:
//
//	{"coversUntil": "2027-12-31", "holidays": [{"date": "2026-12-25", "name": "기독탄신일"}]}
//
// A file with any mistake is refused as a whole, with every mistake named: a
// mistyped date would otherwise let people reserve on that holiday.
func ParseHolidays(raw []byte) (Holidays, error) {
	var f struct {
		CoversUntil string `json:"coversUntil"`
		Holidays    []struct {
			Date string `json:"date"`
			Name string `json:"name"`
		} `json:"holidays"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return Holidays{}, fmt.Errorf("not a holiday list: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Holidays{}, errors.New("not a holiday list: something follows the closing brace")
	}

	h := Holidays{CoversUntil: f.CoversUntil, names: make(map[string]string, len(f.Holidays))}
	var problems []string
	if !isDate(f.CoversUntil) {
		problems = append(problems, fmt.Sprintf("coversUntil %q: must be a date such as 2027-12-31", f.CoversUntil))
	}
	if len(f.Holidays) == 0 {
		problems = append(problems, "holidays: the list is empty")
	}
	for i, d := range f.Holidays {
		switch {
		case !isDate(d.Date):
			problems = append(problems, fmt.Sprintf("holidays[%d] date %q: must be a date such as 2026-12-25", i, d.Date))
			continue
		case strings.TrimSpace(d.Name) == "":
			problems = append(problems, fmt.Sprintf("holidays[%d] %s: has no name", i, d.Date))
		case h.names[d.Date] != "":
			problems = append(problems, fmt.Sprintf("holidays[%d] %s: is listed twice", i, d.Date))
		case d.Date > f.CoversUntil:
			problems = append(problems, fmt.Sprintf("holidays[%d] %s: is after coversUntil", i, d.Date))
		}
		h.names[d.Date] = d.Name
	}
	if len(problems) > 0 {
		return Holidays{}, errors.New(strings.Join(problems, "; "))
	}
	return h, nil
}

func isDate(s string) bool {
	_, err := time.Parse(time.DateOnly, s) // also refuses 2027-02-30 and 2027-2-6
	return err == nil
}

func koreanDate(t time.Time) string { return t.In(koreaTime).Format(time.DateOnly) }
