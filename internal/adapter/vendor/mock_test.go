package vendor_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"campusmobility/internal/adapter/vendor"
	"campusmobility/internal/port"
	"campusmobility/internal/testkit"
)

// newMock has bikes B1 (battery 80) and B2 (battery 4) and sends no notices.
func newMock(t *testing.T) (*vendor.Mock, *testkit.Clock) {
	t.Helper()
	clk := testkit.NewClock()
	m := vendor.NewMock(vendor.MockConfig{Clock: clk, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}, []port.BikeStatus{
		{BikeID: "B1", MapX: 10, MapY: 20, BatteryPercent: 80},
		{BikeID: "B2", MapX: 30, MapY: 40, BatteryPercent: 4},
	})
	return m, clk
}

func battery(t *testing.T, m *vendor.Mock, id string) int {
	t.Helper()
	st, err := m.GetStatus(context.Background(), id)
	if err != nil {
		t.Fatalf("status %s: %v", id, err)
	}
	// ListBikes reports the same battery as GetStatus.
	list, err := m.ListBikes(context.Background())
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	for _, b := range list {
		if b.BikeID == id && b.BatteryPercent != st.BatteryPercent {
			t.Fatalf("%s: ListBikes says %d%%, GetStatus %d%%", id, b.BatteryPercent, st.BatteryPercent)
		}
	}
	return st.BatteryPercent
}

func TestSetBattery(t *testing.T) {
	m, _ := newMock(t)
	if err := m.SetBattery("B1", 0); err != nil || battery(t, m, "B1") != 0 {
		t.Fatalf("set 0: %v, battery %d", err, battery(t, m, "B1"))
	}
	if err := m.SetBattery("B1", 100); err != nil || battery(t, m, "B1") != 100 {
		t.Fatalf("set 100: %v", err)
	}
	for _, p := range []int{-1, 101} {
		if err := m.SetBattery("B1", p); err == nil || battery(t, m, "B1") != 100 {
			t.Errorf("set %d: err %v, want refused and unchanged", p, err)
		}
	}
	if err := m.SetBattery("B9", 50); !errors.Is(err, vendor.ErrUnknownBike) {
		t.Errorf("unknown bike: %v", err)
	}
}

func TestBatteryHandler(t *testing.T) {
	tests := []struct {
		name, bike, body string
		status, battery  int // battery of B1 afterwards
	}{
		{"sets the battery", "B1", `{"percent": 12}`, http.StatusNoContent, 12},
		{"zero", "B1", `{"percent": 0}`, http.StatusNoContent, 0},
		{"full", "B1", `{"percent": 100}`, http.StatusNoContent, 100},
		{"above 100", "B1", `{"percent": 101}`, http.StatusBadRequest, 80},
		{"negative", "B1", `{"percent": -5}`, http.StatusBadRequest, 80},
		{"not a whole number", "B1", `{"percent": 12.5}`, http.StatusBadRequest, 80},
		{"missing percent", "B1", `{}`, http.StatusBadRequest, 80},
		{"unknown field", "B1", `{"percent": 12, "volts": 36}`, http.StatusBadRequest, 80},
		{"not JSON", "B1", `percent=12`, http.StatusBadRequest, 80},
		{"too large a body", "B1", `{"percent": 12, "x": "` + strings.Repeat("a", 2000) + `"}`, http.StatusBadRequest, 80},
		{"unknown bike", "B9", `{"percent": 12}`, http.StatusNotFound, 80},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m, _ := newMock(t)
			mux := http.NewServeMux()
			mux.Handle("POST /dev/vendor/bikes/{id}/battery", m.BatteryHandler())
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/dev/vendor/bikes/"+tt.bike+"/battery", strings.NewReader(tt.body)))
			if rec.Code != tt.status {
				t.Fatalf("status %d, want %d (%s)", rec.Code, tt.status, rec.Body)
			}
			if got := battery(t, m, "B1"); got != tt.battery {
				t.Fatalf("B1 battery %d, want %d", got, tt.battery)
			}
		})
	}
}

