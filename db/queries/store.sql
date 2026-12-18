-- name: CountBikes :one
SELECT count(*) FROM bikes;

-- name: InsertBike :exec
INSERT INTO bikes (id, name, map_x, map_y, battery_percent)
VALUES ($1, $2, $3, $4, $5);

-- name: GetBike :one
SELECT * FROM bikes WHERE id = $1;

-- name: ListBikesWithAvailability :many
SELECT b.id, b.name, b.map_x, b.map_y, b.battery_percent, b.suspended,
       EXISTS (
           SELECT 1 FROM rentals r
           WHERE r.bike_id = b.id
             AND r.state IN ('payment_pending', 'reserved', 'unlocking', 'in_use')
       ) AS busy
FROM bikes b
ORDER BY b.id;

-- name: InsertRental :exec
-- 결제 마감 시각에 주기 작업이 한 번 본다 (결제 없이 지나면 취소·만료).
-- 적립금 사용은 같은 트랜잭션에서 정산 모듈이 적는다 (카드 금액 = 선결제 - 적립금 사용, DB가 계산)
-- 지금의 요금 규칙 버전을 고정한다. 선결제는 그 버전의 기본 요금이다 (AD-F003)
INSERT INTO rentals (id, user_id, bike_id, state, prepay_krw, fee_rule_version, created_at, payment_deadline, next_check_at, updated_at)
VALUES (@id, @user_id, @bike_id, 'payment_pending', @prepay_krw, @fee_rule_version, @created_at, @payment_deadline, @payment_deadline, @created_at);

-- name: GetRental :one
SELECT * FROM rentals WHERE id = $1;

-- name: ListRentalsByUser :many
-- 내 이용 내역: 최근 예약부터. before_at 이 있으면 그 건보다 먼저 예약한 건만 (8-3단계, F12)
SELECT * FROM rentals
WHERE user_id = @user_id
  AND (sqlc.narg(before_at)::timestamptz IS NULL
       OR (created_at, id) < (sqlc.narg(before_at)::timestamptz, @before_id::text))
ORDER BY created_at DESC, id DESC
LIMIT @max_rows;

-- name: GetCurrentRentalByUser :one
-- 화면이 보여 줄 진행 중인 건. 반납 처리 중과 미수금도 포함한다
SELECT * FROM rentals
WHERE user_id = $1
  AND state IN ('payment_pending', 'reserved', 'unlocking', 'in_use', 'returning', 'due')
ORDER BY created_at DESC
LIMIT 1;

-- name: GetRidingRentalByBike :one
-- 잠금 통보에는 요청번호가 없을 수 있어 자전거로 찾는다
SELECT * FROM rentals
WHERE bike_id = $1 AND state IN ('in_use', 'returning')
ORDER BY created_at DESC
LIMIT 1;

-- name: MarkApprovalRequested :execrows
-- 결제 확인 중이고 3분 안일 때만. 마감 확인과 기록 사이에 시간이 지나도 마감 뒤에는 승인을 요청하지 않는다
UPDATE rentals
SET approval_requested_at = @now, next_check_at = @next_check_at, updated_at = @now
WHERE id = @id AND state = 'payment_pending' AND payment_deadline >= @now;

-- name: ClearApprovalRequest :execrows
-- PG가 거절했다고 답했다: 기다리는 승인이 없으니 이용자가 다시 결제하거나 취소할 수 있다.
-- 그사이 다시 요청한 승인(시각이 다름)은 지우지 않는다
UPDATE rentals
SET approval_requested_at = NULL, next_check_at = @next_check_at, updated_at = @now
WHERE id = @id AND state = 'payment_pending' AND approval_requested_at = @asked_at;

-- name: MarkReserved :execrows
-- 카드 승인 또는 적립금으로 전액. 예약이 끝나는 시각에 주기 작업이 만료를 본다 (F30)
UPDATE rentals
SET state = 'reserved', reserved_at = @now, reserved_until = @reserved_until,
    next_check_at = @reserved_until, updated_at = @now
