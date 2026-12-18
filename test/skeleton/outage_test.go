package skeleton_test

// 8-2단계 연동 장애 (docs/implementation-plan.md 2장, F41·F43, AD-A002).
//
//   - 제조사나 PG가 2번 연속 응답하지 않으면 새 예약만 막고, 한 번 응답하면 바로 푼다. 서버를 다시 켜도 이어진다
//   - 이미 예약했거나 타고 있는 건의 결제, 잠금 해제, 반납은 계속 처리한다
//   - 반납 통보가 오지 않아도 1분마다 조회해 반납되고, 요금은 잠근 시각으로 정해진다
//   - 응답하지 않는 곳 하나가 다른 일을 붙잡지 않는다

import (
	"context"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"campusmobility/internal/adapter/pg"
	"campusmobility/internal/domain/rental"
	"campusmobility/internal/entry/public"
	"campusmobility/internal/port"
)

// ---- helpers ----

// outsideSystems are the two systems a new rental needs, with their switch.
var outsideSystems = []struct {
	name string
	kind rental.AlertKind
	down func(e *env, down bool)
}{
	{"manufacturer", rental.AlertVendorDown, func(e *env, down bool) { e.app.MockVendor.SetDown(down) }},
	{"PG", rental.AlertPGDown, func(e *env, down bool) { e.app.MockPG.SetDown(down) }},
}

// watch is one round of the periodic job: do both answer, what is abnormal.
func (e *env) watch() {
	e.t.Helper()
	e.app.Rentals.CheckConnections(context.Background())
	if err := e.app.Rentals.RecordAlerts(context.Background()); err != nil {
		e.t.Fatal(err)
	}
}

// bikeList asks for the list with the ETag the caller has seen, "" for none.
func (e *env) bikeList(seen string) resp {
	e.t.Helper()
	return e.call("", "GET", "/api/v1/bikes", nil, map[string]string{"If-None-Match": seen})
}

// wantPaused checks what the list says and what a reservation is answered.
// It reserves and cancels when reservations are taken.
func (e *env) wantPaused(when string, want bool, user, bike string) {
	e.t.Helper()
	list := e.bikeList("")
	expect(e.t, list, http.StatusOK, "")
	if got := decode[public.BikeList](e.t, list).ReservationsPaused; got != want {
		e.t.Fatalf("%s: the list says paused %v, want %v", when, got, want)
	}
	res := e.reserveRaw(user, bike)
	if want {
		expect(e.t, res, http.StatusServiceUnavailable, rental.ErrReservationsPaused.Code)
		return
	}
	expect(e.t, res, http.StatusCreated, "")
	e.cancelled(user, decode[public.Rental](e.t, res).Id)
}

// ---- 새 예약 막기와 풀기 ----

func TestOutagePausesNewReservationsOnly(t *testing.T) {
	for _, sys := range outsideSystems {
		t.Run(sys.name, func(t *testing.T) {
			e := newEnv(t)
			e.watch()
			open := e.bikeList("")
			expect(t, e.bikeList(open.header.Get("ETag")), http.StatusNotModified, "")

			sys.down(e, true)
			e.watch()
			if e.app.Rentals.ReservationsPaused() || len(e.openAlerts()) != 0 {
				t.Fatal("paused after one failure: a short break must not stop reservations")
			}
			e.watch()
			rentals := e.count("rentals")
			e.wantPaused("after two failures", true, userA, "B001")
			if n := e.count("rentals"); n != rentals {
				t.Fatalf("a refused reservation left %d rentals, want %d", n, rentals)
			}
			// 자전거 목록은 그대로여도 화면은 막힌 것을 안다.
			paused := e.bikeList(open.header.Get("ETag"))
			expect(t, paused, http.StatusOK, "")
			expect(t, e.bikeList(paused.header.Get("ETag")), http.StatusNotModified, "")
			e.wantAlert(sys.kind, "", "")

			e.watch() // it goes on: still one alert
			e.wantAlert(sys.kind, "", "")

			sys.down(e, false)
			e.watch()
			expect(t, e.bikeList(paused.header.Get("ETag")), http.StatusOK, "")
			e.wantPaused("after one answer", false, userA, "B001")
			e.wantNoAlerts("after the answer")
		})
	}
}

