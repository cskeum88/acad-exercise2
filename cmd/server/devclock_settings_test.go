package main

import "testing"

// DEV_CLOCK_ADJUSTABLE=true 이면 개발 서버의 시계를 POST /dev/clock/advance 로 앞으로 옮길 수 있다 (화면 시험용).
// 기본은 꺼짐. true·false 밖의 값은 설정 문제이고, 운영 서버는 켜지지 않는다.
func TestLoadSettingsDevClockAdjustable(t *testing.T) {
	for env, want := range map[string]bool{"": false, "false": false, "true": true} {
		s, err := loadSettings(envOf(map[string]string{"DEV_CLOCK_ADJUSTABLE": env}))
		if err != nil {
			t.Fatalf("DEV_CLOCK_ADJUSTABLE=%q: %v", env, err)
		}
		if got := s.cfg.DevClockAdjustable; got != want {
			t.Errorf("DEV_CLOCK_ADJUSTABLE=%q: adjustable %v, want %v", env, got, want)
		}
	}

	_, err := loadSettings(envOf(map[string]string{"DEV_CLOCK_ADJUSTABLE": "yes"}))
	if ps := problemsOf(t, err); !mentions(ps, `DEV_CLOCK_ADJUSTABLE="yes"`) {
		t.Errorf("typo not reported: %q", ps)
	}

	_, err = loadSettings(envOf(map[string]string{
		"APP_ENV":              "production",
		"DEV_CLOCK_ADJUSTABLE": "true",
	}))
	ps := problemsOf(t, err)
	if !mentions(ps, "DEV_CLOCK_ADJUSTABLE is set") || !mentions(ps, "ADAPTER_PG=mock") {
		t.Errorf("production must refuse the adjustable clock among its other problems: %q", ps)
	}
}
