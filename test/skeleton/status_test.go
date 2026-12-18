package skeleton_test

// 5단계 상태 수집 (F33): 제조사의 배터리 변화가 주기 작업의 수집으로 목록에 반영된다.
// 끝났다는 기준 "배터리 변화가 목록에 반영"을 실제 HTTP 핸들러, 모듈, DB, 모의 제조사로 확인한다.

import (
	"context"
	"net/http"
	"testing"
	"time"

	"campusmobility/internal/entry/public"
)

func bikeOf(t *testing.T, list public.BikeList, id string) public.Bike {
	t.Helper()
	for _, b := range list.Bikes {
		if b.Id == id {
			return b
		}
	}
	t.Fatalf("bike %s not in the list", id)
	return public.Bike{}
}

func (e *env) setBattery(bike string, percent int) {
	e.t.Helper()
	r := e.call("", "POST", "/dev/vendor/bikes/"+bike+"/battery", map[string]int{"percent": percent}, nil)
	if r.status != http.StatusNoContent {
		e.t.Fatalf("set battery of %s: %d %s", bike, r.status, r.body)
	}
}

func (e *env) collect() {
	e.t.Helper()
	if err := e.app.Discovery.CollectStatus(context.Background()); err != nil {
		e.t.Fatalf("collect: %v", err)
	}
}

// 모의 제조사에서 배터리를 바꾸면, 다음 수집 뒤 GET /api/v1/bikes 가 새 값을 보이고 버전(ETag)이 바뀐다.
func TestBatteryChangeReachesTheBikeList(t *testing.T) {
	e := newEnv(t)
	first := e.call("", "GET", "/api/v1/bikes", nil, nil) // the list needs no login
	expect(t, first, http.StatusOK, "")
	before := decode[public.BikeList](t, first)
	etag := first.header.Get("ETag")
	if b := bikeOf(t, before, "B009"); b.BatteryPercent != 99 {
		t.Fatalf("B009 starts at %d%%, want 99", b.BatteryPercent)
	}

	e.setBattery("B009", 12)
	// Only the collection brings it in: until then the list has not changed.
	expect(t, e.call("", "GET", "/api/v1/bikes", nil, map[string]string{"If-None-Match": etag}), http.StatusNotModified, "")

	e.collect()
	res := e.call("", "GET", "/api/v1/bikes", nil, map[string]string{"If-None-Match": etag})
	expect(t, res, http.StatusOK, "")
	after := decode[public.BikeList](t, res)
	if after.Version <= before.Version || res.header.Get("ETag") == etag {
		t.Fatalf("version %d→%d etag %s→%s: screens would not see the change", before.Version, after.Version, etag, res.header.Get("ETag"))
	}
	if b := bikeOf(t, after, "B009"); b.BatteryPercent != 12 || !b.Available {
		t.Fatalf("B009 = %+v, want 12%% and still available", b)
	}
	if b := bikeOf(t, after, "B010"); b.BatteryPercent != 70 {
		t.Fatalf("B010 = %+v: another bike changed", b)
	}

	// The time of the report comes from the clock port.
	var reported time.Time
	if err := e.pool.QueryRow(context.Background(), `SELECT status_reported_at FROM bikes WHERE id = 'B009'`).Scan(&reported); err != nil {
		t.Fatal(err)
	}
	if !reported.Equal(e.clock.Now()) {
		t.Fatalf("reported at %v, want the clock's %v", reported, e.clock.Now())
	}

	// Another collection without a change keeps the version: 304 again.
	e.clock.Advance(time.Minute)
	e.collect()
	expect(t, e.call("", "GET", "/api/v1/bikes", nil, map[string]string{"If-None-Match": res.header.Get("ETag")}), http.StatusNotModified, "")
}

// 타는 동안 모의 제조사의 배터리가 1분에 1%씩 줄고, 수집하면 목록에 보인다 (가짜 시계, 기다리지 않음).
func TestRideDrainReachesTheBikeList(t *testing.T) {
	e := newEnv(t)
	e.ride(userA, "B004") // battery 64

	e.clock.Advance(30 * time.Minute)
	e.collect()
	b := bikeOf(t, decode[public.BikeList](t, e.call("", "GET", "/api/v1/bikes", nil, nil)), "B004")
	if b.BatteryPercent != 34 || b.Available {
		t.Fatalf("B004 after a 30-minute ride = %+v, want 34%% and in use", b)
	}
}

// 상태 수집용 경로는 모의 제조사의 것이다: 잘못된 값과 없는 자전거는 거절한다.
func TestBatteryDevRouteRefusesBadInput(t *testing.T) {
	e := newEnv(t)
	for _, tt := range []struct {
		bike   string
		body   any
		status int
	}{
		{"B001", map[string]int{"percent": 101}, http.StatusBadRequest},
		{"B001", map[string]string{"percent": "50"}, http.StatusBadRequest},
		{"B999", map[string]int{"percent": 50}, http.StatusNotFound},
	} {
		if r := e.call("", "POST", "/dev/vendor/bikes/"+tt.bike+"/battery", tt.body, nil); r.status != tt.status {
			t.Errorf("%s %v: %d, want %d", tt.bike, tt.body, r.status, tt.status)
		}
	}
}
