-- 8-2단계 장애와 이상 감지 (docs/implementation-plan.md 2장 8단계, F39·F41·F43)
--
--   alerts                이상 상황 기록. 대여 모듈이 찾아서 적고, 상황이 끝나면 resolved_at 을 적는다. 줄은 지우지 않는다.
--                         운영자가 보는 화면은 8-4단계. 결제 불일치는 payment_mismatches 에 따로 있다.
--   bikes.reported_locked 제조사가 마지막으로 알려 준 잠금 상태 (탐색 모듈의 1분 수집). 이용 건 없이 열린 자전거를 찾는 데 쓴다.
--
-- 시각 값은 앱이 시계 포트에서 얻어 넣는다. DB의 now()를 쓰지 않는다.

CREATE TABLE alerts (
    id          bigserial PRIMARY KEY,
    kind        text NOT NULL CHECK (kind IN (
                    'vendor_down',        -- 제조사가 응답하지 않아 새 예약을 막음
                    'pg_down',            -- PG가 응답하지 않아 새 예약을 막음
                    'long_ride',          -- 최대 요금에 이르도록 반납되지 않음
                    'unlock_unknown',     -- 잠금 해제를 요청하고 1분이 넘도록 풀렸는지 모름
                    'refund_failed',      -- 다시 시도를 다 쓰고도 카드 결제가 취소되지 않음
                    'open_without_ride')),-- 이용 건이 없는데 잠금이 열려 있음
    rental_id   text REFERENCES rentals (id),
    bike_id     text REFERENCES bikes (id),
    subject     text NOT NULL GENERATED ALWAYS AS (coalesce(rental_id, bike_id, '')) STORED,
    detail      text NOT NULL,
    detected_at timestamptz NOT NULL,
    resolved_at timestamptz,
    CONSTRAINT alerts_times CHECK (resolved_at IS NULL OR resolved_at >= detected_at),
    CONSTRAINT alerts_subject CHECK (CASE
        WHEN kind IN ('vendor_down', 'pg_down') THEN rental_id IS NULL AND bike_id IS NULL
        WHEN kind = 'open_without_ride' THEN rental_id IS NULL AND bike_id IS NOT NULL
        ELSE rental_id IS NOT NULL AND bike_id IS NOT NULL
    END)
);
-- 끝나지 않은 같은 상황은 한 줄. 되풀이해 찾아도 줄이 늘지 않는다
CREATE UNIQUE INDEX alerts_open ON alerts (kind, subject) WHERE resolved_at IS NULL;

ALTER TABLE bikes ADD COLUMN reported_locked boolean NOT NULL DEFAULT true;
