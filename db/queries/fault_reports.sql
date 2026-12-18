-- 고장 신고 (8-3단계, F15)와 운영자의 처리 (8-4단계, F28). 대여 모듈이 적는다

-- name: InsertFaultReport :execrows
-- 한 이용 건에서 종류마다 한 번. 다시 보내면 처음 신고를 지킨다
INSERT INTO fault_reports (rental_id, bike_id, kind, note, reported_at)
VALUES (@rental_id, @bike_id, @kind, @note, @reported_at)
ON CONFLICT (rental_id, kind) DO NOTHING;

-- name: ListFaultReports :many
SELECT * FROM fault_reports WHERE rental_id = @rental_id ORDER BY id;

-- name: GetFaultReport :one
SELECT * FROM fault_reports WHERE id = @id;

-- name: ListOpenFaultReports :many
-- 처리하지 않은 신고, 오래된 것부터
SELECT * FROM fault_reports WHERE resolved_at IS NULL ORDER BY reported_at, id;

-- name: ListResolvedFaultReports :many
SELECT * FROM fault_reports WHERE resolved_at IS NOT NULL ORDER BY resolved_at DESC, id DESC LIMIT @max_rows;

-- name: ResolveFaultReport :execrows
-- 한 번만 처리한다. 두 운영자가 동시에 눌러도 하나만 이긴다.
-- 개발용 시계를 되돌리면 지금이 신고한 시각보다 앞설 수 있다
UPDATE fault_reports
SET resolved_at = greatest(@now::timestamptz, reported_at), resolved_by = @resolved_by::text,
    refund_accepted = @refund_accepted::boolean, resolution_note = @resolution_note::text
WHERE id = @id AND resolved_at IS NULL;
