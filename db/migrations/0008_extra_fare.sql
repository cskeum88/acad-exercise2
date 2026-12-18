-- 3단계 반납과 요금: 추가 요금 결제 (docs/implementation-plan.md 2장 3단계, architecture.md 6.5 미수금 → 정산 완료)
--
--   미수금        반납이 미수금으로 끝나면 같은 트랜잭션에서 원장에 미수금(extra_due)을 한 줄 적는다.
--   추가 요금 결제 카드 승인이 확인되면 정산 완료와 원장의 추가 요금 결제(extra_paid, PG 승인번호)를 한 트랜잭션으로 남긴다.
--                 PG 주문번호는 이용 건 번호에서 만든 추가 요금 전용 번호(<이용 건 번호>-x)라서 같은 요청은 한 번만 승인·기록된다.
--   승인 요청     승인을 요청한 시각을 남긴다. 결과를 모르면 주기 작업이 PG에 조회한다 (결제 확인 중의 approval_requested_at 과 같은 방식).
--                 결과를 기다리는 동안 새 승인 요청은 받지 않는다 (PAYMENT_IN_PROGRESS).
--   금액 식       이용 건마다 카드 결제(선결제 + 추가 요금) + 적립금 사용 + 미수금(extra_due − extra_paid) − 적립 − 결제 취소 = 확정 요금.
--                 추가 요금 결제 시각은 원장의 extra_paid 줄이 기록한다 (이용 건에 따로 두지 않는다).
--
-- 쓰기는 정산 모듈만 한다 (R4). 이용 건마다 미수금과 추가 요금 결제는 한 줄씩만.
-- 시각 값은 앱이 시계 포트에서 얻어 넣는다. DB의 now()를 쓰지 않는다.

ALTER TABLE ledger_entries DROP CONSTRAINT ledger_entries_kind_check;
ALTER TABLE ledger_entries
    ADD CONSTRAINT ledger_entries_kind_check
        CHECK (kind IN ('prepay_approved', 'credit_used', 'credit_earned', 'extra_due', 'extra_paid'));

CREATE UNIQUE INDEX ledger_one_extra_due_per_rental ON ledger_entries (rental_id)
    WHERE kind = 'extra_due';
CREATE UNIQUE INDEX ledger_one_extra_paid_per_rental ON ledger_entries (rental_id)
    WHERE kind = 'extra_paid';

-- 추가 요금 승인을 요청한 시각. 미수금일 때만 있고, 정산 완료로 넘어가거나 PG가 거절하면 지운다
ALTER TABLE rentals
    ADD COLUMN extra_approval_requested_at timestamptz,
    ADD CONSTRAINT rentals_extra_approval_only_due
        CHECK (extra_approval_requested_at IS NULL OR state = 'due');

-- 이 변경 전에 미수금으로 끝난 건은 미수금을 원장에 한 줄 적어 금액 식을 맞춘다.
-- 기록 시각은 반납을 마친 시각(그 건이 마지막으로 바뀐 시각)이다. 원장은 추가만 하므로 INSERT 만 한다
INSERT INTO ledger_entries (rental_id, kind, amount_krw, recorded_at)
SELECT id, 'extra_due', extra_krw, updated_at
FROM rentals
WHERE state = 'due' AND extra_krw > 0;