// position returns where the manufacturer says a bike stands. ListBikes
// reports the same as GetStatus.
func position(t *testing.T, m *vendor.Mock, id string) [2]int {
	t.Helper()
	st, err := m.GetStatus(context.Background(), id)
	if err != nil {
		t.Fatalf("status %s: %v", id, err)
	}
	list, err := m.ListBikes(context.Background())
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	for _, b := range list {
		if b.BikeID == id && (b.MapX != st.MapX || b.MapY != st.MapY) {
			t.Fatalf("%s: ListBikes says (%d, %d), GetStatus (%d, %d)", id, b.MapX, b.MapY, st.MapX, st.MapY)
		}
	}
	return [2]int{st.MapX, st.MapY}
}

func TestSetPosition(t *testing.T) {
	m, _ := newMock(t)
	if err := m.SetPosition("B1", -40, 900); err != nil {
		t.Fatal(err)
	}
	if got := position(t, m, "B1"); got != [2]int{-40, 900} {
		t.Fatalf("B1 at %v, want (-40, 900)", got)
	}
	if got := position(t, m, "B2"); got != [2]int{30, 40} {
		t.Fatalf("B2 at %v: another bike moved", got)
	}
	if got := battery(t, m, "B1"); got != 80 {
		t.Fatalf("moving B1 changed its battery to %d%%", got)
	}
	if err := m.SetPosition("B9", 1, 2); !errors.Is(err, vendor.ErrUnknownBike) {
		t.Errorf("unknown bike: %v", err)
	}
}

func TestPositionHandler(t *testing.T) {
	stays := [2]int{10, 20}
	tests := []struct {
		name, bike, body string
		status           int
		at               [2]int // B1 afterwards
	}{
		{"moves the bike", "B1", `{"mapX": 300, "mapY": 200}`, http.StatusNoContent, [2]int{300, 200}},
		{"zero", "B1", `{"mapX": 0, "mapY": 0}`, http.StatusNoContent, [2]int{0, 0}},
		{"outside the picture", "B1", `{"mapX": -40, "mapY": 900}`, http.StatusNoContent, [2]int{-40, 900}},
		{"missing mapX", "B1", `{"mapY": 200}`, http.StatusBadRequest, stays},
		{"missing mapY", "B1", `{"mapX": 300}`, http.StatusBadRequest, stays},
		{"not a whole number", "B1", `{"mapX": 1.5, "mapY": 200}`, http.StatusBadRequest, stays},
		{"larger than the bikes table takes", "B1", `{"mapX": 3000000000, "mapY": 200}`, http.StatusBadRequest, stays},
		{"unknown field", "B1", `{"mapX": 300, "mapY": 200, "lat": 37}`, http.StatusBadRequest, stays},
		{"not JSON", "B1", `mapX=300`, http.StatusBadRequest, stays},
		{"too large a body", "B1", `{"mapX": 300, "mapY": 200, "x": "` + strings.Repeat("a", 2000) + `"}`, http.StatusBadRequest, stays},
		{"unknown bike", "B9", `{"mapX": 300, "mapY": 200}`, http.StatusNotFound, stays},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m, _ := newMock(t)
			mux := http.NewServeMux()
			mux.Handle("POST /dev/vendor/bikes/{id}/position", m.PositionHandler())
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/dev/vendor/bikes/"+tt.bike+"/position", strings.NewReader(tt.body)))
			if rec.Code != tt.status {
				t.Fatalf("status %d, want %d (%s)", rec.Code, tt.status, rec.Body)
			}
			if got := position(t, m, "B1"); got != tt.at {
				t.Fatalf("B1 at %v, want %v", got, tt.at)
			}
		})
	}
}

