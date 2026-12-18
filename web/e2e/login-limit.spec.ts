import { expect, test, type Page } from "@playwright/test";
import { DEMO_PASSWORD } from "./env";
import { USERS, openSchoolLogin, screens, submitSchoolLogin } from "./helpers";

// 5단계 로그인 시도 제한: 같은 학번·교번으로 15분 안에 5번 틀리면 15분 동안 맞는 비밀번호로도
// 로그인할 수 없고, 모의 학교 화면이 다시 로그인할 수 있는 시각을 알려 준다.
// 학생 F 는 이 시험만 쓴다: 시험 서버가 떠 있는 동안 15분 잠긴다 (`make e2e` 는 매번 새 DB 로 시작한다).
const user = USERS.studentF;
const wrong = `wrong-${DEMO_PASSWORD}`;

const lockedText = /^로그인에 여러 번 실패해 이 학번·교번은 잠시 잠겼어요\. (\d{2}):(\d{2})부터 다시 로그인할 수 있어요\.$/;

// 학교 화면에 학번과 비밀번호를 내고, 그 응답의 HTTP 상태를 돌려준다.
async function submit(page: Page, password: string): Promise<number> {
  const response = page.waitForResponse(
    (r) => r.request().method() === "POST" && new URL(r.url()).pathname === "/dev/schoolauth/login",
  );
  await submitSchoolLogin(page, user.id, password);
  return (await response).status();
}

// "HH:MM" 이 지금(한국 시각)부터 몇 분 뒤인지. 화면은 초를 올림해 분까지 보인다.
function minutesFromNowInKorea(hh: string, mm: string): number {
  const now = new Date(Date.now() + 9 * 60 * 60 * 1000); // UTC 값으로 읽으면 한국 시각
  const nowMinutes = now.getUTCHours() * 60 + now.getUTCMinutes();
  return (Number(hh) * 60 + Number(mm) - nowMinutes + 24 * 60) % (24 * 60);
}

test("같은 학번으로 5번 틀리면 잠기고, 6번째는 맞는 비밀번호여도 다시 열리는 시각을 알려 주며 거절한다", async ({ page }, testInfo) => {
  const shot = screens(page, testInfo);
  await openSchoolLogin(page);

  for (let i = 1; i <= 4; i++) {
    expect(await submit(page, wrong), `${i}번째 틀림`).toBe(401);
    await expect(page.getByRole("alert")).toHaveText("학번이나 비밀번호가 맞지 않아요.");
  }

  // 5번째로 틀리면 잠기고, 그 자리에서 다시 열리는 시각을 알려 준다.
  expect(await submit(page, wrong)).toBe(429);
  await expect(page.getByRole("alert")).toHaveText(lockedText);

  // 6번째: 맞는 비밀번호여도 거절된다. 앱으로 돌아가지 않고 학교 화면에 남는다.
  expect(await submit(page, DEMO_PASSWORD)).toBe(429);
  await expect(page).toHaveURL(/\/dev\/schoolauth\/login/);
  const alert = page.getByRole("alert");
  await expect(alert).toHaveText(lockedText);
  const [, hh, mm] = lockedText.exec((await alert.textContent()) ?? "") ?? [];
  expect([15, 16]).toContain(minutesFromNowInKorea(hh, mm)); // 15분 뒤 (초를 올려 분으로)
  await expect(page.getByLabel("학번·교번")).toHaveValue(user.id);
  await shot("locked");

  expect((await page.request.get("/api/v1/me")).status()).toBe(401);
});
