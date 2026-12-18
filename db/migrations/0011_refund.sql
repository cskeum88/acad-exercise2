-- 8단계 첫 묶음: 결제 취소와 미수금 (docs/implementation-plan.md 2장 8단계, F36·F40, architecture.md 6.5)
--
--   결제 취소      잠금이 풀리지 않았거나(unlock_failed) 예약이 끝난 뒤에 카드가 승인됐으면(late_approval)
--                  결제 취소 중(refunding)으로 바꾸고 PG에 취소를 요청한다. PG에서 취소를 확인한 뒤에만 결제 취소됨(refunded)이다.
--                  적립금으로 낸 몫은 결제 취소 중으로 바꿀 때 바로 적립(credit_earned)으로 되돌린다.
--   원장           확인된 카드 취소를 한 줄(prepay_refunded, 취소한 승인의 승인번호) 적는다. 이용 건마다 한 줄만.
--                  금액 식의 "결제 취소"가 이 줄이다.
--   다시 시도      1분마다 최대 10번. 그래도 안 되면 refund_failed_at 을 적고 멈춘다 (운영자가 처리, 화면은 8단계 뒤 묶음).
--   자동 이용 중지 잠금이 풀리지 않은 자전거는 대여 모듈이 결제 취소와 같은 트랜잭션에서 이용 중지한다 (suspended_by = 'system').
--                  그 밖의 중지와 모든 재개는 그대로 운영 모듈이 한다.
--   미수금         한 사람은 정산하지 않은 이용 건(반납 처리 중, 미수금 포함)이 하나뿐이다. 내기 전에는 새로 예약할 수 없다.
--                  계정 모듈이 먼저 보고 거절하고, 같은 순간에 겹친 요청은 이 인덱스가 막는다.
--
-- 시각 값은 앱이 시계 포트에서 얻어 넣는다. DB의 now()를 쓰지 않는다.

ALTER TABLE ledger_entries DROP CONSTRAINT ledger_entries_kind_check;
ALTER TABLE ledger_entries
    ADD CONSTRAINT ledger_entries_kind_check
        CHECK (kind IN ('prepay_approved', 'credit_used', 'credit_earned', 'extra_due', 'extra_paid', 'prepay_refunded'));
CREATE UNIQUE INDEX ledger_one_prepay_refunded_per_rental ON ledger_entries (rental_id)
    WHERE kind = 'prepay_refunded';

ALTER TABLE rentals
    ADD COLUMN refund_reason       text CHECK (refund_reason IN ('unlock_failed', 'late_approval')),
    ADD COLUMN refund_requested_at timestamptz,                                          -- 결제 취소 중으로 바뀐 시각
    ADD COLUMN refund_attempts     integer NOT NULL DEFAULT 0 CHECK (refund_attempts >= 0),  -- PG에 취소를 시도한 횟수
    ADD COLUMN refund_failed_at    timestamptz,                                          -- 다시 시도를 다 써서 운영자에게 넘긴 시각
    ADD COLUMN refunded_at         timestamptz,                                          -- 취소를 확인한 시각
    ADD CONSTRAINT rentals_refund_shape CHECK (
        (state IN ('refunding', 'refunded')) = (refund_reason IS NOT NULL)
        AND (refund_reason IS NULL) = (refund_requested_at IS NULL)
        AND (state = 'refunded') = (refunded_at IS NOT NULL)
        AND (refund_failed_at IS NULL OR refund_reason IS NOT NULL));

DROP INDEX rentals_one_active_per_user;
CREATE UNIQUE INDEX rentals_one_unsettled_per_user ON rentals (user_id)
    WHERE state IN ('payment_pending', 'reserved', 'unlocking', 'in_use', 'returning', 'due');

-- 대조: 원장에는 취소로 적혔는데 PG에는 승인으로 남은 주문
ALTER TABLE payment_mismatches DROP CONSTRAINT payment_mismatches_kind_check;
ALTER TABLE payment_mismatches
    ADD CONSTRAINT payment_mismatches_kind_check CHECK (kind IN (
        'pg_only', 'ledger_only', 'amount', 'approval_no', 'pg_cancelled', 'fare',
        'pg_not_cancelled'));
DROP INDEX ledger_entries_card_recorded;
CREATE INDEX ledger_entries_card_recorded ON ledger_entries (recorded_at)
    WHERE kind IN ('prepay_approved', 'extra_paid', 'prepay_refunded');
