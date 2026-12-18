-- 3단계 요금 규칙 파일 (docs/implementation-plan.md 2장 3단계, architecture.md ④ 요금 규칙, ADR-004)
--
--   fee_rule_versions  검사를 통과해 반영한 요금 규칙. 이 표가 변경 이력이다 (추가만 한다).
--                      버전 번호는 반영할 때마다 1씩 늘어난다 (앱이 잠금을 걸고 마지막 번호 + 1을 넣는다).
--                      rule 은 파일과 같은 모양의 JSON: {"bike": {"baseMinutes": 30, ...}}
--                      버전 1은 이 변경이 넣는 기본값(뼈대부터 써 온 값)이다. 그래서 언제나 버전이 하나 이상 있다.
--   fee_rule_errors    검사에서 떨어진 파일 내용. 같은 내용은 한 번만 남긴다. 관리자 화면에 보여 주는 것은 8단계
--   rentals.fee_rule_version  이용 건을 만들 때의 버전을 고정한다 (AD-F003). 선결제, 결제 뒤 예약 유지 시간,
--                      이용 중 요금, 반납 때 확정 요금이 모두 이 버전을 따른다
--
-- 시각 값은 앱이 시계 포트에서 얻어 넣는다. DB의 now()를 쓰지 않는다.
-- 버전 1의 반영 시각은 이 DB에 처음 구조 변경을 적용한 시각(앱이 시계 포트로 적은 값)으로 둔다.
-- 그때부터 써 온 값이기 때문이다.

CREATE TABLE fee_rule_versions (
    version        bigint PRIMARY KEY CHECK (version > 0),
    rule           jsonb  NOT NULL,
    content_sha256 text,                 -- 반영한 파일 내용의 SHA-256. 버전 1은 파일에서 온 것이 아니라 비어 있다
    applied_at     timestamptz NOT NULL
);

CREATE FUNCTION fee_rule_versions_append_only() RETURNS trigger
    LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'fee_rule_versions is append-only';
END
$$;

CREATE TRIGGER fee_rule_versions_no_change
    BEFORE UPDATE OR DELETE ON fee_rule_versions
    FOR EACH ROW EXECUTE FUNCTION fee_rule_versions_append_only();
CREATE TRIGGER fee_rule_versions_no_truncate
    BEFORE TRUNCATE ON fee_rule_versions
    FOR EACH STATEMENT EXECUTE FUNCTION fee_rule_versions_append_only();

INSERT INTO fee_rule_versions (version, rule, applied_at)
VALUES (1,
        '{"bike": {"baseMinutes": 30, "baseKrw": 1000, "unitMinutes": 10, "unitKrw": 300, "maxKrw": 20000, "holdMinutes": 5}}',
        (SELECT min(applied_at) FROM schema_migrations));

CREATE TABLE fee_rule_errors (
    id             bigserial PRIMARY KEY,
    at             timestamptz NOT NULL,  -- 처음 발견한 시각
    content_sha256 text,                  -- 떨어진 파일 내용의 SHA-256. 파일을 읽지 못했으면 비어 있다
    message        text NOT NULL          -- 어느 항목이 왜 틀렸는지 (운영자에게 보여 준다)
);
-- 같은 내용(같은 이유)은 한 번만. 2초마다 다시 읽어도, 앱을 다시 켜도 줄이 늘지 않는다
CREATE UNIQUE INDEX fee_rule_errors_once ON fee_rule_errors (content_sha256, message) NULLS NOT DISTINCT;
CREATE INDEX fee_rule_errors_at ON fee_rule_errors (at);

-- 기존 이용 건은 모두 버전 1(지금까지의 기본값)로 만든 것이다. 그 뒤로는 앱이 반드시 버전을 적는다 (기본값 없음)
ALTER TABLE rentals
    ADD COLUMN fee_rule_version bigint NOT NULL DEFAULT 1 REFERENCES fee_rule_versions (version);
ALTER TABLE rentals ALTER COLUMN fee_rule_version DROP DEFAULT;
