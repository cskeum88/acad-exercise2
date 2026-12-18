-- 원장 쓰기는 정산 모듈만 이 패키지를 쓴다 (architecture.md 5.3 R4)

-- name: AppendEntry :one
INSERT INTO ledger_entries (rental_id, kind, amount_krw, pg_approval_no, recorded_at)
VALUES ($1, $2, $3, $4, $5)
RETURNING id;

-- name: ListEntriesByRental :many
SELECT * FROM ledger_entries WHERE rental_id = $1 ORDER BY id;

-- name: SetFare :execrows
-- 확정 요금은 한 번만 쓴다. 금액은 정산 모듈만 쓴다 (R4)
UPDATE rentals SET fare_krw = @fare_krw, extra_krw = @extra_krw
WHERE id = @id AND fare_krw IS NULL;

-- name: LockCredit :exec
-- 한 사람의 적립금을 읽고 쓰는 동안 그 사람의 다른 적립금 사용을 기다리게 한다 (트랜잭션이 끝나면 풀림).
-- 잔액을 읽고 사용을 적는 사이에 다른 사용이 끼어들어 잔액이 음수가 되는 일을 막는다
SELECT pg_advisory_xact_lock(hashtextextended('credit:' || @person_id::text, 0));

-- name: CreditBalance :one
-- 적립금 잔액 = 적립 - 적립금 사용. 잔액 값은 따로 두지 않는다
SELECT coalesce(sum(CASE l.kind WHEN 'credit_earned' THEN l.amount_krw ELSE -l.amount_krw END), 0)::bigint
FROM ledger_entries l
JOIN rentals r ON r.id = l.rental_id
WHERE r.user_id = @person_id AND l.kind IN ('credit_earned', 'credit_used');

-- name: ListCreditEntries :many
-- 적립금 내역: 이 사람의 적립과 사용에 순서 번호와 그때의 잔액을 붙여 최근 것부터 (8-3단계, F13).
-- 결제 취소로 되돌린 적립은 취소·만료가 아니라 잠금이 풀리지 않은 것, 운영자가 고장 신고를 인정한 것이 이유다.
-- 늦게 승인된 결제(late_approval)의 적립은 그전에 취소·만료될 때 한 것이라 그 이유를 그대로 쓴다
SELECT e.no, e.kind, e.amount_krw, e.balance_krw, e.recorded_at, e.rental_id, e.bike_id, e.reason
FROM (
    SELECT row_number() OVER (ORDER BY l.id) AS no,
           l.kind, l.amount_krw, l.recorded_at, l.rental_id, r.bike_id,
           (sum(CASE l.kind WHEN 'credit_earned' THEN l.amount_krw ELSE -l.amount_krw END) OVER (ORDER BY l.id))::bigint AS balance_krw,
           coalesce(CASE WHEN l.kind = 'credit_used' THEN ''
                         WHEN r.refund_reason IN ('unlock_failed', 'fault_accepted') THEN r.refund_reason
                         ELSE r.end_reason END, '')::text AS reason
    FROM ledger_entries l
    JOIN rentals r ON r.id = l.rental_id
    WHERE r.user_id = @person_id AND l.kind IN ('credit_earned', 'credit_used')
) e
WHERE sqlc.narg(before)::bigint IS NULL OR e.no < sqlc.narg(before)::bigint
ORDER BY e.no DESC
LIMIT @max_rows;

-- name: SetPrepaySplit :execrows
-- 선결제 가운데 적립금으로 낸 금액 (카드 금액은 DB가 계산). 결제를 시작하기 전에 한 번만
UPDATE rentals
SET credit_used_krw = @credit_used_krw
WHERE id = @id AND state = 'payment_pending' AND credit_used_krw = 0 AND approval_requested_at IS NULL;

-- name: PaidForRental :one
-- 이 건에 실제로 낸 금액: 승인된 카드 결제 + 적립금 사용
SELECT coalesce(sum(amount_krw), 0)::bigint FROM ledger_entries
WHERE rental_id = @rental_id AND kind IN ('prepay_approved', 'credit_used');

-- name: AppendCreditEarned :execrows
-- 이용 건마다 적립은 한 번만. 다시 불러도 두 번 적립하지 않는다
INSERT INTO ledger_entries (rental_id, kind, amount_krw, recorded_at)
VALUES (@rental_id, 'credit_earned', @amount_krw, @recorded_at)
ON CONFLICT (rental_id) WHERE kind = 'credit_earned' DO NOTHING;

-- name: CreditedForRental :one
SELECT amount_krw FROM ledger_entries WHERE rental_id = @rental_id AND kind = 'credit_earned';

