-- 4단계 결제 대조 (docs/implementation-plan.md 2장 4단계, F35, architecture.md 8장 "PG 거래 목록 대조 3분마다")
--
--   payment_mismatches       PG 거래 목록과 원장이 어긋난 주문, 금액 식이 맞지 않는 이용 건. 운영자에게 보일 목록이다
--                            (관리자 화면은 8단계). 대조는 찾아서 표시만 하고 금액·상태·원장을 바꾸지 않는다.
--                            다시 대조해 맞으면 resolved_at 을 적고 줄은 남긴다 (언제 어긋났었는지의 기록).
--   payment_reconcile_state  어디까지 대조했는지. 서버가 꺼져 있던 동안의 거래도 다시 켜지면 이어서 대조한다.
--
-- 쓰기는 정산 모듈만 한다 (R4). 시각 값은 앱이 시계 포트에서 얻어 넣는다. DB의 now()를 쓰지 않는다.

CREATE TABLE payment_mismatches (
    id            bigserial PRIMARY KEY,
    order_id      text NOT NULL,                 -- PG 주문번호(추가 요금은 <이용 건 번호>-x). fare 는 이용 건 번호
    rental_id     text REFERENCES rentals (id),  -- PG에만 있는 모르는 주문이면 비어 있다
    kind          text NOT NULL CHECK (kind IN (
                      'pg_only',       -- PG에는 승인, 원장에는 없음
                      'ledger_only',   -- 원장에는 결제, PG에는 없음
                      'amount',        -- 둘 다 있는데 금액이 다름
                      'approval_no',   -- 둘 다 있는데 승인번호가 다름
                      'pg_cancelled',  -- 원장에는 결제, PG에서는 취소됨
                      'fare')),        -- 이용 건의 금액 식이 맞지 않음 (원장만 본다)
    pg_krw        bigint,                        -- PG가 알려 준 금액. PG에 없거나 fare 이면 비어 있다
    ledger_krw    bigint,                        -- 원장의 금액. 원장에 없으면 비어 있다
    detail        text NOT NULL,
    first_seen_at timestamptz NOT NULL,
    last_seen_at  timestamptz NOT NULL,
    resolved_at   timestamptz,
    CONSTRAINT payment_mismatches_times CHECK (resolved_at IS NULL OR resolved_at >= first_seen_at)
);
-- 해결되지 않은 같은 어긋남은 한 줄. 3분마다 다시 찾아도 줄이 늘지 않는다
CREATE UNIQUE INDEX payment_mismatches_open ON payment_mismatches (order_id, kind)
    WHERE resolved_at IS NULL;

CREATE TABLE payment_reconcile_state (
    only_row      boolean PRIMARY KEY DEFAULT true CHECK (only_row),
    covered_until timestamptz NOT NULL  -- 이 시각까지의 거래는 빠짐없이 대조했다
);

-- 대조가 최근 거래와 최근 바뀐 이용 건을 찾는다
CREATE INDEX ledger_entries_card_recorded ON ledger_entries (recorded_at)
    WHERE kind IN ('prepay_approved', 'extra_paid');
CREATE INDEX rentals_updated ON rentals (updated_at);