// A ridden bike loses 1% per full minute of the ride, measured with the
// clock port, and stops at 5%. Locking ends the drain.
func TestRideDrainsTheBattery(t *testing.T) {
	m, clk := newMock(t)
	ctx := context.Background()
	if err := m.Unlock(ctx, "B1", "r1"); err != nil {
		t.Fatal(err)
	}
	if got := battery(t, m, "B1"); got != 80 {
		t.Fatalf("at the unlock: %d%%, want 80", got)
	}
	clk.Advance(59 * time.Second)
	if got := battery(t, m, "B1"); got != 80 {
		t.Fatalf("before a full minute: %d%%, want 80", got)
	}
	clk.Advance(time.Second)
	if got := battery(t, m, "B1"); got != 79 {
		t.Fatalf("after 1 minute: %d%%, want 79", got)
	}
	// A repeated unlock request does not restart the drain.
	if err := m.Unlock(ctx, "B1", "r1"); err != nil {
		t.Fatal(err)
	}
	clk.Advance(29 * time.Minute)
	if got := battery(t, m, "B1"); got != 50 {
		t.Fatalf("after 30 minutes: %d%%, want 50", got)
	}
	clk.Advance(10 * time.Hour)
	if got := battery(t, m, "B1"); got != vendor.RideDrainFloor {
		t.Fatalf("after a long ride: %d%%, want the floor %d", got, vendor.RideDrainFloor)
	}
	if err := m.Lock("B1"); err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Hour)
	if got := battery(t, m, "B1"); got != vendor.RideDrainFloor {
		t.Fatalf("an hour after the lock: %d%%, want it kept at %d", got, vendor.RideDrainFloor)
	}
}

func TestLockKeepsTheDrainedBattery(t *testing.T) {
	m, clk := newMock(t)
	if err := m.Unlock(context.Background(), "B1", "r1"); err != nil {
		t.Fatal(err)
	}
	clk.Advance(12*time.Minute + 30*time.Second)
	if err := m.Lock("B1"); err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Hour)
	if got := battery(t, m, "B1"); got != 68 {
		t.Fatalf("after a 12-minute ride and an hour parked: %d%%, want 68", got)
	}
	// The next ride drains from there.
	if err := m.Unlock(context.Background(), "B1", "r2"); err != nil {
		t.Fatal(err)
	}
	clk.Advance(3 * time.Minute)
	if got := battery(t, m, "B1"); got != 65 {
		t.Fatalf("3 minutes into the next ride: %d%%, want 65", got)
	}
}

func TestBatteryChangedDuringARideDrainsFromTheNewValue(t *testing.T) {
	m, clk := newMock(t)
	if err := m.Unlock(context.Background(), "B1", "r1"); err != nil {
		t.Fatal(err)
	}
	clk.Advance(10 * time.Minute)
	if err := m.SetBattery("B1", 40); err != nil {
		t.Fatal(err)
	}
	if got := battery(t, m, "B1"); got != 40 {
		t.Fatalf("right after the change: %d%%, want 40", got)
	}
	clk.Advance(2 * time.Minute)
	if got := battery(t, m, "B1"); got != 38 {
		t.Fatalf("2 minutes later: %d%%, want 38", got)
	}
}

func TestBatteryAtOrBelowTheFloorIsNotDrained(t *testing.T) {
	m, clk := newMock(t)
	if err := m.Unlock(context.Background(), "B2", "r1"); err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Hour)
	if got := battery(t, m, "B2"); got != 4 {
		t.Fatalf("B2: %d%%, want 4 (already below the floor)", got)
	}
}

func TestUnknownBike(t *testing.T) {
	m, _ := newMock(t)
	if err := m.Unlock(context.Background(), "B9", "r1"); !errors.Is(err, vendor.ErrUnknownBike) {
		t.Errorf("unlock: %v", err)
	}
	if err := m.Lock("B9"); !errors.Is(err, vendor.ErrUnknownBike) {
		t.Errorf("lock: %v", err)
	}
	if _, err := m.GetStatus(context.Background(), "B9"); !errors.Is(err, vendor.ErrUnknownBike) {
		t.Errorf("status: %v", err)
	}
}

