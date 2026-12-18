-- 자전거 상태 수집 (5단계, F33). 탐색 모듈만 쓴다.

-- name: SaveBikeStatuses :execrows
-- 제조사가 알려 준 배터리, 지도 위치, 잠금 상태를 한 번에 적는다. 목록에 없는 자전거와
-- 이 표에 없는 번호는 건드리지 않는다. 이용 중지 열은 운영 모듈 것이라 쓰지 않는다
UPDATE bikes b
SET battery_percent    = s.battery_percent,
    map_x              = s.map_x,
    map_y              = s.map_y,
    reported_locked    = s.locked,
    status_reported_at = @reported_at::timestamptz
FROM (
    -- 같은 길이의 배열을 한 줄씩 맞춰 편다 (자전거 하나 = 한 줄)
    SELECT unnest(@ids::text[])             AS id,
           unnest(@battery_percents::int[]) AS battery_percent,
           unnest(@map_xs::int[])           AS map_x,
           unnest(@map_ys::int[])           AS map_y,
           unnest(@locked::boolean[])       AS locked
) AS s
WHERE b.id = s.id;