WHERE id = @id AND state = 'payment_pending';

-- name: MarkUnlocking :execrows
-- 예약이 끝나는 시각 전에만. 같은 순간의 취소·만료와 겨뤄도 하나만 이긴다
UPDATE rentals
SET state = 'unlocking', unlock_requested_at = @now, next_check_at = @next_check_at, updated_at = @now
WHERE id = @id AND state = 'reserved' AND reserved_until > @now;

-- name: MarkUnlockAccepted :execrows
-- 제조사가 해제 요청을 받았다. 그사이 풀렸다는 통보가 먼저 처리됐어도(이용 중) 적는다
UPDATE rentals SET unlock_accepted_at = @now
WHERE id = @id AND unlock_requested_at = @asked_at;

-- name: MarkInUse :execrows
-- 이용 중에도 1분마다 잠금 여부를 조회한다 (반납 통보가 끊겨도 반납되게)
UPDATE rentals
SET state = 'in_use', started_at = @now, next_check_at = @next_check_at, updated_at = @now
WHERE id = @id AND state = 'unlocking';

-- name: MarkReturning :execrows
UPDATE rentals
SET state = 'returning', locked_at = @locked_at, next_check_at = @next_check_at, updated_at = @now
WHERE id = @id AND state = 'in_use';

-- name: FinishReturn :execrows
-- 요금은 같은 트랜잭션에서 정산 모듈이 쓴다. 여기서는 상태와 이용 시간만
UPDATE rentals
SET state = @state, ride_minutes = @ride_minutes, next_check_at = NULL, updated_at = @now
WHERE id = @id AND state = 'returning';

-- name: SetNextCheck :exec
UPDATE rentals SET next_check_at = @next_check_at WHERE id = @id;

-- name: SetNextCheckInState :exec
-- 그사이 상태가 바뀌었으면(예: 예약됨 → 해제 요청 중) 새 상태가 정한 확인 시각을 덮어쓰지 않는다
UPDATE rentals SET next_check_at = @next_check_at WHERE id = @id AND state = @state;

-- name: ListDueChecks :many
SELECT * FROM rentals
WHERE next_check_at IS NOT NULL AND next_check_at <= @now
ORDER BY next_check_at
LIMIT 100;

-- name: UpsertPerson :one
-- 개인정보(people)는 계정 모듈만 읽고 쓴다. 다른 모듈과 거래 기록은 사람 id만 안다.
-- 학번·교번으로 보관 중인 사람을 찾아 이름·구분·마지막 로그인 시각을 고치고, 없으면 만든다
INSERT INTO people (id, login_id, name, kind, created_at, last_login_at)
VALUES (@id, @login_id::text, @name::text, @kind, @now, @now)
ON CONFLICT (login_id) WHERE erased_at IS NULL
DO UPDATE SET name = EXCLUDED.name, kind = EXCLUDED.kind, last_login_at = EXCLUDED.last_login_at
RETURNING *;

-- name: GetPersonByLoginID :one
SELECT * FROM people WHERE login_id = @login_id::text AND erased_at IS NULL;

-- name: ErasePerson :execrows
-- 개인정보 파기 (F38): 행과 id는 남기고 학번·이름만 지운다. 두 번 해도 처음 시각을 지킨다
UPDATE people
SET login_id = NULL, name = NULL, erased_at = coalesce(erased_at, @now::timestamptz)
WHERE id = @id;

-- name: InsertSession :exec
INSERT INTO sessions (token_hash, user_id, created_at, expires_at)
VALUES ($1, $2, $3, $4);

-- name: GetSession :one
-- 세션의 사람. 개인정보를 파기한 사람의 세션은 통하지 않는다
SELECT s.user_id, p.login_id, p.name, p.kind
FROM sessions s
JOIN people p ON p.id = s.user_id
WHERE s.token_hash = @token_hash AND s.expires_at > @now AND p.erased_at IS NULL;

