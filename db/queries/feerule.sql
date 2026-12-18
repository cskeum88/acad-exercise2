-- 요금 규칙 파일 (3단계). 버전과 오류는 공통 기반의 요금 규칙 읽기(internal/shared/feerule)가 쓰고,
-- 정산 모듈이 읽는다. 이용 건에 고정한 버전은 대여 모듈이 이용 건을 만들 때 적는다 (InsertRental).

-- name: LatestFeeRuleVersion :one
-- 새 이용 건에 고정할 버전: 마지막으로 반영한 것
SELECT * FROM fee_rule_versions ORDER BY version DESC LIMIT 1;

-- name: GetFeeRuleVersion :one
SELECT * FROM fee_rule_versions WHERE version = $1;

-- name: LockFeeRuleVersions :exec
-- 마지막 버전을 읽고 다음 번호를 넣는 동안 다른 반영을 기다리게 한다 (트랜잭션이 끝나면 풀림)
SELECT pg_advisory_xact_lock(hashtextextended('fee_rule_versions', 0));

-- name: InsertFeeRuleVersion :exec
INSERT INTO fee_rule_versions (version, rule, content_sha256, applied_at)
VALUES (@version, @rule, @content_sha256, @applied_at);

-- name: InsertFeeRuleError :execrows
-- 같은 내용(같은 이유)은 처음 한 번만 남는다
INSERT INTO fee_rule_errors (at, content_sha256, message)
VALUES (@at, @content_sha256, @message)
ON CONFLICT DO NOTHING;

-- name: GetRentalFeeRuleVersion :one
-- 이 이용 건에 고정한 요금 규칙 버전 (정산 모듈이 요금을 확정할 때)
SELECT fee_rule_version FROM rentals WHERE id = $1;

-- name: ListFeeRuleVersions :many
-- 관리자 화면: 반영한 규칙, 최근 것부터 (8-4단계, F25)
SELECT * FROM fee_rule_versions ORDER BY version DESC LIMIT @max_rows;

-- name: ListFeeRuleErrors :many
-- 관리자 화면: 반영하지 않은 파일의 오류, 최근 것부터 (8-4단계, F25)
SELECT * FROM fee_rule_errors ORDER BY at DESC, id DESC LIMIT @max_rows;
