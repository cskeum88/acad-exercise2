-- Walking Skeleton 스키마 (docs/implementation-plan.md 1장)
-- 시각 값은 모두 앱이 시계 포트에서 얻어 넣는다. DB의 now()를 쓰지 않는다.

CREATE TABLE bikes (
    id              text PRIMARY KEY,
    name            text    NOT NULL,
    map_x           integer NOT NULL,  -- 캠퍼스 지도 이미지 위 좌표 (픽셀)
    map_y           integer NOT NULL,
    battery_percent integer NOT NULL CHECK (battery_percent BETWEEN 0 AND 100),
    suspended       boolean NOT NULL DEFAULT false
);

-- 이용 건. 상태 10개는 architecture.md 6.5를 따른다. 뼈대는 앞의 4개만 쓴다.
CREATE TABLE rentals (
    id                    text PRIMARY KEY,  -- PG 주문번호, 제조사 요청번호로 그대로 쓴다
    user_id               text   NOT NULL,
    bike_id               text   NOT NULL REFERENCES bikes (id),
    state                 text   NOT NULL CHECK (state IN (
                              'payment_pending', 'reserved', 'unlocking', 'in_use', 'returning',
                              'due', 'settled', 'cancelled', 'refunding', 'refunded')),
    prepay_krw            bigint NOT NULL CHECK (prepay_krw >= 0),
    created_at            timestamptz NOT NULL,
    payment_deadline      timestamptz NOT NULL,
    approval_requested_at timestamptz,
    reserved_at           timestamptz,
    reserved_until        timestamptz,
    unlock_requested_at   timestamptz,
    started_at            timestamptz,
    next_check_at         timestamptz,  -- 통보가 오지 않을 때 주기 작업이 조회할 시각
    updated_at            timestamptz NOT NULL
);

-- AD-I001: 진행 중인 이용 건은 자전거당 하나, 사람당 하나 (DB가 최종 판정)
CREATE UNIQUE INDEX rentals_one_active_per_bike ON rentals (bike_id)
    WHERE state IN ('payment_pending', 'reserved', 'unlocking', 'in_use');
CREATE UNIQUE INDEX rentals_one_active_per_user ON rentals (user_id)
    WHERE state IN ('payment_pending', 'reserved', 'unlocking', 'in_use');
CREATE INDEX rentals_next_check ON rentals (next_check_at)
    WHERE next_check_at IS NOT NULL;

-- AD-I002: 금액 기록은 추가만 한다. 쓰기는 정산 모듈만 (R4)
CREATE TABLE ledger_entries (
    id             bigserial PRIMARY KEY,
    rental_id      text   NOT NULL REFERENCES rentals (id),
    kind           text   NOT NULL CHECK (kind IN ('prepay_approved')),
    amount_krw     bigint NOT NULL,
    pg_approval_no text,
    recorded_at    timestamptz NOT NULL
);
CREATE UNIQUE INDEX ledger_one_prepay_per_rental ON ledger_entries (rental_id)
    WHERE kind = 'prepay_approved';

CREATE FUNCTION ledger_entries_append_only() RETURNS trigger
    LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'ledger_entries is append-only';
END
$$;

CREATE TRIGGER ledger_entries_no_change
    BEFORE UPDATE OR DELETE ON ledger_entries
    FOR EACH ROW EXECUTE FUNCTION ledger_entries_append_only();
