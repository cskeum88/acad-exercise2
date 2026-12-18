import path from "node:path";
import { expect, type Page, type TestInfo } from "@playwright/test";
import { DEMO_PASSWORD } from "./env";

// 데모 계정 (internal/adapter/schoolauth/mock.go DemoUsers).
// 시험마다 다른 계정과 다른 자전거를 써서 서로 기대지 않는다.
export type DemoUser = { id: string; name: string };

export const USERS = {
  studentA: { id: "20260001", name: "학생 A" },
  studentB: { id: "20260002", name: "학생 B" },
  studentC: { id: "20260003", name: "학생 C" },
  studentD: { id: "20260004", name: "학생 D" },
  staffE: { id: "S2026001", name: "교직원 E" },
  // 로그인 시도 제한 시험(login-limit.spec.ts)이 일부러 15분 동안 잠근다. 다른 시험에서 쓰지 않는다.
  studentF: { id: "20260005", name: "학생 F" },
  // 8-3 화면 시험(consent, credits, fare-detail, fault, history)만 쓴다. consent.spec 이 처음으로 로그인해 동의한다.
  studentG: { id: "20260006", name: "학생 G" },
} satisfies Record<string, DemoUser>;

// 앱 첫 화면에서 모의 학교 로그인 화면으로 간다.
export async function openSchoolLogin(page: Page) {
  await page.goto("/");
  await page.getByRole("link", { name: "학교 계정으로 로그인" }).click();
  await expect(page).toHaveURL(/\/dev\/schoolauth\/login/);
  await expect(page.getByRole("heading", { name: "학교 계정으로 로그인" })).toBeVisible();
}

export async function submitSchoolLogin(page: Page, userId: string, password: string) {
  await page.getByLabel("학번·교번").fill(userId);
  await page.getByLabel("비밀번호", { exact: true }).fill(password);
  await page.getByRole("button", { name: "로그인", exact: true }).click();
}

// 로그인해서 지도 화면까지 간다.
export async function login(page: Page, user: DemoUser) {
  await openSchoolLogin(page);
  await submitSchoolLogin(page, user.id, DEMO_PASSWORD);
  await expectHome(page, user);
}

// 처음 로그인한 사람에게는 지도 대신 약관 동의 카드가 나온다. 그러면 모두 동의하고 지도까지 간다.
export async function expectHome(page: Page, user: DemoUser) {
  await expectSignedIn(page, user);
  await expect(campusMap(page).or(consentCard(page))).toBeVisible();
  if (await consentCard(page).isVisible()) await agreeToAll(page);
  await expect(campusMap(page)).toBeVisible();
}

export async function expectSignedIn(page: Page, user: DemoUser) {
  await expect(page.getByRole("button", { name: "로그아웃" })).toBeVisible();
  await expect(page.getByText(user.name, { exact: true })).toBeVisible();
}

export const consentCard = (page: Page) => page.getByRole("group", { name: "약관 동의" });

export async function agreeToAll(page: Page) {
  await consentCard(page).getByRole("checkbox", { name: "모두 동의" }).check();
  await consentCard(page).getByRole("button", { name: "동의하고 시작하기" }).click();
}

// 아래 메뉴의 항목과, 메뉴가 여는 화면(제목이 이름인 구역). 자전거 화면은 다른 화면을 보는 동안 숨어 있을 뿐이라
// 글자를 찾을 때는 이 구역 안에서 찾는다.
export const menuItem = (page: Page, name: "자전거" | "이용 내역" | "적립금" | "약관") =>
  page.getByRole("navigation", { name: "메뉴" }).getByRole("link", { name, exact: true });
export const screenNamed = (page: Page, name: string) => page.getByRole("region", { name, exact: true });

// 예약 → 카드 결제 → 예약됨. 로그인해서 지도가 보이는 화면에서 부른다.
export async function reserveAndPay(page: Page, bikeId: string) {
  await bikeListRow(page, bikeId).click();
  await page.getByRole("button", { name: "예약하고 결제하기" }).click();
  await page.getByRole("button", { name: "카드 인증하고 결제" }).click();
  await expect(page.getByText("예약됨", { exact: true })).toBeVisible();
}