-- name: DeleteSession :exec
DELETE FROM sessions WHERE token_hash = $1;

-- name: DeleteSessionsOfPerson :exec
DELETE FROM sessions WHERE user_id = $1;

-- name: ExpireUnpaid :execrows
-- 3분 안에 결제하지 못함. 확인한 뒤 새로 승인을 요청했으면(시각이 바뀜) 만료하지 않는다.
-- 적립금으로 낸 금액은 같은 트랜잭션에서 정산 모듈이 적립한다.
-- 승인 결과를 끝내 모른 채 만료하면 next_check_at 을 두어 늦게 승인됐는지 계속 묻는다 (8단계 결제 취소)
UPDATE rentals
SET state = 'cancelled', ended_at = @now::timestamptz, end_reason = 'payment_timeout',
    next_check_at = sqlc.narg(next_check_at)::timestamptz, updated_at = @now::timestamptz
WHERE id = @id AND state = 'payment_pending' AND payment_deadline < @now::timestamptz
  AND approval_requested_at IS NOT DISTINCT FROM sqlc.narg(seen_approval_requested_at)::timestamptz;

-- name: CancelUnpaid :execrows
-- 이용자 취소: 결제 확인 중이고 승인을 기다리지 않을 때만 (F08)
UPDATE rentals
SET state = 'cancelled', ended_at = @now::timestamptz, end_reason = 'cancelled_by_user', next_check_at = NULL, updated_at = @now::timestamptz
WHERE id = @id AND state = 'payment_pending' AND approval_requested_at IS NULL;

-- name: CancelReserved :execrows
-- 이용자 취소: 예약됨이고 예약이 끝나는 시각 전일 때만 (F08). 지났으면 만료가 이긴다
UPDATE rentals
SET state = 'cancelled', ended_at = @now::timestamptz, end_reason = 'cancelled_by_user', next_check_at = NULL, updated_at = @now::timestamptz
WHERE id = @id AND state = 'reserved' AND reserved_until > @now::timestamptz;

-- name: ExpireHold :execrows
-- 예약 5분 지남 (F30). 예약이 끝나는 시각 그 자체부터 만료다
UPDATE rentals
SET state = 'cancelled', ended_at = @now::timestamptz, end_reason = 'hold_expired', next_check_at = NULL, updated_at = @now::timestamptz
WHERE id = @id AND state = 'reserved' AND reserved_until <= @now::timestamptz;

-- name: LastEndedRental :one
-- 재예약 제한: 이 사람이 이 자전거의 이용 건을 since 뒤에 취소·만료했는지 (계정 모듈)
SELECT ended_at::timestamptz FROM rentals
WHERE user_id = @user_id AND bike_id = @bike_id AND ended_at > @since::timestamptz
ORDER BY ended_at DESC
LIMIT 1;

-- name: RecheckInProgress :execrows
-- 재시작 뒤: 확인 시각이 빠진 진행 중인 건(추가 요금 승인 결과를 기다리는 미수금, 운영자에게 넘기지 않은 결제 취소 포함)을
-- 바로 다시 확인한다
UPDATE rentals SET next_check_at = @now
WHERE (state IN ('payment_pending', 'reserved', 'unlocking', 'in_use', 'returning')
       OR (state = 'due' AND extra_approval_requested_at IS NOT NULL)
       OR (state = 'refunding' AND refund_failed_at IS NULL))
  AND next_check_at IS NULL;

-- name: MarkExtraApprovalRequested :execrows
-- 추가 요금 승인 요청 (3단계). 미수금이고 앞선 승인 결과를 기다리지 않을 때만. 같은 순간의 두 요청 중 하나만 이긴다
UPDATE rentals
SET extra_approval_requested_at = @now, next_check_at = @next_check_at, updated_at = @now
WHERE id = @id AND state = 'due' AND extra_approval_requested_at IS NULL;

