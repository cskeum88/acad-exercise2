import { defineConfig, devices } from "@playwright/test";
import { ADMIN_ALLOW_CIDRS, ADMIN_BASE_URL, ADMIN_LISTEN_ADDR, BASE_URL, DATABASE_URL, DEMO_PASSWORD, LISTEN_ADDR } from "./e2e/env";

// 화면 시험: 실행 파일 하나(API + 내장 화면)를 모의 연동으로 띄우고 휴대폰 화면으로 흐름을 확인한다.
// 같은 실행 파일이 관리자 리스너(18081)도 띄우고, 관리자 화면은 책상 PC 크기로 확인한다 (e2e/admin.spec.ts, 그다음 e2e/desk.spec.ts).
// 빈 DB에서 시작해야 하므로 `make e2e` 로 돌린다 (화면·실행 파일 빌드 → campus_e2e 새로 만들기 → 이 시험).
// 브라우저는 설치된 Google Chrome 을 쓴다 (따로 내려받지 않음).
const ADMIN_SPECS = /\/(admin|desk)\.spec\.ts$/;

export default defineConfig({
  testDir: "./e2e",
  outputDir: "./test-results",
  workers: 1,
  fullyParallel: false,
  retries: 0,
  forbidOnly: !!process.env.CI,
  timeout: 60_000,
  // 화면은 1~3초마다 서버에 다시 묻는다 (rental.ts pollInterval). 그보다 넉넉히 기다린다.
  expect: { timeout: 10_000 },
  reporter: [["list"], ["html", { open: "never", outputFolder: "./playwright-report" }]],
  use: {
    baseURL: BASE_URL,
    locale: "ko-KR",
    timezoneId: "Asia/Seoul",
    trace: "retain-on-failure",
    screenshot: "only-on-failure",
  },
  projects: [
    {
      name: "phone-chrome",
      testIgnore: ADMIN_SPECS,
      use: { ...devices["Pixel 7"], channel: "chrome" },
    },
    {
      // 관리자 화면: 관리자 리스너에 붙는다. 이용자 쪽 확인은 시험 안에서 휴대폰 문맥을 따로 연다.
      name: "admin-desktop-chrome",
      testMatch: ADMIN_SPECS,
      use: { ...devices["Desktop Chrome"], channel: "chrome", baseURL: ADMIN_BASE_URL },
    },
  ],
  webServer: {
    command: "../bin/campusmobility",
    url: `${BASE_URL}/api/v1/bikes`,
    // 이미 떠 있는 서버는 다른 DB를 볼 수 있으니 재사용하지 않는다 (포트가 차 있으면 실패).
    reuseExistingServer: false,
    timeout: 30_000,
    env: {
      LISTEN_ADDR,
      PUBLIC_BASE_URL: BASE_URL,
      DATABASE_URL,
      ADAPTERS: "mock",
      // 관리자는 실제 인증 앱 확인(RFC 6238)으로 시험한다. 개발 서버 기본값은 모의(비밀번호만)이지만 운영은 실제만 쓰기 때문이다.
      ADAPTER_ADMINOTP: "real",
      // 화면 시험은 아무 시각에나 돈다(밤·주말 포함). 예약 운영 시간(평일 08~22시) 검사를 끈다.
      // 운영 시간 규칙 자체는 가짜 시계로 Go 시험이 확인한다 (OUTSIDE_HOURS).
      RESERVE_ANYTIME: "true",
      // 자전거 상태(배터리·위치)를 제조사에서 모으는 주기. 설계값은 1분이지만 화면 시험은 2초로 줄여
      // 모의 제조사의 배터리 변화가 몇 초 안에 지도에 보이는지 확인한다 (e2e/status.spec.ts).
      STATUS_COLLECT_INTERVAL: "2s",
      // 제조사와 PG가 응답하는지 확인하는 주기. 설계값은 20초지만 화면 시험은 1초로 줄여
      // 연결이 끊기거나 돌아온 것이 몇 초 안에 화면에 보이는지 확인한다 (e2e/outage.spec.ts).
      OUTAGE_CHECK_INTERVAL: "1s",
      // 47분 이용·3분 결제 마감을 기다리지 않으려고 서버 시계를 앞으로 옮긴다 (POST /dev/clock/advance, 개발 전용).
      // 옮긴 시험은 끝날 때 되돌린다 (POST /dev/clock/reset). 관리자 인증 앱 번호처럼 실제 시각을 쓰는 시험이 뒤에 돌기 때문이다.
      DEV_CLOCK_ADJUSTABLE: "true",
      DEMO_PASSWORD,
      // 서버는 web/ 에서 켜지므로 저장소의 요금 규칙 파일을 직접 가리킨다 (기본값 config/fee-rules.json 은 작업 폴더 기준).
      FEE_RULES_FILE: "../config/fee-rules.json",
      HOLIDAYS_FILE: "../config/holidays.json",
      LEGAL_DOCUMENTS_FILE: "../config/legal-documents.json",
      ADMIN_LISTEN_ADDR,
      ADMIN_ALLOW_CIDRS,
    },
  },
});
