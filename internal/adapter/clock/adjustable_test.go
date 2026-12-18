package clock_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"campusmobility/internal/adapter/clock"
	"campusmobility/internal/testkit"
)

func TestAdjustableMovesForwardAndBack(t *testing.T) {
	base := testkit.NewClock()
	c := clock.NewAdjustable(base)
	if !c.Now().Equal(base.Now()) {
		t.Fatalf("starts at %s, want the base %s", c.Now(), base.Now())
	}
	now, err := c.Advance(47 * time.Minute)
	if err != nil || !now.Equal(base.Now().Add(47*time.Minute)) || !c.Now().Equal(now) {
		t.Fatalf("advance: %s %v", now, err)
	}
	// The base keeps running under the offset.
	base.Advance(time.Second)
	if want := base.Now().Add(47 * time.Minute); !c.Now().Equal(want) {
		t.Fatalf("now %s, want %s", c.Now(), want)
	}
	for _, d := range []time.Duration{0, 59 * time.Second, -time.Minute, clock.MaxAdvance + time.Minute} {
		if _, err := c.Advance(d); !errors.Is(err, clock.ErrBadAdvance) {
			t.Errorf("advance %s: %v", d, err)
		}
	}
	if got := c.Reset(); !got.Equal(base.Now()) || !c.Now().Equal(base.Now()) {
		t.Fatalf("reset: %s, base %s", got, base.Now())
	}
}

func post(t *testing.T, h http.Handler, body string) (int, map[string]string) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/dev/clock/advance", strings.NewReader(body)))
	var out map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("body %q: %v", rec.Body.String(), err)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("content type %q", ct)
	}
	return rec.Code, out
}

func TestAdvanceHandler(t *testing.T) {
	base := testkit.NewClock()
	c := clock.NewAdjustable(base)
	h := c.AdvanceHandler()

	code, out := post(t, h, `{"minutes": 47}`)
	want := base.Now().Add(47 * time.Minute)
	if code != http.StatusOK || out["now"] != want.Format(time.RFC3339) {
		t.Fatalf("advance 47: %d %v, want %s", code, out, want.Format(time.RFC3339))
	}
	if code, _ := post(t, h, `{"minutes": 1440}`); code != http.StatusOK {
		t.Fatalf("a day: %d", code)
	}
	moved := c.Now()
	for _, body := range []string{``, `{}`, `{"minutes": 0}`, `{"minutes": -5}`, `{"minutes": 1441}`, `{"minutes": 1.5}`,
		`{"minutes": "47"}`, `{"minutes": 47, "hours": 1}`, `{"minutes": 9223372036854775807}`, `not json`} {
		code, out := post(t, h, body)
		if code != http.StatusBadRequest || out["code"] != "BAD_REQUEST" || out["message"] == "" {
			t.Errorf("body %q: %d %v", body, code, out)
		}
	}
	if !c.Now().Equal(moved) {
		t.Fatalf("a refused request moved the clock: %s, want %s", c.Now(), moved)
	}

	rec := httptest.NewRecorder()
	c.ResetHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/dev/clock/reset", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), base.Now().Format(time.RFC3339)) || !c.Now().Equal(base.Now()) {
		t.Fatalf("reset: %d %s", rec.Code, rec.Body.String())
	}
}