export const mockUnlock = (page: Page) => page.getByRole("button", { name: "모의: 카메라 없이 잠금 풀기" });
export const giveBack = (page: Page) => page.getByRole("button", { name: "반납하기 (모의: 자물쇠 잠그기)" });

export const campusMap = (page: Page) => page.getByRole("img", { name: /가상 캠퍼스 지도/ });

// 지도 위 자전거 표시. 표시 버튼은 지도 그림(.map) 안에만 있다.
// aria-label 은 "도서관 2 B004, 배터리 64%" 꼴이다.
export const mapMarker = (page: Page, bikeId: string) =>
  page.locator(".map").getByRole("button", { name: new RegExp(`\\b${bikeId},`) });

// 지도 아래 자전거 목록의 줄.
export const bikeListRow = (page: Page, bikeId: string) =>
  page.getByRole("list").getByRole("button", { name: new RegExp(`\\b${bikeId}\\b`) });

// 진행 단계 표시에서 지금 단계가 label 인지.
export async function expectStep(page: Page, label: string) {
  const step = page
    .getByRole("list", { name: "진행 단계" })
    .getByRole("listitem")
    .filter({ hasText: new RegExp(`^${label}$`) });
  await expect(step).toHaveClass(/\bnow\b/);
}

// 윗줄의 적립금 잔액. 예: toHaveText("적립금 1,000원")
export const creditBalance = (page: Page) => page.locator(".topbar .credit");

// 오류가 아닌 알림 (적립·예약 결과·만료, role="status"). 오류는 getByRole("alert").
export const notice = (page: Page) => page.getByRole("status");

// 예약 취소를 한 번 더 묻는 묶음 (창이 아니라 카드 안에 나온다).
export const cancelConfirm = (page: Page) => page.getByRole("group", { name: "예약을 취소할까요?" });

// 영수증 한 줄의 값. 예: receiptValue(page, "요금") → "1,000원"
export const receiptValue = (page: Page, label: string) =>
  page
    .locator(".row")
    .filter({ has: page.getByText(label, { exact: true }) })
    .locator("span")
    .last();

// 개발 전용 시계 (서버를 DEV_CLOCK_ADJUSTABLE=true 로 띄운다, playwright.config.ts).
// 서버의 모든 시각(이용 시간, 모의 제조사의 잠근 시각, 주기 작업)이 함께 움직인다. 화면(브라우저)의 시계는 그대로다.
// 돌려주는 값은 옮긴 뒤의 서버 시각(RFC 3339).
export async function advanceClock(page: Page, minutes: number): Promise<string> {
  const res = await page.request.post("/dev/clock/advance", { data: { minutes } });
  expect(res.status()).toBe(200);
  const body = (await res.json()) as { now: string };
  return body.now;
}

// 옮긴 시계를 실제 시각으로 되돌린다. 시계를 옮긴 시험은 afterEach 에서 부른다.
export async function resetClock(page: Page) {
  const res = await page.request.post("/dev/clock/reset");
  expect(res.status()).toBe(200);
}

// 한국 시각 "12월 14일 09:48" (화면의 koreanDateTime 과 같은 규칙: 분 아래는 버린다).
export function koreanDateTime(ms: number): string {
  const d = new Date(Math.floor(ms / 60_000) * 60_000 + 9 * 3_600_000);
  const hh = String(d.getUTCHours()).padStart(2, "0");
  const mm = String(d.getUTCMinutes()).padStart(2, "0");
  return `${d.getUTCMonth() + 1}월 ${d.getUTCDate()}일 ${hh}:${mm}`;
}

// 주요 화면을 test-results/screens/ 에 남기고 HTML 보고서에도 붙인다.
export function screens(page: Page, testInfo: TestInfo) {
  let n = 0;
  return async (name: string) => {
    n += 1;
    const file = path.join(testInfo.project.outputDir, "screens", `${String(n).padStart(2, "0")}-${name}.png`);
    await page.screenshot({ path: file, fullPage: true });
    await testInfo.attach(name, { path: file, contentType: "image/png" });
  };
}
