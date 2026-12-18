-- 운영 모듈(internal/domain/ops)만 쓴다: 관리자 계정·세션·인증 앱 등록, 자전거 현황과 이용 중지

-- name: CountAdmins :one
SELECT count(*) FROM admins;

-- name: InsertAdmin :exec
INSERT INTO admins (id, name, password_hash, created_at)
VALUES (@id, @name, @password_hash, @created_at);

-- name: GetAdmin :one
SELECT * FROM admins WHERE id = $1;

-- name: LockAdmin :one
-- 로그인이 세션·등록 안내를 만들 때와 서버 명령이 계정을 바꿀 때 먼저 잠근다.
-- 그래서 막거나 비밀번호를 바꾼 뒤에 옛 비밀번호로 시작한 세션이 남지 않는다
SELECT * FROM admins WHERE id = $1 FOR UPDATE;

-- name: ListAdmins :many
-- 서버 명령 admin list. 비밀번호와 인증 앱 비밀값은 읽지 않는다
SELECT id, name, disabled_at, locked_until, (totp_secret IS NOT NULL)::boolean AS otp_registered
FROM admins
ORDER BY id;

-- name: DisableAdmin :exec
UPDATE admins SET disabled_at = @now WHERE id = @id;

-- name: EnableAdmin :exec
-- 실패 횟수와 잠금도 푼다
UPDATE admins SET disabled_at = NULL, failed_logins = 0, locked_until = NULL WHERE id = $1;

-- name: SetAdminPassword :exec
UPDATE admins SET password_hash = @password_hash, failed_logins = 0, locked_until = NULL WHERE id = @id;

-- name: ForgetAdminTotp :exec
UPDATE admins SET totp_secret = NULL, totp_last_step = 0, failed_logins = 0, locked_until = NULL WHERE id = $1;

-- name: ListAdminTotpSecrets :many
-- 서버가 시작할 때 암호화하지 않은 것을 찾는다
SELECT id, totp_secret::text AS secret FROM admins WHERE totp_secret IS NOT NULL ORDER BY id;

-- name: SealAdminTotp :execrows
-- 읽은 값이 그대로일 때만 바꾼다 (그 사이 다시 등록했으면 0행)
UPDATE admins SET totp_secret = @sealed::text WHERE id = @id AND totp_secret = @plain::text;

-- name: RecordAdminLoginFailure :one
-- 연속 실패를 하나 더한다. max_failures번째면 잠그고 수를 0으로 되돌린다 (잠금이 풀리면 처음부터 센다)
UPDATE admins
SET failed_logins = CASE WHEN failed_logins + 1 >= @max_failures::integer THEN 0 ELSE failed_logins + 1 END,
    locked_until  = CASE WHEN failed_logins + 1 >= @max_failures::integer THEN @lock_until::timestamptz ELSE locked_until END
WHERE id = @id
RETURNING failed_logins, locked_until;

-- name: ResetAdminLoginFailures :exec
UPDATE admins SET failed_logins = 0, locked_until = NULL WHERE id = $1;

-- name: UseAdminTotpStep :execrows
-- 인증 앱 번호의 시간 칸을 쓴다. 이미 같거나 나중 칸을 썼으면 0행 (같은 번호 재사용, 동시 요청)
UPDATE admins SET totp_last_step = @step
WHERE id = @id AND totp_secret IS NOT NULL AND totp_last_step < @step;

-- name: EnrollAdminTotp :execrows
-- 아직 등록하지 않은 관리자만. 동시에 두 번 마쳐도 한 번만 등록된다
UPDATE admins SET totp_secret = @secret, totp_last_step = @step
WHERE id = @id AND totp_secret IS NULL AND disabled_at IS NULL;

-- name: DeleteAdminOtpSetupsOf :exec
DELETE FROM admin_otp_setups WHERE admin_id = $1;

-- name: ListAdminOtpSetupSecrets :many
SELECT token_hash, admin_id, secret FROM admin_otp_setups;

-- name: SealAdminOtpSetup :execrows
UPDATE admin_otp_setups SET secret = @sealed WHERE token_hash = @token_hash AND secret = @plain;

-- name: InsertAdminOtpSetup :exec
INSERT INTO admin_otp_setups (token_hash, admin_id, secret, created_at, expires_at)
VALUES (@token_hash, @admin_id, @secret, @created_at, @expires_at);

