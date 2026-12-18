import { expect, test } from "@playwright/test";
import { USERS, bikeListRow, login, mapMarker } from "./helpers";

const rider = USERS.studentD;
const watcher = USERS.staffE;
const bikeId = "B008"; // 공학관 2
const otherBikeId = "B010"; // 기숙사 2: 이 시험에서는 아무도 예약하지 않는다

test("한 사람이 예약한 자전거는 다른 사람의 지도와 목록에서 5초 안에 사라진다", async ({ page, browser }) => {
  // 두 번째 사람은 쿠키를 따로 갖는 다른 브라우저 문맥에서 로그인한다.
  const watcherContext = await browser.newContext();
  try {
    const watcherPage = await watcherContext.newPage();
    // 새 문맥도 설정의 휴대폰 화면을 그대로 쓴다.
    expect(watcherPage.viewportSize()).toEqual(page.viewportSize());

    await login(page, rider);
    await login(watcherPage, watcher);
    await expect(mapMarker(watcherPage, bikeId)).toBeVisible();
    await expect(bikeListRow(watcherPage, bikeId)).toBeVisible();

    // 예약 (결제 전에도 자전거는 잡힌다)
    await mapMarker(page, bikeId).click();
    await page.getByRole("button", { name: "예약하고 결제하기" }).click();
    await expect(page.getByRole("button", { name: "카드 인증하고 결제" })).toBeVisible();

    // 다른 사람의 화면은 3초마다 목록을 다시 받는다 → 5초 안에 사라진다.
    await expect(mapMarker(watcherPage, bikeId)).toHaveCount(0, { timeout: 5_000 });
    await expect(bikeListRow(watcherPage, bikeId)).toHaveCount(0, { timeout: 5_000 });
    await expect(mapMarker(watcherPage, otherBikeId)).toBeVisible();
    await expect(bikeListRow(watcherPage, otherBikeId)).toBeVisible();
  } finally {
    await watcherContext.close();
  }
});
