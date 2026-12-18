-- 화면 확인용 확장 (12-10): 로그인 세션, 반납과 요금 확정
-- 요금 규칙 파일 반영과 추가 요금 결제는 3단계, 실제 학교 로그인은 5단계에서 마무리한다.

ALTER TABLE rentals
    ADD COLUMN locked_at    timestamptz,                         -- 제조사가 알려 준 잠근 시각 (요금 기준)
    ADD COLUMN ride_minutes integer CHECK (ride_minutes >= 0),
    ADD COLUMN fare_krw     bigint  CHECK (fare_krw >= 0),       -- 확정 요금. 정산 모듈만 쓴다 (R4)
    ADD COLUMN extra_krw    bigint  CHECK (extra_krw >= 0);      -- 선결제 뒤 더 낼 금액

-- 로그인 세션. 쿠키 값은 저장하지 않고 SHA-256만 둔다
CREATE TABLE sessions (
    token_hash text PRIMARY KEY,
    user_id    text        NOT NULL,
    user_name  text        NOT NULL,
    created_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL
);
CREATE INDEX sessions_expires ON sessions (expires_at);