-- name: GetAdminOtpSetup :one
SELECT * FROM admin_otp_setups WHERE token_hash = @token_hash AND expires_at > @now;

-- name: FailAdminOtpSetup :one
UPDATE admin_otp_setups SET attempts = attempts + 1 WHERE token_hash = $1
RETURNING attempts;

-- name: TakeAdminOtpSetup :one
-- 한 번만 쓴다: 지우면서 읽는다
DELETE FROM admin_otp_setups WHERE token_hash = @token_hash AND expires_at > @now
RETURNING *;

-- name: DeleteAdminOtpSetup :exec
DELETE FROM admin_otp_setups WHERE token_hash = $1;

-- name: InsertAdminSession :exec
INSERT INTO admin_sessions (token_hash, admin_id, created_at, last_seen_at, expires_at)
VALUES (@token_hash, @admin_id, @created_at, @created_at, @expires_at);

-- name: GetAdminSession :one
-- 끝나지 않은 세션과 그 관리자. 막힌 관리자의 세션은 통하지 않는다
SELECT s.admin_id, s.created_at, a.name
FROM admin_sessions s
JOIN admins a ON a.id = s.admin_id
WHERE s.token_hash = @token_hash AND s.expires_at > @now AND a.disabled_at IS NULL;

-- name: TouchAdminSession :exec
UPDATE admin_sessions SET last_seen_at = @now, expires_at = @expires_at
WHERE token_hash = @token_hash AND expires_at > @now;

-- name: DeleteAdminSession :exec
DELETE FROM admin_sessions WHERE token_hash = $1;

-- name: DeleteAdminSessionsOf :exec
DELETE FROM admin_sessions WHERE admin_id = $1;

-- name: DeleteExpiredAdminSessions :exec
DELETE FROM admin_sessions WHERE expires_at <= @now;

-- name: ListAdminBikes :many
-- 자전거 현황. current_state는 그 자전거의 가장 최근 진행 중인 이용 건 상태 (없으면 ''), open_faults는 처리하지 않은 고장 신고의 종류 (F21)
SELECT b.id, b.name, b.map_x, b.map_y, b.battery_percent,
       b.suspended, b.suspended_reason, b.suspended_at, b.suspended_by,
       ARRAY(
           SELECT f.kind FROM fault_reports f
           WHERE f.bike_id = b.id AND f.resolved_at IS NULL
           GROUP BY f.kind
           ORDER BY min(f.id)
       )::text[] AS open_faults,
       coalesce((
           SELECT r.state FROM rentals r
           WHERE r.bike_id = b.id
             AND r.state IN ('payment_pending', 'reserved', 'unlocking', 'in_use', 'returning')
           ORDER BY r.created_at DESC
           LIMIT 1
       ), '')::text AS current_state
FROM bikes b
ORDER BY b.id;

-- name: GetAdminBike :one
SELECT b.id, b.name, b.map_x, b.map_y, b.battery_percent,
       b.suspended, b.suspended_reason, b.suspended_at, b.suspended_by,
       ARRAY(
           SELECT f.kind FROM fault_reports f
           WHERE f.bike_id = b.id AND f.resolved_at IS NULL
           GROUP BY f.kind
           ORDER BY min(f.id)
       )::text[] AS open_faults,
       coalesce((
           SELECT r.state FROM rentals r
           WHERE r.bike_id = b.id
             AND r.state IN ('payment_pending', 'reserved', 'unlocking', 'in_use', 'returning')
           ORDER BY r.created_at DESC
           LIMIT 1
       ), '')::text AS current_state
FROM bikes b
WHERE b.id = $1;

-- name: SuspendBike :execrows
-- 새 예약만 막는다. 진행 중인 이용 건은 건드리지 않는다
UPDATE bikes
SET suspended = true, suspended_reason = @reason, suspended_at = @now, suspended_by = @admin_id
WHERE id = @id;

-- name: ResumeBike :execrows
UPDATE bikes
SET suspended = false, suspended_reason = NULL, suspended_at = NULL, suspended_by = NULL
WHERE id = @id;

-- name: CountAttention :one
-- 관리자 메뉴에 보일 처리할 일의 개수 (8-4단계). 결제 불일치는 정산 모듈이 센다
SELECT (SELECT count(*) FROM fault_reports WHERE resolved_at IS NULL) AS open_faults,
       (SELECT count(*) FROM alerts WHERE resolved_at IS NULL)        AS open_alerts;
