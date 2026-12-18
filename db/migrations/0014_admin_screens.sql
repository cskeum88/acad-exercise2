-- 8-4단계 관리자 화면 (docs/implementation-plan.md 2장 8단계, F23~F28, S7, S13)
--
--   fault_reports.resolved_by, refund_accepted, resolution_note
--                               운영자가 신고를 처리한 사람, 결제를 취소하기로 했는지, 처리 내용. 대여 모듈이 이용 건의 상태와 같은 트랜잭션에서 적는다.
--   rentals.operator_ended_at   운영자가 이용을 끝낸 시각 (잠글 수 없는 자전거). locked_at 은 요금을 센 마지막 시각이다:
--                               제조사가 알려 준 잠근 시각이거나, 운영자가 끝냈으면 고장을 신고한 시각.
--   rentals.refund_reason       fault_accepted: 운영자가 고장 신고를 인정해, 탄 뒤의 결제를 취소함 (정산 완료·미수금 → 결제 취소 중).
--   ledger_entries.kind         extra_refunded: 카드로 낸 추가 요금을 PG에서 취소함.
--                               extra_waived: 아직 내지 않은 추가 요금을 받지 않기로 함 (미수금을 없앰). 둘 다 결제 취소 때만 적는다.
--   payment_mismatches.checked_*  운영자가 어긋난 건을 확인하고 적은 것. 금액·상태·원장은 바꾸지 않는다.
--   alerts.kind                 low_battery: 배터리 부족.
--
-- 금액 식: 카드 결제 + 적립금 사용 + 미수금(extra_due − extra_paid − extra_waived) − 적립 − 결제 취소(prepay_refunded + extra_refunded) = 확정 요금.
--          결제를 취소한 건의 확정 요금은 0이다.
--
-- 시각 값은 앱이 시계 포트에서 얻어 넣는다. DB의 now()를 쓰지 않는다.

ALTER TABLE fault_reports
    ADD COLUMN resolved_by     text,     -- 관리자 ID
    ADD COLUMN refund_accepted boolean,
    ADD COLUMN resolution_note text CHECK (char_length(resolution_note) BETWEEN 1 AND 200),
    ADD CONSTRAINT fault_reports_resolution CHECK (
        (resolved_at IS NULL) = (resolved_by IS NULL)
        AND (resolved_at IS NULL) = (refund_accepted IS NULL)
        AND (resolved_at IS NULL) = (resolution_note IS NULL));
CREATE INDEX fault_reports_resolved ON fault_reports (resolved_at) WHERE resolved_at IS NOT NULL;
CREATE INDEX fault_reports_by_bike ON fault_reports (bike_id) WHERE resolved_at IS NULL;

ALTER TABLE rentals DROP CONSTRAINT rentals_refund_reason_check;
ALTER TABLE rentals
    ADD COLUMN operator_ended_at timestamptz,
    ADD CONSTRAINT rentals_refund_reason_check CHECK (refund_reason IN ('unlock_failed', 'late_approval', 'fault_accepted')),
    ADD CONSTRAINT rentals_operator_ended CHECK (operator_ended_at IS NULL OR locked_at IS NOT NULL);
-- 이력 조회: 최근 예약부터, 자전거별로
CREATE INDEX rentals_by_created ON rentals (created_at DESC, id DESC);
CREATE INDEX rentals_by_bike ON rentals (bike_id, created_at DESC, id DESC);
CREATE INDEX rentals_due ON rentals (locked_at) WHERE state = 'due';

ALTER TABLE ledger_entries DROP CONSTRAINT ledger_entries_kind_check;
ALTER TABLE ledger_entries
    ADD CONSTRAINT ledger_entries_kind_check
        CHECK (kind IN ('prepay_approved', 'credit_used', 'credit_earned', 'extra_due', 'extra_paid',
                        'prepay_refunded', 'extra_refunded', 'extra_waived'));
CREATE UNIQUE INDEX ledger_one_extra_refunded_per_rental ON ledger_entries (rental_id)
    WHERE kind = 'extra_refunded';
CREATE UNIQUE INDEX ledger_one_extra_waived_per_rental ON ledger_entries (rental_id)
    WHERE kind = 'extra_waived';
-- 대조가 최근에 적은 카드 줄을 찾는다
DROP INDEX ledger_entries_card_recorded;
CREATE INDEX ledger_entries_card_recorded ON ledger_entries (recorded_at)
    WHERE kind IN ('prepay_approved', 'extra_paid', 'prepay_refunded', 'extra_refunded');

ALTER TABLE payment_mismatches
    ADD COLUMN checked_at timestamptz,
    ADD COLUMN checked_by text,          -- 관리자 ID
    ADD COLUMN check_note text CHECK (char_length(check_note) BETWEEN 1 AND 200),
    ADD CONSTRAINT payment_mismatches_checked CHECK (
        (checked_at IS NULL) = (checked_by IS NULL) AND (checked_at IS NULL) = (check_note IS NULL));
CREATE INDEX payment_mismatches_resolved ON payment_mismatches (resolved_at) WHERE resolved_at IS NOT NULL;

ALTER TABLE alerts DROP CONSTRAINT alerts_kind_check;
ALTER TABLE alerts DROP CONSTRAINT alerts_subject;
ALTER TABLE alerts
    ADD CONSTRAINT alerts_kind_check CHECK (kind IN (
        'vendor_down', 'pg_down', 'long_ride', 'unlock_unknown', 'refund_failed', 'open_without_ride',
        'low_battery')),  -- 배터리 부족
    ADD CONSTRAINT alerts_subject CHECK (CASE
        WHEN kind IN ('vendor_down', 'pg_down') THEN rental_id IS NULL AND bike_id IS NULL
        WHEN kind IN ('open_without_ride', 'low_battery') THEN rental_id IS NULL AND bike_id IS NOT NULL
        ELSE rental_id IS NOT NULL AND bike_id IS NOT NULL
    END);
CREATE INDEX alerts_resolved ON alerts (resolved_at) WHERE resolved_at IS NOT NULL;

-- 감사 기록 조회 (F26): 누가 한 것인지로 찾기
CREATE INDEX audit_log_actor ON audit_log (actor, id);