-- name: ClearExtraApprovalRequest :execrows
-- PG가 추가 요금을 승인하지 않았다: 기다리는 승인이 없으니 이용자가 다시 낼 수 있다.
-- 그사이 다시 요청한 승인(시각이 다름)은 지우지 않는다
UPDATE rentals
SET extra_approval_requested_at = NULL, next_check_at = NULL, updated_at = @now
WHERE id = @id AND state = 'due' AND extra_approval_requested_at = @asked_at;

-- name: MarkExtraPaid :execrows
-- 미수금 → 정산 완료. 원장의 추가 요금 결제는 같은 트랜잭션에서 정산 모듈이 쓴다
UPDATE rentals
SET state = 'settled', extra_approval_requested_at = NULL, next_check_at = NULL, updated_at = @now
WHERE id = @id AND state = 'due';

-- name: HasUnpaidFare :one
-- 미수금이 있는지 (계정 모듈, 예약 가능 여부)
SELECT EXISTS (SELECT 1 FROM rentals WHERE user_id = @user_id AND state = 'due');

-- name: MarkUnlockFailed :execrows
-- 잠금이 풀리지 않음 (8단계, F40): 카드로 낸 몫이 있으면 결제 취소 중, 적립금으로만 냈으면 바로 결제 취소됨.
-- 적립금으로 낸 몫은 같은 트랜잭션에서 정산 모듈이 되돌린다. 같은 순간에 풀린 것이 확인되면(이용 중) 하나만 이긴다
UPDATE rentals
SET state = CASE WHEN card_krw > 0 THEN 'refunding' ELSE 'refunded' END,
    refund_reason = 'unlock_failed', refund_requested_at = @now::timestamptz,
    refunded_at = CASE WHEN card_krw > 0 THEN NULL ELSE @now::timestamptz END,
    next_check_at = CASE WHEN card_krw > 0 THEN @next_check_at::timestamptz END,
    updated_at = @now::timestamptz
WHERE id = @id AND state = 'unlocking';

-- name: SuspendBikeIfInService :execrows
-- 대여 모듈이 이용 건이나 고장 신고와 같은 트랜잭션에서 하는 이용 중지. suspended_by 는 자동이면 'system', 이용 종료면 관리자 ID.
-- 이미 중지된 자전거는 처음 사유를 그대로 둔다
UPDATE bikes
SET suspended = true, suspended_reason = @reason::text, suspended_at = @now::timestamptz, suspended_by = @suspended_by::text
WHERE id = @id AND NOT suspended;

-- name: MarkLateApproval :execrows
-- 취소·만료된 뒤에 카드가 승인됨 (8단계, F40). 예약된 적이 있는 건은 그 결제를 이미 적립했으므로 해당하지 않는다
UPDATE rentals
SET state = 'refunding', refund_reason = 'late_approval', refund_requested_at = @now::timestamptz,
    next_check_at = @next_check_at::timestamptz, updated_at = @now::timestamptz
WHERE id = @id AND state = 'cancelled' AND reserved_at IS NULL;

-- name: BeginRefundAttempt :execrows
-- PG에 취소를 시도하기 전에 횟수와 다음 시각을 먼저 적는다 (중간에 서버가 꺼져도 횟수가 남는다).
-- 본 횟수가 그대로일 때만 바뀌므로 겹친 확인 중 하나만 시도한다
UPDATE rentals
SET refund_attempts = refund_attempts + 1, next_check_at = @next_check_at::timestamptz
WHERE id = @id AND state = 'refunding' AND refund_attempts = @seen_attempts;

-- name: MarkRefundFailed :execrows
-- 다시 시도를 다 썼다: 멈추고 운영자에게 넘긴다. PG 통보나 대조로 취소가 확인되면 그때 끝난다
UPDATE rentals
SET refund_failed_at = @now::timestamptz, next_check_at = NULL, updated_at = @now::timestamptz
WHERE id = @id AND state = 'refunding' AND refund_failed_at IS NULL;

