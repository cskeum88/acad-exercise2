-- 5단계 로그인과 상태 수집 (docs/implementation-plan.md 2장 5단계, F01·F33)
--
--   bikes.status_reported_at  제조사가 상태(배터리·지도 위치)를 마지막으로 알려 준 시각.
--                             주기 작업이 1분마다 제조사 기기 포트(ListBikes)로 모은다. 아직 받은 적이 없으면 NULL.
--                             bikes의 열마다 쓰는 모듈이 정해져 있다:
--                               battery_percent, map_x, map_y, status_reported_at  탐색 모듈 (상태 수집)
--                               suspended, suspended_reason/at/by                  운영 모듈 (이용 중지·재개)
--   login_failures            로그인 시도 제한. 같은 학번·교번으로 15분 안에 5번 틀리면 15분 동안
--   login_locks               맞는 비밀번호로도 로그인할 수 없다. 교내 와이파이는 주소를 함께 쓰므로
--                             주소가 아니라 입력한 학번·교번으로 센다 (validation-report.md 민감점).
--                             없는 학번도 같게 센다 (있는 학번인지 알려 주지 않는다).
--
-- 개인정보: 두 표는 입력한 학번·교번을 갖는다. 이름은 없고, 계정 모듈만 읽고 쓴다.
-- 실패는 15분, 잠금은 끝날 때까지만 의미가 있어 그 뒤에는 로그인 처리 때 지운다(오래 두지 않는다).
-- 성공하면 그 학번의 실패를 지운다. 감사 기록에는 학번이 아니라 사람 번호(people.id)만 남긴다.
--
-- 시각 값은 앱이 시계 포트에서 얻어 넣는다. DB의 now()를 쓰지 않는다.

ALTER TABLE bikes
    ADD COLUMN status_reported_at timestamptz;

CREATE TABLE login_failures (
    id        bigserial   PRIMARY KEY,
    login_id  text        NOT NULL,  -- 입력한 학번·교번 (없는 번호도)
    failed_at timestamptz NOT NULL
);
CREATE INDEX login_failures_login ON login_failures (login_id, failed_at);
CREATE INDEX login_failures_at ON login_failures (failed_at);  -- 15분 지난 실패를 지울 때

CREATE TABLE login_locks (
    login_id     text PRIMARY KEY,         -- 입력한 학번·교번
    locked_until timestamptz NOT NULL      -- 이 시각부터 다시 로그인할 수 있다
);
CREATE INDEX login_locks_until ON login_locks (locked_until);
