package feerule

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

const m = time.Minute

// 표 기반 요금 테스트 (implementation-plan.md 3단계: "47분 = 1,600원").
// 기본 규칙: 30분 1,000원 선결제, 넘으면 10분마다 300원 (10분이 안 돼도 올림), 최대 20,000원.
func TestFareDefault(t *testing.T) {
	r := Default()
	cases := []struct {
		ride time.Duration
		want int64
	}{
		{-time.Second, 1000}, // 잠근 시각이 앞서도 기본 요금
		{0, 1000},
		{1 * m, 1000},
		{29 * m, 1000},
		{30 * m, 1000},             // 30분까지는 선결제로 끝
		{30*m + time.Second, 1300}, // 1초 넘어도 10분으로 올림
		{31 * m, 1300},
		{40 * m, 1300},
		{40*m + time.Second, 1600},
		{47 * m, 1600}, // arch-story.md 예시: 47분 = 1,600원
		{60 * m, 1900},
		{660 * m, 19900},               // 초과 63단위: 1,000 + 18,900
		{660*m + time.Second, 20000},   // 64단위면 20,200원이지만 최대 요금
		{24 * time.Hour, 20000},        // 반납 통보가 없어도 끝없이 늘지 않는다
		{100 * 24 * time.Hour, 20000},  // 아주 길어도
		{30*m + time.Nanosecond, 1300}, // 단위 경계는 나노초까지
	}
	for _, c := range cases {
		if got := r.Fare(c.ride); got != c.want {
			t.Errorf("Fare(%s) = %d, want %d", c.ride, got, c.want)
		}
	}
}

// 기본값이 아닌 규칙: 20분 1,500원, 5분마다 500원, 최대 4,000원.
func TestFareOtherRule(t *testing.T) {
	r := Rule{Base: 20 * m, BaseKRW: 1500, Unit: 5 * m, UnitKRW: 500, MaxKRW: 4000, Hold: 8 * m}
	cases := []struct {
		ride time.Duration
		want int64
	}{
		{0, 1500},
		{20 * m, 1500},
		{20*m + time.Second, 2000},
		{25 * m, 2000},
		{26 * m, 2500},
		{30 * m, 2500},
		{30*m + time.Second, 3000},
		{47 * m, 4000}, // 6단위면 4,500원이지만 최대 요금
	}
	for _, c := range cases {
		if got := r.Fare(c.ride); got != c.want {
			t.Errorf("Fare(%s) = %d, want %d", c.ride, got, c.want)
		}
	}
	// 추가 요금 0원: 아무리 타도 기본 요금
	free := Rule{Base: 30 * m, BaseKRW: 1000, Unit: 10 * m, UnitKRW: 0, MaxKRW: 1000, Hold: 5 * m}
	if got := free.Fare(5 * time.Hour); got != 1000 {
		t.Errorf("no extra fare: %d", got)
	}
}

func TestMinutes(t *testing.T) {
	cases := map[time.Duration]int{
		-time.Second:                 0,
		0:                            0,
		time.Second:                  1,
		time.Minute:                  1,
		12*time.Minute + time.Second: 13,
		47 * time.Minute:             47,
	}
	for d, want := range cases {
		if got := Minutes(d); got != want {
			t.Errorf("Minutes(%s) = %d, want %d", d, got, want)
		}
	}
}

// 저장 형식은 파일과 같은 모양이고, 저장한 것을 그대로 다시 읽는다.
func TestStoredRoundTrip(t *testing.T) {
	set := Set{Bike: Rule{Base: 20 * m, BaseKRW: 1500, Unit: 5 * m, UnitKRW: 500, MaxKRW: 30000, Hold: 8 * m}}
	b, err := json.Marshal(set)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"bike":{"baseMinutes":20,"baseKrw":1500,"unitMinutes":5,"unitKrw":500,"maxKrw":30000,"holdMinutes":8}}`
	if string(b) != want {
		t.Fatalf("stored as %s, want %s", b, want)
	}
	for name, decode := range map[string]func([]byte) (Set, error){"stored": decodeStored, "file": Parse} {
		got, err := decode(b)
		if err != nil || got != set {
			t.Errorf("%s: %+v, %v; want %+v", name, got, err, set)
		}
	}
}

// 저장된 버전은 오늘의 상한·하한을 다시 적용하지 않는다 (그 버전에 고정된 이용 건이
// 계속 읽혀야 한다). 요금을 계산할 수 없는 것만 거절한다.
func TestDecodeStored(t *testing.T) {
	old := `{"bike":{"baseMinutes":300,"baseKrw":55,"unitMinutes":10,"unitKrw":3,"maxKrw":10,"holdMinutes":45}}`
	if got, err := decodeStored([]byte(old)); err != nil || got.Bike.Base != 300*m || got.Bike.BaseKRW != 55 {
		t.Errorf("a stored rule outside today's bounds: %+v, %v", got, err)
	}
	for _, bad := range []string{
		`not json`,
		`{}`,
		`{"bike":{"baseMinutes":30,"baseKrw":1000,"unitMinutes":0,"unitKrw":300,"maxKrw":20000,"holdMinutes":5}}`,
		`{"bike":{"baseMinutes":0,"baseKrw":1000,"unitMinutes":10,"unitKrw":300,"maxKrw":20000,"holdMinutes":5}}`,
		`{"bike":{"baseMinutes":30,"baseKrw":1000,"unitMinutes":10,"unitKrw":300,"maxKrw":20000,"holdMinutes":0}}`,
	} {
		if _, err := decodeStored([]byte(bad)); err == nil || !strings.Contains(err.Error(), "stored fee rule") {
			t.Errorf("decodeStored(%s): %v, want an error", bad, err)
		}
	}
}

// The server reads the file every 2 seconds unless told otherwise.
func TestWatcherDefaultInterval(t *testing.T) {
	if w := NewWatcher(nil, nil, nil, "config/fee-rules.json", 0); w.every != PollEvery || PollEvery > 5*time.Second {
		t.Fatalf("interval %s (PollEvery %s): a change must be live within 10 seconds", w.every, PollEvery)
	}
	if w := NewWatcher(nil, nil, nil, "config/fee-rules.json", time.Second); w.every != time.Second {
		t.Fatalf("interval %s", w.every)
	}
}
