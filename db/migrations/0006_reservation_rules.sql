-- 2단계 예약 규칙 (docs/implementation-plan.md 2장 2단계, architecture.md 6.5)
--
--   취소·만료     이유(이용자 취소, 3분 안에 결제하지 못함, 예약 5분 지남)와 시각을 남긴다.
--                 같은 사람은 그 자전거를 끝난 시각부터 5분간 다시 예약할 수 없다 (계정 모듈이 본다).
--   적립금        잔액 값을 따로 두지 않는다. 원장의 적립 - 적립금 사용이 잔액이다 (architecture.md ④ 거래 원장).
--                 취소·만료하면 그 건에 낸 금액(승인된 카드 + 적립금 사용)을 한 줄로 적립한다.
--                 예약할 때 적립금을 먼저 쓰고 남은 금액만 카드로 낸다.
--                 쓰기는 정산 모듈만 한다 (R4). 이용 건마다 적립과 적립금 사용은 한 줄씩만 (재시도해도 두 번 적립하지 않음).
--
-- 시각 값은 앱이 시계 포트에서 얻어 넣는다. DB의 now()를 쓰지 않는다.

ALTER TABLE ledger_entries DROP CONSTRAINT ledger_entries_kind_check;
ALTER TABLE ledger_entries
    ADD CONSTRAINT ledger_entries_kind_check
        CHECK (kind IN ('prepay_approved', 'credit_used', 'credit_earned')),
    -- 금액은 모두 양수로 적고 방향은 kind가 정한다 (적립 +, 적립금 사용 -)
    ADD CONSTRAINT ledger_entries_amount_positive CHECK (amount_krw > 0);

CREATE UNIQUE INDEX ledger_one_credit_used_per_rental ON ledger_entries (rental_id)
    WHERE kind = 'credit_used';
CREATE UNIQUE INDEX ledger_one_credit_earned_per_rental ON ledger_entries (rental_id)
    WHERE kind = 'credit_earned';
CREATE INDEX ledger_entries_rental ON ledger_entries (rental_id);

-- 선결제 = 적립금 사용 + 카드. 적립금 사용은 정산 모듈만 쓴다 (R4).
-- 카드 금액은 늘 선결제 - 적립금 사용이므로 DB가 계산한다 (둘이 어긋날 수 없다).
-- 기존 건은 적립금 사용 0, 카드 = 선결제가 된다.
ALTER TABLE rentals
    ADD COLUMN credit_used_krw bigint NOT NULL DEFAULT 0
        CONSTRAINT rentals_credit_used_range CHECK (credit_used_krw >= 0 AND credit_used_krw <= prepay_krw),
    ADD COLUMN card_krw        bigint NOT NULL GENERATED ALWAYS AS (prepay_krw - credit_used_krw) STORED,
    ADD COLUMN ended_at        timestamptz,  -- 취소·만료된 시각 (재예약 제한의 기준)
    ADD COLUMN end_reason      text CHECK (end_reason IN ('cancelled_by_user', 'payment_timeout', 'hold_expired'));

-- 기존 취소·만료 건은 모두 결제 없이 3분이 지난 것이다 (그 밖의 취소는 이 변경부터 생긴다)
UPDATE rentals SET ended_at = updated_at, end_reason = 'payment_timeout'
WHERE state = 'cancelled';
ALTER TABLE rentals
    ADD CONSTRAINT rentals_end_shape CHECK ((ended_at IS NULL) = (end_reason IS NULL));

-- 재예약 제한(사람·자전거·끝난 시각)과 적립금 잔액(사람의 이용 건) 조회
CREATE INDEX rentals_user_bike_ended ON rentals (user_id, bike_id, ended_at);