-- name: AppendExtraDue :execrows
-- 반납이 미수금으로 끝남: 낼 추가 요금을 한 줄 적는다 (반납과 같은 트랜잭션). 다시 불러도 한 번만
INSERT INTO ledger_entries (rental_id, kind, amount_krw, recorded_at)
VALUES (@rental_id, 'extra_due', @amount_krw, @recorded_at)
ON CONFLICT (rental_id) WHERE kind = 'extra_due' DO NOTHING;

-- name: ExtraDueForRental :one
SELECT amount_krw FROM ledger_entries WHERE rental_id = @rental_id AND kind = 'extra_due';

-- name: AppendExtraPaid :execrows
-- 추가 요금 카드 승인 (정산 완료와 같은 트랜잭션). 이용 건마다 한 번만. 다시 불러도 두 번 적지 않는다
INSERT INTO ledger_entries (rental_id, kind, amount_krw, pg_approval_no, recorded_at)
VALUES (@rental_id, 'extra_paid', @amount_krw, @pg_approval_no, @recorded_at)
ON CONFLICT (rental_id) WHERE kind = 'extra_paid' DO NOTHING;

-- name: ExtraPaidForRental :one
SELECT amount_krw, pg_approval_no, recorded_at FROM ledger_entries
WHERE rental_id = @rental_id AND kind = 'extra_paid';

-- name: RentalMoney :one
-- 금액 식 확인용: 이용 건의 금액 열과 원장 종류별 합 (이용 건마다 종류별로 한 줄뿐이다)
SELECT r.state, r.prepay_krw, r.credit_used_krw, r.card_krw, r.fare_krw, r.extra_krw, r.refund_reason,
       coalesce(sum(l.amount_krw) FILTER (WHERE l.kind = 'prepay_approved'), 0)::bigint AS prepay_approved_krw,
       coalesce(sum(l.amount_krw) FILTER (WHERE l.kind = 'credit_used'), 0)::bigint     AS ledger_credit_used_krw,
       coalesce(sum(l.amount_krw) FILTER (WHERE l.kind = 'credit_earned'), 0)::bigint   AS credit_earned_krw,
       coalesce(sum(l.amount_krw) FILTER (WHERE l.kind = 'extra_due'), 0)::bigint       AS extra_due_krw,
       coalesce(sum(l.amount_krw) FILTER (WHERE l.kind = 'extra_paid'), 0)::bigint      AS extra_paid_krw,
       coalesce(sum(l.amount_krw) FILTER (WHERE l.kind = 'prepay_refunded'), 0)::bigint AS prepay_refunded_krw,
       coalesce(sum(l.amount_krw) FILTER (WHERE l.kind = 'extra_refunded'), 0)::bigint  AS extra_refunded_krw,
       coalesce(sum(l.amount_krw) FILTER (WHERE l.kind = 'extra_waived'), 0)::bigint    AS extra_waived_krw
FROM rentals r
LEFT JOIN ledger_entries l ON l.rental_id = r.id
WHERE r.id = @id
GROUP BY r.id;

-- name: AppendPrepayRefunded :execrows
-- PG에서 확인한 선결제 카드 취소 (결제 취소됨과 같은 트랜잭션). 이용 건마다 한 번만
INSERT INTO ledger_entries (rental_id, kind, amount_krw, pg_approval_no, recorded_at)
VALUES (@rental_id, 'prepay_refunded', @amount_krw, @pg_approval_no, @recorded_at)
ON CONFLICT (rental_id) WHERE kind = 'prepay_refunded' DO NOTHING;

-- name: AppendExtraRefunded :execrows
-- PG에서 확인한 추가 요금 카드 취소 (8-4단계, 결제 취소됨과 같은 트랜잭션). 이용 건마다 한 번만
INSERT INTO ledger_entries (rental_id, kind, amount_krw, pg_approval_no, recorded_at)
VALUES (@rental_id, 'extra_refunded', @amount_krw, @pg_approval_no, @recorded_at)
ON CONFLICT (rental_id) WHERE kind = 'extra_refunded' DO NOTHING;

-- name: AppendExtraWaived :execrows
-- 아직 내지 않은 추가 요금을 받지 않기로 함 (8-4단계, 고장 신고를 인정한 것과 같은 트랜잭션). 이용 건마다 한 번만
INSERT INTO ledger_entries (rental_id, kind, amount_krw, recorded_at)
VALUES (@rental_id, 'extra_waived', @amount_krw, @recorded_at)
ON CONFLICT (rental_id) WHERE kind = 'extra_waived' DO NOTHING;
