package rental

// 이상 상황 기록 (8-2단계, F39·F41·F43, S14): 운영자가 알아야 할 상황을 alerts 표에 남긴다. 운영자는 관리자 화면에서 본다 (8-4단계, F27).
//
// Every run lists the situations that hold now and compares them with the
// open rows: a new one gets a row, a row whose situation is over gets its end
// time. Nothing is recorded at the moment something happens, so a restart
// or a failed write loses nothing: the next run writes it.

import (
	"context"
	"errors"
	"fmt"
	"time"

	"campusmobility/internal/shared/feerule"
	"campusmobility/internal/shared/store"
)

// AlertKind names an abnormal situation (db/migrations 0012).
type AlertKind string

const (
	AlertVendorDown      AlertKind = "vendor_down"       // 제조사가 응답하지 않아 새 예약을 막음
	AlertPGDown          AlertKind = "pg_down"           // PG가 응답하지 않아 새 예약을 막음
	AlertLongRide        AlertKind = "long_ride"         // 장시간 미반납 (F39)
	AlertUnlockUnknown   AlertKind = "unlock_unknown"    // 1분이 넘도록 잠금이 풀렸는지 모름
	AlertRefundFailed    AlertKind = "refund_failed"     // 다시 시도를 다 쓰고도 카드 결제가 취소되지 않음
	AlertOpenWithoutRide AlertKind = "open_without_ride" // 이용 건이 없는데 잠금이 열려 있음
	AlertLowBattery      AlertKind = "low_battery"       // 배터리 부족
)

// LowBatteryPercent: a bike at this charge or below needs its battery
// changed. It is only shown to the operator; the bike stays rentable.
const LowBatteryPercent = 20

// alertKey identifies a situation: one open row each.
type alertKey struct {
	kind    AlertKind
	subject string // the rental, else the bike, else empty
}

type alert struct {
	rentalID, bikeID *string
	detail           string // for the operator
}

// RecordAlerts brings the open alerts in step with what holds now. The
// periodic job calls it after every CheckConnections.
func (s *Service) RecordAlerts(ctx context.Context) error {
	now := s.Clock.Now()
	found, err := s.abnormal(ctx, now)
	if err != nil {
		return err // not everything was seen: end nothing
	}
	open, err := s.q.ListOpenAlerts(ctx)
	if err != nil {
		return fmt.Errorf("open alerts: %w", err)
	}
	var errs []error
	for _, row := range open {
		key := alertKey{AlertKind(row.Kind), row.Subject}
		if _, still := found[key]; still {
			delete(found, key)
			continue
		}
		if _, err := s.q.ResolveAlert(ctx, store.ResolveAlertParams{ID: row.ID, Now: now}); err != nil {
			errs = append(errs, fmt.Errorf("end alert %s %s: %w", row.Kind, row.Subject, err))
			continue
		}
		s.Log.Info("an abnormal situation is over", "kind", row.Kind, "subject", row.Subject)
	}
	for key, a := range found {
		if _, err := s.q.OpenAlert(ctx, store.OpenAlertParams{
			Kind: string(key.kind), RentalID: a.rentalID, BikeID: a.bikeID, Detail: a.detail, DetectedAt: now,
		}); err != nil {
			errs = append(errs, fmt.Errorf("record alert %s %s: %w", key.kind, key.subject, err))
			continue
		}
		s.Log.Warn("abnormal situation", "kind", key.kind, "subject", key.subject, "detail", a.detail)
	}
	return errors.Join(errs...)
}

// abnormal lists every situation an operator should know of that holds now.
func (s *Service) abnormal(ctx context.Context, now time.Time) (map[alertKey]alert, error) {
	found := map[alertKey]alert{}
	ofRental := func(kind AlertKind, rentalID, bikeID, detail string) {
		found[alertKey{kind, rentalID}] = alert{rentalID: &rentalID, bikeID: &bikeID, detail: detail}
	}

	for _, l := range s.links {
		if l.isDown() {
			found[alertKey{kind: l.kind}] = alert{detail: outageDetail[l.kind]}
		}
	}

	rides, err := s.q.ListRides(ctx)
	if err != nil {
		return nil, fmt.Errorf("rides: %w", err)
	}
	for _, r := range rides {
		if r.StartedAt == nil {
			continue
		}
		rule, err := s.Billing.Rule(ctx, r.FeeRuleVersion)
		if err != nil {
			return nil, fmt.Errorf("ride %s: %w", r.ID, err)
		}
		if detail, long := s.longRide(rule.Bike, now.Sub(*r.StartedAt)); long {
			ofRental(AlertLongRide, r.ID, r.BikeID, detail)
		}
	}

	stuck, err := s.q.ListStuckRentals(ctx, now.Add(-s.cfg.UnlockAlert))
	if err != nil {
		return nil, fmt.Errorf("stuck rentals: %w", err)
	}
	for _, r := range stuck {
		if State(r.State) == Unlocking {
			ofRental(AlertUnlockUnknown, r.ID, r.BikeID, "잠금 해제를 요청하고 1분이 넘도록 제조사의 답을 받지 못함")
		} else {
			ofRental(AlertRefundFailed, r.ID, r.BikeID, fmt.Sprintf("다시 시도 %d번 뒤에도 카드 결제 취소가 확인되지 않음", s.cfg.RefundRetries))
		}
	}

	bikes, err := s.q.ListBikesOpenWithoutRide(ctx)
	if err != nil {
		return nil, fmt.Errorf("bikes open without a ride: %w", err)
	}
	for _, id := range bikes {
		found[alertKey{AlertOpenWithoutRide, id}] = alert{bikeID: &id, detail: "이용 건이 없는데 잠금이 열려 있음"}
	}

	low, err := s.q.ListLowBatteryBikes(ctx, LowBatteryPercent)
	if err != nil {
		return nil, fmt.Errorf("bikes with a low battery: %w", err)
	}
	for _, b := range low {
		// The row keeps its first words while the battery runs on.
		found[alertKey{AlertLowBattery, b.ID}] = alert{bikeID: &b.ID,
			detail: fmt.Sprintf("배터리가 %d%% 이하로 떨어짐 (찾았을 때 %d%%)", LowBatteryPercent, b.BatteryPercent)}
	}
	return found, nil
}

var outageDetail = map[AlertKind]string{
	AlertVendorDown: "자전거 제조사가 응답하지 않아 새 예약을 막음",
	AlertPGDown:     "PG(카드 결제)가 응답하지 않아 새 예약을 막음",
}

// longRide judges a ride in progress: the fare has reached the maximum of
// its rule (S14), or the ride is longer than LongRide. The second covers a
// rule without extra fares, whose fare never grows.
func (s *Service) longRide(rule feerule.Rule, ride time.Duration) (string, bool) {
	switch {
	case ride > rule.Base && rule.Fare(ride) >= rule.MaxKRW:
		return fmt.Sprintf("최대 요금 %s에 이르도록 반납되지 않음", feerule.Won(rule.MaxKRW)), true
	case ride >= s.cfg.LongRide:
		return fmt.Sprintf("%d시간이 지나도록 반납되지 않음", int(s.cfg.LongRide.Hours())), true
	}
	return "", false
}
