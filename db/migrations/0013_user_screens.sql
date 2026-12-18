-- 8-3단계 이용자 화면 (docs/implementation-plan.md 2장 8단계, F12·F13·F15·F16)
--
--   rentals.unlock_accepted_at  제조사가 잠금 해제 요청을 받았다고 답한 시각 (사용자 결정 12-15).
--                               비어 있으면 요청이 제조사에 닿았는지 모른다: 잠금이 풀리지 않아 결제를 취소해도 자전거 탓이 아니므로
--                               이용 중지하지 않는다.
--   legal_documents             게시한 약관·개인정보 문서의 판. 앱을 켤 때 문서 파일에서 새 판을 더한다. 고치거나 지우지 않는다:
--                               누가 어느 내용에 동의했는지 나중에도 보일 수 있어야 한다.
--   consents                    동의 기록 (누가, 어느 문서의 어느 판에, 언제). 추가만 한다. 개인정보를 파기해도 사람 번호만 남는다. 계정 모듈만 읽고 쓴다.
--   fault_reports               이용자의 고장 신고. 한 이용 건에서 종류마다 한 줄. 처리(resolved_*)는 8-4단계의 운영 모듈이 적는다.
--                               자물쇠가 잠기지 않는 고장(lock)의 reported_at 이 요금을 세는 마지막 시각이 된다.
--
-- 시각 값은 앱이 시계 포트에서 얻어 넣는다. DB의 now()를 쓰지 않는다.

ALTER TABLE rentals
    ADD COLUMN unlock_accepted_at timestamptz,
    ADD CONSTRAINT rentals_unlock_accepted CHECK (unlock_accepted_at IS NULL OR unlock_requested_at IS NOT NULL);

-- 내 이용 내역과 적립금 내역: 한 사람의 이용 건을 최근 예약부터
CREATE INDEX rentals_by_user ON rentals (user_id, created_at DESC, id DESC);

CREATE FUNCTION records_append_only() RETURNS trigger
    LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION '% is append-only', TG_TABLE_NAME;
END
$$;

CREATE TABLE legal_documents (
    kind             text NOT NULL CHECK (kind IN ('terms', 'privacy_consent', 'privacy_policy', 'business')),
    version          text NOT NULL CHECK (version <> ''),
    title            text NOT NULL CHECK (title <> ''),
    body             text NOT NULL CHECK (body <> ''),   -- 문단을 빈 줄로 이은 것
    consent_required boolean NOT NULL,
    draft            boolean NOT NULL,
    published_at     timestamptz NOT NULL,               -- 이 판으로 앱을 처음 켠 시각
    PRIMARY KEY (kind, version)
);
CREATE TRIGGER legal_documents_no_change
    BEFORE UPDATE OR DELETE ON legal_documents
    FOR EACH ROW EXECUTE FUNCTION records_append_only();
CREATE TRIGGER legal_documents_no_truncate
    BEFORE TRUNCATE ON legal_documents
    FOR EACH STATEMENT EXECUTE FUNCTION records_append_only();

CREATE TABLE consents (
    person_id text NOT NULL REFERENCES people (id) ON DELETE RESTRICT,
    kind      text NOT NULL,
    version   text NOT NULL,
    agreed_at timestamptz NOT NULL,
    PRIMARY KEY (person_id, kind, version),
    FOREIGN KEY (kind, version) REFERENCES legal_documents (kind, version)
);
CREATE TRIGGER consents_no_change
    BEFORE UPDATE OR DELETE ON consents
    FOR EACH ROW EXECUTE FUNCTION records_append_only();
CREATE TRIGGER consents_no_truncate
    BEFORE TRUNCATE ON consents
    FOR EACH STATEMENT EXECUTE FUNCTION records_append_only();

CREATE TABLE fault_reports (
    id          bigserial PRIMARY KEY,
    rental_id   text NOT NULL REFERENCES rentals (id),
    bike_id     text NOT NULL REFERENCES bikes (id),
    kind        text NOT NULL CHECK (kind IN ('tire', 'brake', 'chain', 'lock', 'other')),
    note        text CHECK (note <> '' AND char_length(note) <= 200),
    reported_at timestamptz NOT NULL,
    resolved_at timestamptz,
    CONSTRAINT fault_reports_other_has_note CHECK (kind <> 'other' OR note IS NOT NULL),
    CONSTRAINT fault_reports_times CHECK (resolved_at IS NULL OR resolved_at >= reported_at),
    CONSTRAINT fault_reports_once UNIQUE (rental_id, kind)
);
-- 아직 처리하지 않은 신고 (8-4단계 관리자 화면)
CREATE INDEX fault_reports_open ON fault_reports (reported_at) WHERE resolved_at IS NULL;