-- name: MarkRefunded :execrows
-- PG에서 취소를 확인함. 원장의 결제 취소는 같은 트랜잭션에서 정산 모듈이 쓴다
UPDATE rentals
SET state = 'refunded', refunded_at = @now::timestamptz, next_check_at = NULL, updated_at = @now::timestamptz
WHERE id = @id AND state = 'refunding';

-- name: MarkEndedByOperator :execrows
-- 운영자의 이용 종료 (8-4단계, F28): 이용 중 → 반납 처리 중. 요금은 cut_off 까지 센다.
-- 같은 순간에 제조사가 잠겼다고 알리면 하나만 이긴다
UPDATE rentals
SET state = 'returning', locked_at = @cut_off::timestamptz, operator_ended_at = @now::timestamptz,
    next_check_at = @next_check_at::timestamptz, updated_at = @now::timestamptz
WHERE id = @id AND state = 'in_use';

-- name: MarkFaultRefund :execrows
-- 고장 신고를 인정함 (8-4단계, F28): 정산 완료·미수금 → 카드로 낸 것이 있으면 결제 취소 중, 없으면 바로 결제 취소됨.
-- 추가 요금의 승인 결과를 기다리는 동안에는 바꾸지 않는다. 적립금과 미수금은 같은 트랜잭션에서 정산 모듈이 되돌린다
UPDATE rentals
SET state = CASE WHEN card_krw > 0 OR (state = 'settled' AND extra_krw > 0) THEN 'refunding' ELSE 'refunded' END,
    refund_reason = 'fault_accepted', refund_requested_at = @now::timestamptz,
    refunded_at = CASE WHEN card_krw > 0 OR (state = 'settled' AND extra_krw > 0) THEN NULL ELSE @now::timestamptz END,
    next_check_at = CASE WHEN card_krw > 0 OR (state = 'settled' AND extra_krw > 0) THEN @next_check_at::timestamptz END,
    updated_at = @now::timestamptz
WHERE id = @id AND (state = 'settled' OR (state = 'due' AND extra_approval_requested_at IS NULL));

-- name: RestartRefund :execrows
-- 다시 시도를 다 쓴 결제 취소를 운영자가 처음부터 다시 시도하게 한다 (8-4단계, F24)
UPDATE rentals
SET refund_failed_at = NULL, refund_attempts = 0, next_check_at = @now::timestamptz, updated_at = @now::timestamptz
WHERE id = @id AND state = 'refunding' AND refund_failed_at IS NOT NULL;

-- name: SearchRentals :many
-- 관리자의 이력 조회 (8-4단계, F23): 최근 예약부터. 빈 조건은 보지 않는다
SELECT * FROM rentals
WHERE (sqlc.narg(user_id)::text IS NULL OR user_id = sqlc.narg(user_id)::text)
  AND (sqlc.narg(bike_id)::text IS NULL OR bike_id = sqlc.narg(bike_id)::text)
  AND (coalesce(cardinality(@states::text[]), 0) = 0 OR state = ANY(@states::text[]))
  AND (sqlc.narg(before_at)::timestamptz IS NULL
       OR (created_at, id) < (sqlc.narg(before_at)::timestamptz, @before_id::text))
ORDER BY created_at DESC, id DESC
LIMIT @max_rows;

-- name: ListUnpaidRentals :many
-- 미수금 (8-4단계, F24): 오래된 것부터
SELECT * FROM rentals WHERE state = 'due' ORDER BY locked_at, id LIMIT @max_rows;

-- name: UnpaidTotal :one
SELECT count(*) AS rentals, coalesce(sum(extra_krw), 0)::bigint AS krw FROM rentals WHERE state = 'due';

-- name: GetPerson :one
-- 사람 번호로 (계정 모듈만). 개인정보를 파기한 사람도 나온다: 학번과 이름이 비어 있다
SELECT * FROM people WHERE id = $1;