// 실패가 이어지지 않으면 막지 않는다. 한쪽이 돌아와도 다른 쪽이 끊겨 있으면 계속 막는다.
func TestOutageCountsFailuresInARowPerSystem(t *testing.T) {
	e := newEnv(t)
	vendor, payment := outsideSystems[0], outsideSystems[1]
	for range 3 {
		vendor.down(e, true)
		e.watch()
		e.wantPausedNow("one failure after an answer", false)
		vendor.down(e, false)
		e.watch()
	}
	// One failure of each in turn is not two of one.
	vendor.down(e, true)
	e.watch()
	vendor.down(e, false)
	payment.down(e, true)
	e.watch()
	e.wantPausedNow("failures that were not in a row", false)

	vendor.down(e, true)
	e.watch()
	e.watch()
	e.wantPausedNow("both down", true)
	payment.down(e, false)
	e.watch()
	e.wantPausedNow("the manufacturer is still down", true)
	e.wantAlert(rental.AlertVendorDown, "", "")
	vendor.down(e, false)
	e.watch()
	e.wantPausedNow("both answer", false)
}

func (e *env) wantPausedNow(when string, want bool) {
	e.t.Helper()
	if got := e.app.Rentals.ReservationsPaused(); got != want {
		e.t.Fatalf("%s: paused %v, want %v", when, got, want)
	}
}

// 장애 중에 서버를 다시 켜면 응답을 받을 때까지 계속 막는다.
func TestOutageSurvivesARestart(t *testing.T) {
	e := newEnv(t)
	e.app.MockPG.SetDown(true)
	e.watch()
	e.watch()

	again := e.restart(nil) // its mock PG answers
	again.wantPausedNow("before the job runs", false)
	if err := again.app.Rentals.ResumeAfterRestart(context.Background()); err != nil {
		t.Fatal(err)
	}
	again.wantPaused("before the first answer", true, userA, "B001")
	again.app.MockPG.SetDown(true)
	again.watch()
	again.wantPausedNow("one more failure", true)
	again.app.MockPG.SetDown(false)
	again.watch()
	again.wantPaused("after the answer", false, userA, "B001")
	again.wantNoAlerts("after the answer")
}

// 서버가 꺼지면서 끊긴 확인은 장애가 아니다.
func TestStoppingTheServerIsNoOutage(t *testing.T) {
	e := newEnv(t)
	svc := e.rentalsOn(&silentPG{Mock: e.app.MockPG}, e.app.MockVendor)
	for range 3 {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { svc.CheckConnections(ctx); close(done) }()
		cancel()
		<-done
	}
	if svc.ReservationsPaused() {
		t.Fatal("a stopping server took its own cancel for an outage")
	}
}

// ---- 진행 중인 건은 계속 ----

// PG가 끊긴 동안에도 예약해 둔 사람은 잠금을 풀고, 타고, 반납한다.
func TestRidesGoOnWhileThePGIsDown(t *testing.T) {
	e := newEnv(t)
	r := e.payReserved(userA, "B001")
	e.app.MockPG.SetDown(true)
	e.watch()
	e.watch()
	e.wantPaused("the PG is down", true, userB, "B002")

	expect(t, e.unlock(userA, r.Id, "B001"), http.StatusAccepted, "")
	eventually(t, 5*time.Second, "the ride starts", func() bool { return e.state(r.Id) == rental.InUse })
	e.clock.Advance(10 * time.Minute)
	if err := e.app.MockVendor.Lock("B001"); err != nil {
		t.Fatal(err)
	}
	eventually(t, 5*time.Second, "the ride ends", func() bool { return e.state(r.Id) == rental.Settled })
	if got := e.rental(userA, r.Id); *got.FareKrw != 1000 {
		t.Fatalf("fare %d", *got.FareKrw)
	}
}

