-- 6단계 관리자 (docs/implementation-plan.md 2장 6단계, 3.4; architecture.md 5.2 관리자 리스너·운영)
--
--   admins            관리자 계정. 사람마다 하나 (AD-S001, 공용 계정 없음)
--   admin_sessions    관리자 세션. 30분 동안 요청이 없으면 끝나고, 길어도 12시간
--   admin_otp_setups  인증 앱 등록 대기. 처음 로그인할 때 만들고 10분 동안 한 번 쓴다
--   bikes             이용 중지 사유·시각·한 사람
--
-- 시각 값은 모두 앱이 시계 포트에서 얻어 넣는다. DB의 now()를 쓰지 않는다.

CREATE TABLE admins (
    id             text PRIMARY KEY,               -- 로그인 ID (예: 'admin'). 감사 기록의 actor
    name           text NOT NULL,
    -- 자체 비밀번호는 일방향으로만 저장한다 (개인정보의 안전성 확보조치 기준). bcrypt
    password_hash  text NOT NULL,
    -- 인증 앱(TOTP) Base32 키. NULL이면 아직 등록하지 않았다.
    -- TODO(오픈 전, 11단계): 저장소 밖에 둔 키로 암호화해서 저장한다. 지금은 평문이다.
    totp_secret    text,
    -- 마지막으로 받은 인증 앱 번호의 시간 칸(30초). 이보다 큰 칸의 번호만 받는다 (같은 번호 재사용 차단)
    totp_last_step bigint  NOT NULL DEFAULT 0,
    failed_logins  integer NOT NULL DEFAULT 0 CHECK (failed_logins >= 0),  -- 연속 실패 수
    locked_until   timestamptz,                    -- 5번 연속 실패하면 15분 잠근다
    created_at     timestamptz NOT NULL,
    disabled_at    timestamptz                     -- 계정을 지우지 않고 막는다 (감사 기록이 가리키므로)
);

-- 쿠키 값은 저장하지 않고 SHA-256만 둔다
CREATE TABLE admin_sessions (
    token_hash   text PRIMARY KEY,
    admin_id     text NOT NULL REFERENCES admins (id) ON DELETE CASCADE,
    created_at   timestamptz NOT NULL,
    last_seen_at timestamptz NOT NULL,
    expires_at   timestamptz NOT NULL              -- 마지막 요청 + 30분과 만든 시각 + 12시간 중 이른 쪽
);
CREATE INDEX admin_sessions_admin ON admin_sessions (admin_id);
CREATE INDEX admin_sessions_expires ON admin_sessions (expires_at);

-- 등록 안내의 setupToken도 SHA-256만 둔다. 관리자마다 가장 최근 것 하나만 남긴다
CREATE TABLE admin_otp_setups (
    token_hash text PRIMARY KEY,
    admin_id   text NOT NULL REFERENCES admins (id) ON DELETE CASCADE,
    -- TODO(오픈 전, 11단계): admins.totp_secret과 같이 암호화한다
    secret     text    NOT NULL,
    attempts   integer NOT NULL DEFAULT 0 CHECK (attempts >= 0),  -- 틀린 번호 수. 5번이면 지운다
    created_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL
);
CREATE INDEX admin_otp_setups_admin ON admin_otp_setups (admin_id);

-- 이용 중지 사유. 중지하지 않은 자전거에는 없다.
-- suspended_by는 관리자 ID다. 8단계의 자동 이용 중지는 'system'을 쓰므로 admins를 참조하지 않는다.
-- 중지·재개 이력은 감사 기록(admin.bike_suspended, admin.bike_resumed)에 남는다.
ALTER TABLE bikes
    ADD COLUMN suspended_reason text,
    ADD COLUMN suspended_at     timestamptz,
    ADD COLUMN suspended_by     text,
    ADD CONSTRAINT bikes_suspension_shape CHECK (
        suspended OR (suspended_reason IS NULL AND suspended_at IS NULL AND suspended_by IS NULL));
