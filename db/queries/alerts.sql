-- 이상 상황 기록 (8-2단계, F39·F43). 대여 모듈만 적고, 운영 모듈이 읽어 관리자 화면에 보인다 (8-4단계, F27).

-- name: ListOpenAlerts :many
SELECT * FROM alerts WHERE resolved_at IS NULL ORDER BY id;

-- name: OpenAlert :execrows
INSERT INTO alerts (kind, rental_id, bike_id, detail, detected_at)
VALUES (@kind, @rental_id, @bike_id, @detail, @detected_at)
ON CONFLICT (kind, subject) WHERE resolved_at IS NULL DO NOTHING;

-- name: ResolveAlert :execrows
-- 개발용 시계를 되돌리면 지금이 찾은 시각보다 앞설 수 있다
UPDATE alerts SET resolved_at = greatest(@now::timestamptz, detected_at)
WHERE id = @id AND resolved_at IS NULL;

-- name: ListRides :many
-- 이용 중인 건. 최대 요금에 이르렀는지는 고정된 요금 규칙으로 대여 모듈이 본다 (F39)
SELECT id, bike_id, started_at, fee_rule_version FROM rentals WHERE state = 'in_use';

-- name: ListStuckRentals :many
-- 해제 결과를 모르는 건과, 다시 시도를 다 쓰고도 결제가 취소되지 않은 건
SELECT id, bike_id, state FROM rentals
WHERE (state = 'unlocking' AND unlock_requested_at <= @unlock_asked_until::timestamptz)
   OR (state = 'refunding' AND refund_failed_at IS NOT NULL);

-- name: ListBikesOpenWithoutRide :many
-- 제조사는 열려 있다고 하는데 풀고 있거나 타는 사람이 없는 자전거.
-- 잠금 상태는 1분마다 모은 값이라, 모을 무렵에 바뀐 이용 건이 있으면 다음 수집 때 다시 본다.
-- 운영자가 중지한 자전거는 고치느라 열어 두었을 수 있어 뺀다
SELECT b.id FROM bikes b
WHERE NOT b.reported_locked
  AND NOT (b.suspended AND b.suspended_by IS DISTINCT FROM 'system')
  AND NOT EXISTS (
      SELECT 1 FROM rentals r
      WHERE r.bike_id = b.id
        AND (r.state IN ('unlocking', 'in_use')
             OR r.updated_at > b.status_reported_at - interval '1 minute'));

-- name: ListLowBatteryBikes :many
-- 배터리 부족 (F27)
SELECT id, battery_percent FROM bikes WHERE battery_percent <= @at_most ORDER BY id;

-- name: ListResolvedAlerts :many
SELECT * FROM alerts WHERE resolved_at IS NOT NULL ORDER BY resolved_at DESC, id DESC LIMIT @max_rows;
