-- 1단계 기반: 감사 기록 (architecture.md 8장, AD-S002)
-- 관리자 조회, 거부된 요청, 서버 시작을 남긴다. AWS 복사는 백업 작업이 맡는다.
-- 추가만 한다. 시각은 앱이 시계 포트에서 얻어 넣는다 (DB의 now()를 쓰지 않는다).
-- detail에는 비밀값·토큰·쿠키 값과 식별자 밖의 개인정보를 넣지 않는다.

CREATE TABLE audit_log (
    id          bigserial PRIMARY KEY,
    at          timestamptz NOT NULL,
    actor       text NOT NULL,              -- 사람 번호(people.id, 학번 아님)·관리자 ID, 'anonymous', 'system', 'vendor' 같은 출처
    action      text NOT NULL,              -- 'hook.signature_rejected', 'login.rejected', 'admin.viewed' ...
    target      text NOT NULL DEFAULT '',   -- 요청 경로나 본 기록의 식별자
    result      text NOT NULL,              -- 'rejected', 'ok'
    remote_addr text NOT NULL DEFAULT '',
    detail      text NOT NULL DEFAULT ''
);
CREATE INDEX audit_log_at ON audit_log (at);

CREATE FUNCTION audit_log_append_only() RETURNS trigger
    LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'audit_log is append-only';
END
$$;

CREATE TRIGGER audit_log_no_change
    BEFORE UPDATE OR DELETE ON audit_log
    FOR EACH ROW EXECUTE FUNCTION audit_log_append_only();
CREATE TRIGGER audit_log_no_truncate
    BEFORE TRUNCATE ON audit_log
    FOR EACH STATEMENT EXECUTE FUNCTION audit_log_append_only();
