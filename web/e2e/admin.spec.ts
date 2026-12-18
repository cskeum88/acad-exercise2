import { devices, expect, test, type Page } from "@playwright/test";
import { loginForm, rememberOtp, submitAdminLogin } from "./adminLogin";
import { ADMIN, BASE_URL } from "./env";
import { USERS, login, mapMarker, screens } from "./helpers";
import { nextStep, stepAt, totp, wrongCode } from "./totp";

// 관리자 화면 (6단계, F20·F21·F22). 책상 PC 크기의 관리자 리스너(127.0.0.1:18081)에서 돈다.
// 빈 DB 라 데모 관리자는 인증 앱을 아직 등록하지 않았다.
// 인증 앱 번호는 한 단계(30초)에 한 번만 쓸 수 있어서, 로그인이 여러 번 필요한 흐름을 시험 하나로 잇는다.
const bikeId = "B005"; // 학생회관 1: 다른 시험이 예약하지 않는 자전거
const bikeName = "학생회관 1";
const viewer = USERS.studentA; // 예약은 하지 않고 지도만 본다

const row = (page: Page, id: string) => page.locator(`tr[data-bike="${id}"]`);
const cell = (page: Page, id: string, label: string) => row(page, id).locator(`td[data-label="${label}"]`);
const suspendedCount = (page: Page) => page.locator('.stat[data-status="suspended"] .stat-n');
const marker = (page: Page, label: string) => page.locator(".map").getByRole("button", { name: new RegExp(`\\b${bikeId}, ${label}, 배터리`) });

// 모의 제조사에서 자전거를 옮긴다 (공개 리스너의 개발 전용 경로). 2초마다 도는 상태 수집이 새 위치를 가져온다.
async function moveBike(page: Page, at: { mapX: number; mapY: number }) {
  const res = await page.request.post(`${BASE_URL}/dev/vendor/bikes/${bikeId}/position`, { data: at });
  expect(res.status()).toBe(204);
}

async function expectDashboard(page: Page) {
  await expect(page.getByRole("button", { name: "로그아웃" })).toBeVisible();
  await expect(page.getByText(ADMIN.name, { exact: true })).toBeVisible();
  await expect(page.getByRole("img", { name: /가상 캠퍼스 지도/ })).toBeVisible();
  await expect(page.locator("tr[data-bike]")).toHaveCount(10);
  await expect(page.getByText(/전체 10대 · \d{2}:\d{2}:\d{2} 기준/)).toBeVisible();
}

