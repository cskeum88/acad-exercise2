-- 1단계 기반: 개인정보와 거래 기록을 나눠 저장한다 (AD-CON006, AD-CON008, F38)
--
-- 보관 기간이 다른 두 종류의 데이터를 다른 테이블에 둔다.
--
--   개인정보   people                  학번·교번과 이름만 둔다 (최소 수집, AD-CON006).
--                                      보관 기간이 지나면 파기한다 (F38, Phase 2. 파기 작업은 그때 만든다).
--                                      파기 = login_id·name을 NULL로 바꾸고 erased_at에 시각을 적는다.
--                                      행과 id는 남는다. 계정 모듈만 읽고 쓴다.
--   거래 기록  rentals, ledger_entries 결제·공급 기록, 5년 보존 (전자상거래법, AD-CON008).
--                                      사람은 people.id(뜻 없는 임의 값)로만 가리킨다. 학번·이름이 없으므로
--                                      개인정보를 파기해도 거래 기록은 고치지도 지우지도 않는다.
--
-- 시각 값은 앱이 시계 포트에서 얻어 넣는다. DB의 now()를 쓰지 않는다.

CREATE TABLE people (
    id            text PRIMARY KEY,            -- 'p_' + 16진수 16자. 화면·API로 내보내지 않는다
    login_id      text,                        -- 학번·교번. 파기하면 NULL
    name          text,                        -- 파기하면 NULL
    kind          text NOT NULL CHECK (kind IN ('student', 'staff')),
    created_at    timestamptz NOT NULL,
    last_login_at timestamptz,                 -- 보관 기간을 셀 기준 (F38)
    erased_at     timestamptz,                 -- 파기한 시각. NULL이면 보관 중
    -- 보관 중이면 학번과 이름이 있고, 파기했으면 둘 다 없다
    CONSTRAINT people_erased_shape CHECK (
        (erased_at IS NULL AND login_id IS NOT NULL AND name IS NOT NULL)
        OR (erased_at IS NOT NULL AND login_id IS NULL AND name IS NULL))
);
-- 보관 중인 사람 가운데 학번·교번은 하나. 파기한 뒤 같은 학번으로 로그인하면 새 사람이 된다
CREATE UNIQUE INDEX people_login_id ON people (login_id) WHERE erased_at IS NULL;

COMMENT ON TABLE people IS
    '개인정보(학번·교번, 이름). 보관 기간이 지나면 login_id·name을 NULL로, erased_at 기록 (F38). 계정 모듈만 읽고 쓴다';
COMMENT ON TABLE rentals IS
    '거래 기록. 5년 보존 (AD-CON008). 사람은 people.id로만 가리킨다';
COMMENT ON TABLE ledger_entries IS
    '거래 기록(금액 원장). 5년 보존, 추가만 한다 (AD-CON008, AD-I002)';

-- 기존 개발 데이터: rentals.user_id에 학번·교번이 그대로 들어 있다.
-- 사람마다 people 행을 만들고 이용 건이 그 id를 가리키게 바꾼다.
-- 이름은 알 수 없어 학번으로 두며, 다음 로그인 때 학교가 알려 준 이름으로 바뀐다.
-- 만든 시각은 now() 대신 그 사람의 첫 이용 건 시각을 쓴다.
INSERT INTO people (id, login_id, name, kind, created_at)
SELECT 'p_' || substr(md5(gen_random_uuid()::text), 1, 16),
       user_id,
       user_id,
       CASE WHEN user_id LIKE 'S%' THEN 'staff' ELSE 'student' END,
       min(created_at)
FROM rentals
GROUP BY user_id;

UPDATE rentals r
SET user_id = p.id
FROM people p
WHERE p.login_id = r.user_id;

-- 이용 건의 사람은 people 행이 있어야 한다. 사람 행은 지우지 않고 파기(NULL)만 하므로
-- ON DELETE RESTRICT로 "거래 기록이 가리키는 사람을 지우는" 실수를 DB가 막는다.
ALTER TABLE rentals
    ADD CONSTRAINT rentals_user_id_fkey FOREIGN KEY (user_id) REFERENCES people (id) ON DELETE RESTRICT;

-- 세션도 사람 id만 갖고, 이름은 people에서 읽는다. 기존 세션은 지운다 (다시 로그인).
DELETE FROM sessions;
ALTER TABLE sessions DROP COLUMN user_name;
ALTER TABLE sessions
    ADD CONSTRAINT sessions_user_id_fkey FOREIGN KEY (user_id) REFERENCES people (id) ON DELETE CASCADE;
CREATE INDEX sessions_user ON sessions (user_id);  -- 파기할 때 그 사람의 세션을 지운다