// A jammed lock takes the request but stays shut, sends no notice and drains
// no battery. It fails once; the next request opens it.
func TestJam(t *testing.T) {
	m, clk := newMock(t)
	ctx := context.Background()
	locked := func() bool {
		t.Helper()
		st, err := m.GetStatus(ctx, "B1")
		if err != nil {
			t.Fatal(err)
		}
		return st.Locked
	}
	if err := m.Jam("B1", true); err != nil {
		t.Fatal(err)
	}
	if err := m.Unlock(ctx, "B1", "r1"); err != nil {
		t.Fatalf("a jammed bike refuses the request: %v", err)
	}
	clk.Advance(10 * time.Minute)
	if got := battery(t, m, "B1"); !locked() || got != 80 {
		t.Fatalf("jammed: locked %v, battery %d%%; want locked and 80%%", locked(), got)
	}
	if err := m.Unlock(ctx, "B2", "r2"); err != nil {
		t.Fatal(err)
	}
	if st, _ := m.GetStatus(ctx, "B2"); st.Locked {
		t.Fatal("another bike stayed locked")
	}
	if err := m.Unlock(ctx, "B1", "r3"); err != nil || locked() {
		t.Fatalf("the next request: locked %v, %v", locked(), err)
	}
	if err := m.Jam("B9", true); !errors.Is(err, vendor.ErrUnknownBike) {
		t.Errorf("unknown bike: %v", err)
	}
}

func TestJamHandler(t *testing.T) {
	tests := []struct {
		name, bike, body string
		status           int
		opens            bool // B1 afterwards
	}{
		{"jams the bike", "B1", `{"jammed": true}`, http.StatusNoContent, false},
		{"repairs the bike", "B1", `{"jammed": false}`, http.StatusNoContent, true},
		{"missing jammed", "B1", `{}`, http.StatusBadRequest, true},
		{"not true or false", "B1", `{"jammed": 1}`, http.StatusBadRequest, true},
		{"unknown field", "B1", `{"jammed": true, "why": "rust"}`, http.StatusBadRequest, true},
		{"not JSON", "B1", `jammed`, http.StatusBadRequest, true},
		{"unknown bike", "B9", `{"jammed": true}`, http.StatusNotFound, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m, _ := newMock(t)
			mux := http.NewServeMux()
			mux.Handle("POST /dev/vendor/bikes/{id}/jam", m.JamHandler())
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/dev/vendor/bikes/"+tt.bike+"/jam", strings.NewReader(tt.body)))
			if rec.Code != tt.status {
				t.Fatalf("status %d, want %d (%s)", rec.Code, tt.status, rec.Body)
			}
			if err := m.Unlock(context.Background(), "B1", "r1"); err != nil {
				t.Fatal(err)
			}
			if st, _ := m.GetStatus(context.Background(), "B1"); st.Locked == tt.opens {
				t.Fatalf("locked %v after the unlock, want it to open: %v", st.Locked, tt.opens)
			}
		})
	}
}