// 제조사가 끊긴 동안에도 예약해 둔 사람은 결제하고, 취소한다.
func TestPayingGoesOnWhileTheManufacturerIsDown(t *testing.T) {
	e := newEnv(t)
	r := e.reserve(userA, "B001")
	e.app.MockVendor.SetDown(true)
	e.watch()
	e.watch()
	expect(t, e.pay(userA, r.Id, pg.MockAuthOK), http.StatusOK, "")
	if got := e.cancelled(userA, r.Id); *got.CreditedKrw != 1000 {
		t.Fatalf("credited %d", *got.CreditedKrw)
	}
}

// 장애 중에 잠근 자전거: 통보는 오지 않고, 제조사가 돌아오면 1분 안의 조회로 반납된다.
// 요금은 시스템이 안 시각(100분 뒤)이 아니라 잠근 시각(47분)으로 정해진다 (F41).
func TestReturnDuringAnOutageIsFoundByAsking(t *testing.T) {
	e := newEnv(t)
	r := e.ride(userA, "B001")
	e.app.MockVendor.Wait()
	e.clock.Advance(47 * time.Minute)
	e.app.MockVendor.SetDown(true)
	if err := e.app.MockVendor.Lock("B001"); err != nil {
		t.Fatal(err)
	}
	lockedAt := e.clock.Now()
	e.app.MockVendor.Wait()
	for range 53 {
		e.clock.Advance(time.Minute)
		e.checkDue()
	}
	e.wantState("while nobody answers", r.Id, rental.InUse)
	if got := e.rental(userA, r.Id); *got.CurrentFareKrw != 3100 {
		t.Fatalf("running fare %d after 100 minutes, want 3100", *got.CurrentFareKrw)
	}

	e.app.MockVendor.SetDown(false)
	e.clock.Advance(time.Minute)
	e.checkDue()
	got := e.rental(userA, r.Id)
	if got.State != public.Due || *got.FareKrw != 1600 || *got.RideMinutes != 47 || !got.LockedAt.Equal(lockedAt) {
		t.Fatalf("after the answer: %+v", got)
	}
	e.checkMoney(r.Id)
}

// ---- 응답하지 않는 곳이 다른 일을 붙잡지 않는다 ----

// silentPG takes every call and answers nothing until the caller gives up.
type silentPG struct{ *pg.Mock }

func (s *silentPG) Ping(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }

// silentDevice answers no question until all that are expected are asked at
// the same time, or the caller gives up.
type silentDevice struct {
	port.Device
	expected *sync.WaitGroup
	gaveUp   atomic.Int32 // callers that did
}

func (s *silentDevice) GetStatus(ctx context.Context, _ string) (port.BikeStatus, error) {
	s.expected.Done()
	all := make(chan struct{})
	go func() { s.expected.Wait(); close(all) }()
	select {
	case <-all: // everybody waits here at once
		return port.BikeStatus{}, nil // riding on: not locked
	case <-ctx.Done():
		s.gaveUp.Add(1)
		return port.BikeStatus{}, ctx.Err()
	}
}

func (s *silentDevice) Ping(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }

// 둘 다 말이 없어도 한 번의 확인은 시간 제한 하나만큼만 걸린다 (차례로 묻지 않는다).
func TestConnectionChecksAreCutOffTogether(t *testing.T) {
	e := newEnv(t)
	cfg := rental.DefaultConfig()
	cfg.PingTimeout = 500 * time.Millisecond
	svc := e.rentalsCfg(&silentPG{Mock: e.app.MockPG}, &silentDevice{Device: e.app.MockVendor}, cfg)
	for n, paused := range []bool{false, true} {
		start := time.Now()
		svc.CheckConnections(context.Background())
		if took := time.Since(start); took < cfg.PingTimeout || took >= 2*cfg.PingTimeout {
			t.Fatalf("check %d took %s, want one time limit of %s", n+1, took, cfg.PingTimeout)
		}
		if svc.ReservationsPaused() != paused {
			t.Fatalf("after check %d: paused %v, want %v", n+1, !paused, paused)
		}
	}
}

