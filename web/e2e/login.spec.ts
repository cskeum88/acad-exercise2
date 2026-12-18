import { expect, test } from "@playwright/test";
import { DEMO_PASSWORD } from "./env";
import { USERS, campusMap, expectHome, openSchoolLogin, submitSchoolLogin } from "./helpers";

const user = USERS.studentA;

test("틀린 비밀번호는 학교 로그인 화면에서 거절되고, 맞는 비밀번호로 지도에 들어가며, 로그아웃하면 로그인 화면으로 돌아간다", async ({ page }) => {
  await openSchoolLogin(page);

  // 틀린 비밀번호: 학교 화면에 남아 오류를 보이고, 로그인되지 않는다.
  await submitSchoolLogin(page, user.id, `wrong-${DEMO_PASSWORD}`);
  await expect(page.getByRole("alert")).toHaveText("학번이나 비밀번호가 맞지 않아요.");
  await expect(page).toHaveURL(/\/dev\/schoolauth\/login/);
  await expect(page.getByLabel("학번·교번")).toHaveValue(user.id);
  expect((await page.request.get("/api/v1/me")).status()).toBe(401);

  // 맞는 비밀번호: 앱으로 돌아와 지도와 자전거가 보인다.
  await page.getByLabel("비밀번호", { exact: true }).fill(DEMO_PASSWORD);
  await page.getByRole("button", { name: "로그인", exact: true }).click();
  await expect(page).toHaveURL(/\/$/);
  await expectHome(page, user);
  await expect(page.getByText(/이용 가능한 자전거 [1-9]\d*대/)).toBeVisible();
  await expect(page.locator(".map").getByRole("button").first()).toBeVisible();
  await expect(page.getByRole("list").getByRole("button").first()).toBeVisible();

  const me = await page.request.get("/api/v1/me");
  expect(me.status()).toBe(200);
  expect(await me.json()).toMatchObject({ userId: user.id, name: user.name });

  // 로그아웃: 로그인 화면으로 돌아가고 세션이 없어진다.
  await page.getByRole("button", { name: "로그아웃" }).click();
  await expect(page.getByRole("link", { name: "학교 계정으로 로그인" })).toBeVisible();
  await expect(campusMap(page)).toBeHidden();
  expect((await page.request.get("/api/v1/me")).status()).toBe(401);

  // 새로 고쳐도 로그인 화면이다 (쿠키가 지워졌다).
  await page.reload();
  await expect(page.getByRole("link", { name: "학교 계정으로 로그인" })).toBeVisible();
});
