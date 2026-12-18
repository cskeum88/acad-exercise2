-- 로그인 시도 제한 (5단계). 계정 모듈만 읽고 쓴다.

-- name: LockLoginAttempts :exec
-- 한 학번·교번의 실패를 세고 잠그는 동안 같은 학번의 다른 실패를 기다리게 한다 (트랜잭션이 끝나면 풀림)
SELECT pg_advisory_xact_lock(hashtextextended('login:' || @login_id::text, 0));

-- name: GetLoginLock :one
-- 지금 잠겨 있으면 풀리는 시각
SELECT locked_until FROM login_locks
WHERE login_id = @login_id AND locked_until > @now;

-- name: InsertLoginFailure :exec
INSERT INTO login_failures (login_id, failed_at) VALUES (@login_id, @failed_at);

-- name: CountLoginFailures :one
-- since 뒤(since는 빼고)의 실패 수
SELECT count(*) FROM login_failures
WHERE login_id = @login_id AND failed_at > @since;

-- name: LockLogin :exec
INSERT INTO login_locks (login_id, locked_until) VALUES (@login_id, @locked_until)
ON CONFLICT (login_id) DO UPDATE SET locked_until = EXCLUDED.locked_until;

-- name: ClearLoginFailures :exec
DELETE FROM login_failures WHERE login_id = @login_id;

-- name: PruneLoginFailures :exec
-- 더는 세지 않는 실패 (모든 학번). 정리일 뿐이라 다른 처리가 잡고 있는 행은 기다리지 않고 다음에 지운다
DELETE FROM login_failures f
WHERE f.id IN (SELECT o.id FROM login_failures o WHERE o.failed_at <= @before FOR UPDATE SKIP LOCKED);

-- name: PruneLoginLocks :exec
-- 끝난 잠금 (모든 학번). 위와 같이 기다리지 않는다
DELETE FROM login_locks l
WHERE l.login_id IN (SELECT o.login_id FROM login_locks o WHERE o.locked_until <= @now FOR UPDATE SKIP LOCKED);