// 이용 중인 건들은 한꺼번에 묻는다: 여섯 건이 서로의 답을 기다리므로, 차례로 물으면 시간 제한에 끊긴다.
func TestDueChecksDoNotWaitForEachOther(t *testing.T) {
	e := newEnv(t)
	people := []string{userA, userB, "20260003", "20260004", "20260005", "S2026001"}
	bikes := []string{"B001", "B002", "B003", "B004", "B005", "B006"}
	var rides []string
	for i, p := range people {
		rides = append(rides, e.ride(p, bikes[i]).Id)
	}
	e.clock.Advance(time.Minute)
	var all sync.WaitGroup
	all.Add(len(rides))
	dev := &silentDevice{Device: e.app.MockVendor, expected: &all}
	due(t, e.rentalsOn(e.app.MockPG, dev))
	if n := dev.gaveUp.Load(); n != 0 {
		t.Fatalf("%d of %d questions were cut off: they were not asked together", n, len(rides))
	}
	for _, id := range rides {
		e.wantState("after the check", id, rental.InUse)
		if at := e.nextCheck(id); at == nil || !at.Equal(e.clock.Now().Add(time.Minute)) {
			t.Fatalf("ride %s is checked next at %v", id, at)
		}
	}
}

// 바깥에 묻지 않는 일(만료)은 더 늦게 기한이 온 것이라도 바깥에 묻는 일보다 먼저 끝난다.
func TestExpiriesGoBeforeQuestions(t *testing.T) {
	e := newEnv(t)
	ride := e.ride(userA, "B001") // due after one minute, the two below later
	unpaid := e.reserve(userB, "B002")
	held := e.payReserved("20260003", "B003")
	e.clock.Advance(5*time.Minute + time.Second)

	asked := 0
	cfg := rental.DefaultConfig()
	cfg.CheckWorkers = 1
	svc := e.rentalsCfg(e.app.MockPG, deviceFunc{e.app.MockVendor, func() {
		asked++
		for _, id := range []string{unpaid.Id, held.Id} {
			if st := e.state(id); st != rental.Cancelled {
				t.Errorf("the manufacturer was asked while rental %s still waited: %s", id, st)
			}
		}
	}}, cfg)
	due(t, svc)
	if asked != 1 {
		t.Fatalf("the manufacturer was asked %d times, want once", asked)
	}
	e.wantState("after the check", ride.Id, rental.InUse)
}

// deviceFunc calls before ahead of every GetStatus.
type deviceFunc struct {
	port.Device
	before func()
}

func (d deviceFunc) GetStatus(ctx context.Context, bikeID string) (port.BikeStatus, error) {
	d.before()
	return d.Device.GetStatus(ctx, bikeID)
}

// 말이 없는 제조사: 잠금 해제 요청과 조회가 시간 제한에 끊기고, 이용 건은 답을 기다리는 상태로 남는다.
func TestSilentManufacturerIsCutOff(t *testing.T) {
	e := newEnv(t)
	r := e.payReserved(userA, "B001")
	cfg := rental.DefaultConfig()
	cfg.DeviceTimeout = 100 * time.Millisecond
	var never sync.WaitGroup
	never.Add(1000)
	dev := &deafDevice{silentDevice{Device: e.app.MockVendor, expected: &never}}
	svc := e.rentalsCfg(e.app.MockPG, dev, cfg)

	start := time.Now()
	got, err := svc.RequestUnlock(context.Background(), e.personOf(r.Id), r.Id, "B001")
	if err != nil || got.State != rental.Unlocking {
		t.Fatalf("unlock: %+v, %v", got, err)
	}
	e.clock.Advance(3 * time.Second)
	due(t, svc)
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("two calls limited to %s took %s", cfg.DeviceTimeout, took)
	}
	e.wantState("nobody answered", r.Id, rental.Unlocking)
	if at := e.nextCheck(r.Id); at == nil || !at.Equal(e.clock.Now().Add(time.Minute)) {
		t.Fatalf("asked again at %v, want in a minute", at)
	}
}

// deafDevice does not answer an unlock request either.
type deafDevice struct{ silentDevice }

func (d *deafDevice) Unlock(ctx context.Context, _, _ string) error { <-ctx.Done(); return ctx.Err() }
