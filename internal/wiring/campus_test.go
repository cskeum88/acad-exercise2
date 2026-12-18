package wiring

import (
	"context"
	"testing"

	"campusmobility/internal/domain/ops"
	"campusmobility/internal/testkit"
	"campusmobility/web"
)

// 함께 나가는 지도 설명: 읽히고, 개발용 자전거가 모두 캠퍼스 안에 있다. 지도를 바꾸면 자전거 위치도 맞춰야 한다.
func TestShippedCampusMap(t *testing.T) {
	c, err := ops.ParseCampus(web.CampusMap())
	if err != nil {
		t.Fatal(err)
	}
	bikes := DevBikeStatuses()
	if len(bikes) == 0 {
		t.Fatal("no development bikes")
	}
	for _, b := range bikes {
		if !c.Contains(b.MapX, b.MapY) {
			t.Errorf("%s at (%d, %d) stands outside the shipped campus boundary", b.BikeID, b.MapX, b.MapY)
		}
	}
	if c.Contains(-1, -1) {
		t.Error("a position outside the picture counts as campus")
	}
}

// 틀린 지도 설명이면 서버가 켜지지 않는다.
func TestBuildRefusesAWrongCampusMap(t *testing.T) {
	for raw, want := range map[string]string{``: "not a campus map", `<svg/>`: "not a campus map", `{"boundary": [[0,0],[10,0]]}`: "2 points"} {
		c := devConfig()
		c.CampusMap = []byte(raw)
		// A nil pool would panic if Build got as far as the database.
		app, err := Build(context.Background(), nil, testkit.NewClock(), c, discard())
		if app != nil {
			t.Fatalf("app built with %q", raw)
		}
		if ps := problems(t, err); !hasProblem(ps, "campus-map.json") || !hasProblem(ps, want) {
			t.Errorf("%q: %q, want campus-map.json and %q named", raw, ps, want)
		}
	}
}
