import { expect, type Page } from "@playwright/test";
import { ADMIN, DEMO_PASSWORD } from "./env";
import { nextStep, stepAt, totp } from "./totp";

// 관리자 로그인. 인증 앱은 빈 DB 에서 한 번만 등록하므로, 등록한 시험(admin.spec)이 비밀값을 여기에 맡기고
// 뒤에 도는 시험(desk.spec)이 이어서 쓴다. 시험을 도는 프로그램의 메모리에만 있고 파일로 남기지 않는다.
// 혼자 돌린 시험은 스스로 등록한다.
let secret = "";
let lastStep = 0;

export function rememberOtp(usedSecret: string, usedStep: number) {
  secret = usedSecret;
  lastStep = usedStep;
}

export const loginForm = (page: Page) => page.getByRole("form", { name: "관리자 로그인" });

export async function submitAdminLogin(page: Page, otp: string) {
  const form = loginForm(page);
  await form.getByLabel("관리자 ID").fill(ADMIN.id);
  await form.getByLabel("비밀번호", { exact: true }).fill(DEMO_PASSWORD);
  await form.getByLabel("인증 앱 6자리").fill(otp);
  await form.getByRole("button", { name: "로그인", exact: true }).click();
}

// 로그인해서 자전거 현황까지 간다.
export async function adminLogin(page: Page) {
  await page.goto("/");
  if (secret) {
    // 앞의 로그인이 다음 단계(t+1)의 번호까지 썼으면, 그 단계가 될 때까지 기다린다. 서버는 t+2 를 받지 않는다.
    await expect.poll(() => stepAt(), { timeout: 35_000, intervals: [500] }).toBeGreaterThanOrEqual(lastStep);
    lastStep = nextStep(lastStep);
    await submitAdminLogin(page, totp(secret, lastStep));
  } else {
    await submitAdminLogin(page, "");
    const key = page.getByLabel("직접 넣는 키");
    await expect(key, "인증 앱을 등록한 시험(admin.spec)이 실패해 비밀값을 모른다. 그 시험부터 고친다").toBeVisible();
    secret = await key.inputValue();
    lastStep = stepAt();
    await page.getByLabel("인증 앱에 나온 6자리").fill(totp(secret, lastStep));
    await page.getByRole("button", { name: "등록하고 시작하기" }).click();
  }
  await expect(page.getByRole("button", { name: "로그아웃" })).toBeVisible();
}
