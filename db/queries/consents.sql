-- 약관·개인정보 동의 (8-3단계, F16). 계정 모듈만 쓴다.

-- name: InsertLegalDocument :execrows
-- 앱을 켤 때 문서 파일의 판을 더한다. 이미 있는 판은 건드리지 않는다
INSERT INTO legal_documents (kind, version, title, body, consent_required, draft, published_at)
VALUES (@kind, @version, @title, @body, @consent_required, @draft, @published_at)
ON CONFLICT (kind, version) DO NOTHING;

-- name: GetLegalDocument :one
SELECT * FROM legal_documents WHERE kind = @kind AND version = @version;

-- name: ListConsents :many
SELECT kind, version, agreed_at FROM consents WHERE person_id = @person_id ORDER BY agreed_at, kind, version;

-- name: InsertConsent :exec
-- 같은 판에 다시 동의해도 처음 시각을 지킨다
INSERT INTO consents (person_id, kind, version, agreed_at)
VALUES (@person_id, @kind, @version, @agreed_at)
ON CONFLICT (person_id, kind, version) DO NOTHING;
