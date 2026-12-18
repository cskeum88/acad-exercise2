package skeleton_test

// 캠퍼스 밖 자전거 (7단계, F21, S7): 막지 않고 관리자 화면에 보인다 (arch-story.md "캠퍼스 밖 반납").
// 경계는 함께 나가는 지도 설명(web/src/campus/campus-map.json)의 것을 그대로 쓴다.

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"campusmobility/internal/entry/admin"
	"campusmobility/internal/entry/public"
	"campusmobility/internal/wiring"
	"campusmobility/web"
)

func (e *env) setPosition(bike string, x, y int) {
	e.t.Helper()
	r := e.call("", "POST", "/dev/vendor/bikes/"+bike+"/position", map[string]int{"mapX": x, "mapY": y}, nil)
	if r.status != http.StatusNoContent {
		e.t.Fatalf("move %s: %d %s", bike, r.status, r.body)
	}
}

// outside returns the numbers of the bikes the admin list marks as outside the campus.
func (o *operator) outside() []string {
	o.e.t.Helper()
	r := o.do("GET", "/admin/api/v1/bikes", nil)
	expect(o.e.t, r, http.StatusOK, "")
	var ids []string
	for _, b := range decode[admin.AdminBikeList](o.e.t, r).Bikes {
		if b.OutsideCampus {
			ids = append(ids, b.Id)
		}
	}
	return ids
}

func expectOutside(t *testing.T, o *operator, when string, want ...string) {
	t.Helper()
	if got := o.outside(); !slices.Equal(got, want) {
		t.Fatalf("%s: outside the campus %v, want %v", when, got, want)
	}
}

func TestBikesOutsideTheCampusAreShownAndNotBlocked(t *testing.T) {
	e := newAdminEnv(t, func(c *wiring.Config) { c.CampusMap = web.CampusMap() })
	o := e.operator()
	o.enroll()
	expectOutside(t, o, "at the start")

	// Moved at the manufacturer, B001 is marked after the next collection and still available to users.
	e.setPosition("B001", -50, 420)
	expectOutside(t, o, "before the collection")
	e.collect()
	expectOutside(t, o, "after the collection", "B001")
	if !available(t, e.userList(), "B001") {
		t.Fatal("B001 outside the campus is not available to users")
	}
	if r := e.reserve(userB, "B001"); r.State != public.PaymentPending {
		t.Fatalf("reservation of B001 outside the campus: %+v", r)
	}

	// B002 is ridden out of the campus and locked there: the return goes through as anywhere else.
	ride := e.ride(userA, "B002")
	e.setPosition("B002", 140, 5000)
	e.clock.Advance(12 * time.Minute)
	if err := e.app.MockVendor.Lock("B002"); err != nil {
		t.Fatal(err)
	}
	eventually(t, 5*time.Second, "B002 is returned outside the campus", func() bool {
		return e.rental(userA, ride.Id).State == public.Settled
	})
	e.collect()
	expectOutside(t, o, "after the return", "B001", "B002")
	if b := adminBike(t, decode[admin.AdminBikeList](t, o.do("GET", "/admin/api/v1/bikes", nil)), "B002"); b.Status != admin.AdminBikeStatusAvailable {
		t.Fatalf("B002 after its return %+v, want available", b)
	}

	// Brought back, they are not marked any more.
	e.setPosition("B001", 120, 420)
	e.setPosition("B002", 140, 430)
	e.collect()
	expectOutside(t, o, "after bringing them back")
}
