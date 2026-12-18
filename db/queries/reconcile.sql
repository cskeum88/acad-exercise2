-- 결제 대조 (4단계, F35). 정산 모듈만 쓴다 (architecture.md 5.3 R4)

-- name: CoveredUntil :one
SELECT covered_until FROM payment_reconcile_state;

-- name: SetCoveredUntil :exec
INSERT INTO payment_reconcile_state (covered_until) VALUES (@covered_until)
ON CONFLICT (only_row) DO UPDATE SET covered_until = excluded.covered_until;

-- name: ListCardEntriesSince :many
-- 최근에 원장에 적은 카드 결제와 결제 취소
SELECT rental_id, kind FROM ledger_entries
WHERE kind IN ('prepay_approved', 'extra_paid', 'prepay_refunded', 'extra_refunded') AND recorded_at >= @since
ORDER BY id;

-- name: ListCardEntries :many
SELECT rental_id, kind, amount_krw, pg_approval_no, recorded_at FROM ledger_entries
WHERE kind IN ('prepay_approved', 'extra_paid', 'prepay_refunded', 'extra_refunded') AND rental_id = ANY(@rental_ids::text[])
ORDER BY id;

-- name: ListRentalStates :many
SELECT id, state FROM rentals WHERE id = ANY(@rental_ids::text[]);

-- name: ListRentalsChangedSince :many
SELECT id FROM rentals WHERE updated_at >= @since ORDER BY updated_at, id;

-- name: ListOpenMismatches :many
SELECT * FROM payment_mismatches WHERE resolved_at IS NULL ORDER BY first_seen_at, id;

-- name: SaveMismatch :exec
-- 이미 열려 있는 같은 어긋남이면 마지막으로 본 시각과 내용만 고친다
INSERT INTO payment_mismatches (order_id, rental_id, kind, pg_krw, ledger_krw, detail, first_seen_at, last_seen_at)
VALUES (@order_id, @rental_id, @kind, @pg_krw, @ledger_krw, @detail, @seen_at, @seen_at)
ON CONFLICT (order_id, kind) WHERE resolved_at IS NULL
DO UPDATE SET pg_krw = excluded.pg_krw, ledger_krw = excluded.ledger_krw, detail = excluded.detail,
              last_seen_at = excluded.last_seen_at;

-- name: ResolveMismatch :exec
UPDATE payment_mismatches SET resolved_at = greatest(@now::timestamptz, first_seen_at)
WHERE id = @id AND resolved_at IS NULL;

-- name: ListResolvedMismatches :many
SELECT * FROM payment_mismatches WHERE resolved_at IS NOT NULL ORDER BY resolved_at DESC, id DESC LIMIT @max_rows;

-- name: CheckMismatch :one
-- 운영자가 확인하고 적은 것 (8-4단계, F24). 다시 적으면 마지막 것이 남는다 (그전 것은 감사 기록에 있다)
UPDATE payment_mismatches SET checked_at = @now::timestamptz, checked_by = @checked_by::text, check_note = @check_note::text
WHERE id = @id
RETURNING *;
