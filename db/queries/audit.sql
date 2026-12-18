-- 감사 기록은 추가만 한다 (audit_log는 수정·삭제가 막혀 있다). internal/shared/audit만 이 패키지를 쓴다

-- name: AppendAudit :one
INSERT INTO audit_log (at, actor, action, target, result, remote_addr, detail)
VALUES ($1, $2, $3, $4, $5, $6, $7)
RETURNING id;

-- name: ListAuditBetween :many
-- AD-S002: 정해진 기간에 누가 언제 무엇을 봤는지, 어떤 요청이 거부됐는지 찾는다
SELECT * FROM audit_log
WHERE at >= @from_at AND at < @to_at
ORDER BY at, id
LIMIT @max_rows;

-- name: SearchAudit :many
-- 관리자 화면 (8-4단계, F26): 최근 것부터. 빈 조건은 보지 않는다
SELECT * FROM audit_log
WHERE (sqlc.narg(before)::bigint IS NULL OR id < sqlc.narg(before)::bigint)
  AND (sqlc.narg(from_at)::timestamptz IS NULL OR at >= sqlc.narg(from_at)::timestamptz)
  AND (sqlc.narg(to_at)::timestamptz IS NULL OR at < sqlc.narg(to_at)::timestamptz)
  AND (sqlc.narg(actor)::text IS NULL OR actor = sqlc.narg(actor)::text)
  AND (sqlc.narg(result)::text IS NULL OR result = sqlc.narg(result)::text)
  AND (coalesce(cardinality(@actions::text[]), 0) = 0 OR action = ANY(@actions::text[]))
ORDER BY id DESC
LIMIT @max_rows;