// During an outage no request is answered, and none changes a bike: the lock
// stays shut and a jam waits for the next request that arrives.
func TestDownAnswersNothing(t *testing.T) {
	ctx := context.Background()
	requests := []struct {
		name string
		send func(*vendor.Mock) error
	}{
		{"unlock", func(m *vendor.Mock) error { return m.Unlock(ctx, "B1", "r1") }},
		{"unlock an unknown bike", func(m *vendor.Mock) error { return m.Unlock(ctx, "B9", "r1") }},
		{"status", func(m *vendor.Mock) error { _, err := m.GetStatus(ctx, "B1"); return err }},
		{"list", func(m *vendor.Mock) error { _, err := m.ListBikes(ctx); return err }},
		{"ping", func(m *vendor.Mock) error { return m.Ping(ctx) }},
	}
	for _, tt := range requests {
		t.Run(tt.name, func(t *testing.T) {
			m, clk := newMock(t)
			if err := tt.send(m); errors.Is(err, vendor.ErrDown) {
				t.Fatalf("before the outage: %v", err)
			}

			m, clk = newMock(t)
			if err := m.Jam("B1", true); err != nil {
				t.Fatal(err)
			}
			m.SetDown(true)
			if err := tt.send(m); !errors.Is(err, vendor.ErrDown) {
				t.Fatalf("during the outage: %v, want ErrDown", err)
			}
			clk.Advance(10 * time.Minute)
			m.SetDown(false)
			if err := m.Ping(ctx); err != nil {
				t.Fatalf("after the outage: %v", err)
			}
			if st, err := m.GetStatus(ctx, "B1"); err != nil || !st.Locked || st.BatteryPercent != 80 {
				t.Fatalf("after the outage: %+v, %v; want B1 locked at 80%%", st, err)
			}
			if err := m.Unlock(ctx, "B1", "r2"); err != nil {
				t.Fatal(err)
			}
			if st, _ := m.GetStatus(ctx, "B1"); !st.Locked {
				t.Fatal("the request during the outage used up the jam")
			}
		})
	}
}

// The bikes go on during an outage: a rider locks one by hand, batteries and
// positions change. The system sees it all when it asks afterwards.
func TestBikesGoOnDuringAnOutage(t *testing.T) {
	m, clk := newMock(t)
	ctx := context.Background()
	if err := m.Unlock(ctx, "B1", "r1"); err != nil {
		t.Fatal(err)
	}
	clk.Advance(12 * time.Minute)
	m.SetDown(true)
	lockedAt := clk.Now()
	if err := m.Lock("B1"); err != nil {
		t.Fatalf("lock by hand: %v", err)
	}
	if err := m.Lock("B9"); !errors.Is(err, vendor.ErrUnknownBike) {
		t.Errorf("lock an unknown bike: %v", err)
	}
	if err := errors.Join(m.SetBattery("B2", 55), m.SetPosition("B2", 7, 8), m.Jam("B2", true)); err != nil {
		t.Fatalf("battery, position and jam: %v", err)
	}
	clk.Advance(5 * time.Minute)
	m.SetDown(false)

	st, err := m.GetStatus(ctx, "B1")
	if err != nil {
		t.Fatal(err)
	}
	if !st.Locked || st.LockedAt == nil || !st.LockedAt.Equal(lockedAt) || st.BatteryPercent != 68 {
		t.Errorf("B1 %+v, want locked at %s with 68%%", st, lockedAt)
	}
	if err := m.Unlock(ctx, "B2", "r2"); err != nil {
		t.Fatal(err)
	}
	if st, _ := m.GetStatus(ctx, "B2"); st.BatteryPercent != 55 || st.MapX != 7 || st.MapY != 8 || !st.Locked {
		t.Errorf("B2 %+v, want 55%%, (7, 8) and jammed", st)
	}
}

// noticeLog is an HTTP transport that keeps the notices instead of sending them.
type noticeLog struct {
	mu     sync.Mutex
	events []string // "unlocked B1"
}

func (l *noticeLog) RoundTrip(r *http.Request) (*http.Response, error) {
	var n vendor.Notice
	if err := json.NewDecoder(r.Body).Decode(&n); err != nil {
		return nil, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, n.Event+" "+n.BikeID)
	return &http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody, Request: r}, nil
}

