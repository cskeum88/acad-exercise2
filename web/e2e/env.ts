// 화면 시험(Playwright) 전용 값. playwright.config.ts 와 시험 코드가 함께 쓴다.
// 시험 서버는 개발 서버(8080)와 다른 포트, 다른 DB(campus_e2e)로 따로 뜬다.
// `make e2e` 가 매번 campus_e2e 를 지우고 새로 만들어 지난 이용 건이 남지 않는다.

// 포트는 E2E_PORT·E2E_ADMIN_PORT 로 바꿀 수 있다 (여러 복사본에서 동시에 돌릴 때).
export const LISTEN_ADDR = `127.0.0.1:${process.env.E2E_PORT || "18080"}`;
export const BASE_URL = `http://${LISTEN_ADDR}`;

export const DATABASE_URL =
  process.env.E2E_DATABASE_URL || "postgres://campus:campus-dev-only@127.0.0.1:55432/campus_e2e?sslmode=disable";

// 모의 학교 로그인의 데모 비밀번호. 시험 서버에만 쓰는 값이라 개발 서버의 값과 일부러 다르다.
export const DEMO_PASSWORD = process.env.E2E_DEMO_PASSWORD || "e2e-only-pass-7341";

// 관리자 리스너. 같은 실행 파일이 공개 리스너와 따로 띄운다 (architecture.md 4장 조정 1).
// 허용 목록은 이 PC(127.0.0.1, ::1)만. 시험 브라우저는 127.0.0.1 로 붙는다.
export const ADMIN_LISTEN_ADDR = `127.0.0.1:${process.env.E2E_ADMIN_PORT || "18081"}`;
export const ADMIN_BASE_URL = `http://${ADMIN_LISTEN_ADDR}`;
export const ADMIN_ALLOW_CIDRS = "127.0.0.1/32,::1/128";

// 개발·시험 때만 서버가 넣어 두는 데모 관리자. 비밀번호는 DEMO_PASSWORD 와 같고,
// 빈 DB 에서는 인증 앱이 아직 등록되지 않았다.
export const ADMIN = { id: "admin", name: "데모 관리자" };