test("관리자: 인증 앱을 등록하고, 다시 로그인하고, 자전거를 이용 중지·재개하면 이용자 지도에 5초 안에 반영된다", async ({ page, browser }, testInfo) => {
  test.setTimeout(120_000);
  const shot = screens(page, testInfo);
  let secret = "";
  let lastStep = 0;
  let suspendedBefore = 0; // 이미 이용 중지된 자전거 수 (먼저 도는 refund.spec 이 한 대를 자동 이용 중지로 남긴다)

  await test.step("처음 로그인: 비밀번호가 맞으면 인증 앱 등록 화면(QR, 직접 넣는 키)이 나온다", async () => {
    await page.goto("/");
    await expect(loginForm(page)).toBeVisible();
    await shot("admin-login");

    await submitAdminLogin(page, "");
    await expect(page.getByRole("heading", { name: "인증 앱 등록" })).toBeVisible();
    await expect(page.getByRole("img", { name: "인증 앱 등록 QR 코드" })).toBeVisible();
    await expect(page.getByText("휴대폰 인증 앱(Google Authenticator 등)으로 QR을 찍고 앱에 나온 6자리를 넣으세요.")).toBeVisible();
    secret = await page.getByLabel("직접 넣는 키").inputValue();
    expect(secret).toMatch(/^[A-Z2-7]{16,}=*$/);
    await shot("admin-enroll");
  });

  await test.step("앱에 나온 6자리로 등록을 마치면 바로 현황 화면이 열린다", async () => {
    lastStep = stepAt();
    await page.getByLabel("인증 앱에 나온 6자리").fill(totp(secret, lastStep));
    await page.getByRole("button", { name: "등록하고 시작하기" }).click();
    await expectDashboard(page);
    expect((await page.request.get("/admin/api/v1/me")).status()).toBe(200);
    await shot("admin-dashboard");
  });

  await test.step("로그아웃하면 로그인 화면으로 돌아가고 세션이 없어진다", async () => {
    await page.getByRole("button", { name: "로그아웃" }).click();
    await expect(loginForm(page)).toBeVisible();
    await expect(page.getByRole("status")).toHaveText("로그아웃했어요.");
    expect((await page.request.get("/admin/api/v1/me")).status()).toBe(401);
  });

  await test.step("틀린 인증 앱 번호는 거절되고 무엇이 틀렸는지 알려 주지 않는다", async () => {
    await submitAdminLogin(page, wrongCode(secret));
    await expect(loginForm(page).getByRole("alert")).toHaveText("관리자 ID, 비밀번호, 인증 앱 번호 중 맞지 않는 것이 있어요. 다시 확인해 주세요.");
    await expect(loginForm(page).getByLabel("인증 앱 6자리")).toHaveValue("");
    expect((await page.request.get("/admin/api/v1/me")).status()).toBe(401);
  });

  await test.step("비밀번호와 다음 단계의 번호로 다시 로그인한다", async () => {
    lastStep = nextStep(lastStep);
    await submitAdminLogin(page, totp(secret, lastStep));
    await expectDashboard(page);
    rememberOtp(secret, lastStep); // 뒤에 도는 desk.spec 이 같은 인증 앱으로 로그인한다
  });

  // 이용자는 쿠키를 따로 갖는 휴대폰 화면(공개 리스너 18080)에서 지도를 본다.
  const { defaultBrowserType: _ignored, ...phone } = devices["Pixel 7"];
  const userContext = await browser.newContext({ ...phone, baseURL: BASE_URL, locale: "ko-KR", timezoneId: "Asia/Seoul" });
  try {
    const userPage = await userContext.newPage();
    const userShot = screens(userPage, testInfo);
    await login(userPage, viewer);
    await expect(mapMarker(userPage, bikeId)).toBeVisible();

    await test.step("사유 없이 이용 중지하면 그 자리에서 사유를 달라고 한다", async () => {
      await expect(cell(page, bikeId, "상태")).toHaveText("이용 가능");
      suspendedBefore = Number(await suspendedCount(page).textContent());
      await page.getByRole("button", { name: `${bikeId} 이용 중지`, exact: true }).click();
      const form = page.getByRole("form", { name: `${bikeId} ${bikeName} 이용 중지` });
      await expect(form).toBeVisible();
      await form.getByRole("button", { name: "이용 중지하기" }).click();
      await expect(form.getByRole("alert")).toHaveText("사유를 적어 주세요.");
      await form.getByLabel(`${bikeId} ${bikeName} 이용 중지 사유`).fill("e2e 시험: 앞바퀴 펑크 점검");
      await shot("admin-suspend-form");
      await form.getByRole("button", { name: "이용 중지하기" }).click();
      await expect(form).toBeHidden();
    });

    await test.step("이용 중지: 표·요약·지도에 이용 중지로 나오고 사유·관리자가 남는다", async () => {
      await expect(cell(page, bikeId, "상태")).toHaveText("이용 중지");
      await expect(cell(page, bikeId, "이용 중지")).toContainText(`e2e 시험: 앞바퀴 펑크 점검 · ${ADMIN.id} · `);
      await expect(suspendedCount(page)).toHaveText(String(suspendedBefore + 1));
      await expect(page.locator(".map").getByRole("button", { name: new RegExp(`\\b${bikeId}, 이용 중지,`) })).toBeVisible();
      await expect(page.getByRole("status")).toContainText(`${bikeId} ${bikeName}: 이용 중지했어요`);
      await shot("admin-suspended");
    });

    await test.step("이용자 지도에서는 5초 안에 사라진다", async () => {
      await expect(mapMarker(userPage, bikeId)).toHaveCount(0, { timeout: 5_000 });
      await userShot("user-map-without-suspended-bike");
    });

    await test.step("이용 재개하면 이용 가능으로 돌아오고 이용자 지도에 5초 안에 다시 나온다", async () => {
      await page.getByRole("button", { name: `${bikeId} 이용 재개`, exact: true }).click();
      const form = page.getByRole("form", { name: `${bikeId} ${bikeName} 이용 재개` });
      await form.getByLabel(`${bikeId} ${bikeName} 이용 재개 사유`).fill("e2e 시험: 수리 끝");
      await form.getByRole("button", { name: "이용 재개하기" }).click();
      await expect(cell(page, bikeId, "상태")).toHaveText("이용 가능");
      await expect(suspendedCount(page)).toHaveText(String(suspendedBefore));
      await expect(mapMarker(userPage, bikeId)).toBeVisible({ timeout: 5_000 });
    });
  } finally {
    await userContext.close();
  }

  await test.step("자전거가 캠퍼스 밖에 있으면 표·요약·지도에 나오고, 돌아오면 사라진다 (상태별 개수는 그대로)", async () => {
    const counts = page.locator(".stat .stat-n");
    const before = await counts.allTextContents();
    const chip = cell(page, bikeId, "상태").getByText("캠퍼스 밖", { exact: true });
    await expect(marker(page, "이용 가능")).toBeVisible();
    await expect(page.getByText("캠퍼스 밖")).toHaveCount(0);

    const { bikes } = (await (await page.request.get("/admin/api/v1/bikes")).json()) as { bikes: { id: string; mapX: number; mapY: number }[] };
    const { mapX, mapY } = bikes.find((b) => b.id === bikeId)!;
    try {
      await moveBike(page, { mapX: -60, mapY });
      // 수집(2초) + 화면이 목록을 다시 받는 주기(5초)
      await expect(chip).toBeVisible();
      await expect(page.getByText("캠퍼스 밖 1대", { exact: true })).toBeVisible();
      await expect(marker(page, "이용 가능, 캠퍼스 밖")).toBeVisible();
      await expect(counts).toHaveText(before);
      await shot("admin-outside-campus");
    } finally {
      await moveBike(page, { mapX, mapY });
    }
    await expect(page.getByText("캠퍼스 밖")).toHaveCount(0);
    await expect(marker(page, "이용 가능")).toBeVisible();
  });

  await test.step("세션이 끊기면(30분 미사용과 같은 401) 다음 새로 고침에서 로그인 화면으로 돌아가 알려 준다", async () => {
    // 30분을 기다리는 대신 쿠키를 지워 서버가 UNAUTHENTICATED 를 돌려주게 한다. 화면은 5초마다 목록을 다시 받는다.
    await page.context().clearCookies();
    await expect(loginForm(page)).toBeVisible({ timeout: 7_000 });
    await expect(loginForm(page).getByRole("alert")).toHaveText("30분 동안 쓰지 않아 로그아웃됐어요. 다시 로그인해 주세요.");
    await shot("admin-idle-logout");
  });
});