// No notice leaves during an outage, and a missed one is not sent later.
func TestNoNoticeDuringAnOutage(t *testing.T) {
	const delay = 10 * time.Second // synctest: no real waiting
	ctx := context.Background()
	unlock := func(t *testing.T, m *vendor.Mock) {
		t.Helper()
		if err := m.Unlock(ctx, "B1", "r1"); err != nil {
			t.Fatal(err)
		}
	}
	lock := func(t *testing.T, m *vendor.Mock) {
		t.Helper()
		if err := m.Lock("B1"); err != nil {
			t.Fatal(err)
		}
	}
	tests := []struct {
		name string
		do   func(*testing.T, *vendor.Mock)
		want []string
	}{
		{"no outage", func(t *testing.T, m *vendor.Mock) {
			unlock(t, m)
			m.Wait()
			lock(t, m)
		}, []string{"unlocked B1", "locked B1"}},
		{"locked during the outage", func(t *testing.T, m *vendor.Mock) {
			unlock(t, m)
			m.Wait()
			m.SetDown(true)
			lock(t, m)
			time.Sleep(2 * delay)
			m.SetDown(false)
		}, []string{"unlocked B1"}},
		{"locked during an outage that ends before the delay", func(t *testing.T, m *vendor.Mock) {
			unlock(t, m)
			m.Wait()
			m.SetDown(true)
			lock(t, m)
			time.Sleep(delay / 2)
			m.SetDown(false)
		}, []string{"unlocked B1"}},
		{"lock notice due during the outage", func(t *testing.T, m *vendor.Mock) {
			unlock(t, m)
			m.Wait()
			lock(t, m)
			time.Sleep(delay / 2)
			m.SetDown(true)
			time.Sleep(delay)
			m.SetDown(false)
		}, []string{"unlocked B1"}},
		{"unlock notice due during the outage", func(t *testing.T, m *vendor.Mock) {
			unlock(t, m)
			m.SetDown(true)
			time.Sleep(2 * delay)
			m.SetDown(false)
		}, nil},
		{"next ride after the outage", func(t *testing.T, m *vendor.Mock) {
			unlock(t, m)
			m.SetDown(true)
			lock(t, m)
			time.Sleep(2 * delay)
			m.SetDown(false)
			unlock(t, m)
		}, []string{"unlocked B1"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				sent := &noticeLog{}
				m := vendor.NewMock(vendor.MockConfig{
					NotifyURL: "http://system.test/hooks/vendor", NotifyDelay: delay,
					Clock: testkit.NewClock(), Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
					HTTPClient: &http.Client{Transport: sent},
				}, []port.BikeStatus{{BikeID: "B1", BatteryPercent: 80}})
				tt.do(t, m)
				time.Sleep(10 * delay) // long enough for anything late
				m.Wait()
				if !slices.Equal(sent.events, tt.want) {
					t.Errorf("notices %q, want %q", sent.events, tt.want)
				}
			})
		})
	}
}

func TestOutageHandler(t *testing.T) {
	tests := []struct {
		name, body string
		before     bool // down before the request
		status     int
		after      bool
	}{
		{"starts an outage", `{"down": true}`, false, http.StatusNoContent, true},
		{"ends an outage", `{"down": false}`, true, http.StatusNoContent, false},
		{"starts twice", `{"down": true}`, true, http.StatusNoContent, true},
		{"missing down", `{}`, true, http.StatusBadRequest, true},
		{"null", `{"down": null}`, true, http.StatusBadRequest, true},
		{"not true or false", `{"down": 1}`, false, http.StatusBadRequest, false},
		{"unknown field", `{"down": true, "why": "storm"}`, false, http.StatusBadRequest, false},
		{"not JSON", `down`, false, http.StatusBadRequest, false},
		{"too large a body", `{"down": true, "x": "` + strings.Repeat("a", 2000) + `"}`, false, http.StatusBadRequest, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m, _ := newMock(t)
			m.SetDown(tt.before)
			rec := httptest.NewRecorder()
			m.OutageHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/dev/vendor/outage", strings.NewReader(tt.body)))
			if rec.Code != tt.status {
				t.Fatalf("status %d, want %d (%s)", rec.Code, tt.status, rec.Body)
			}
			if got := errors.Is(m.Ping(context.Background()), vendor.ErrDown); got != tt.after {
				t.Fatalf("down %v afterwards, want %v", got, tt.after)
			}
		})
	}
}
