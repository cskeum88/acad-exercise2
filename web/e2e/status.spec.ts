import { expect, test, type Page } from "@playwright/test";
import { USERS, bikeListRow, login, mapMarker, screens } from "./helpers";

// 5단계 상태 수집 (F33): 제조사의 배터리 변화가 지도에 몇 초 안에 보인다.
// 시험 서버는 2초마다 제조사에서 상태를 모으고(playwright.config.ts STATUS_COLLECT_INTERVAL),
// 화면은 3초마다 목록을 다시 받는다. 배터리는 모의 제조사 경로로 바꾼다 (이용자 API 가 아니다).
// 자전거: B009(기숙사 1). extra-fare.spec 이 B009 를 47분 타서(시계를 앞당김) 배터리가 줄어 있을 수 있다.
// 그래서 시작 값을 지도에서 읽고, 끝나면 그 값으로 되돌린다 (시험 순서와 상관없이 돈다).
const user = USERS.studentA; // 지도만 본다. 예약하지 않는다
const bike = { id: "B009", name: "기숙사 1" };

const setBattery = (page: Page, percent: number) =>
  page.request.post(`/dev/vendor/bikes/${bike.id}/battery`, { data: { percent } });

const markerName = (percent: number) => `${bike.name} ${bike.id}, 배터리 ${percent}%`;

// 지금 지도에 보이는 배터리 값
const shownBattery = async (page: Page) => {
  const m = /배터리 (\d+)%/.exec((await mapMarker(page, bike.id).getAttribute("aria-label")) ?? "");
  expect(m, "지도 표시에 배터리 값이 있어야 한다").not.toBeNull();
  return Number(m![1]);
};

test("모의 제조사에서 배터리를 바꾸면 몇 초 안에 지도와 목록에 새 배터리가 보인다", async ({ page }, testInfo) => {
  const shot = screens(page, testInfo);
  await login(page, user);
  const before = await shownBattery(page);
  expect(before).not.toBe(12);

  try {
    expect((await setBattery(page, 12)).status()).toBe(204);
    // 수집(2초) + 화면의 목록 요청(3초). 새로 고치지 않아도 바뀐다.
    await expect(mapMarker(page, bike.id)).toHaveAccessibleName(markerName(12), { timeout: 10_000 });
    await expect(bikeListRow(page, bike.id)).toContainText("배터리 12%");

    // 골라 보면 자세히 보기에도 새 배터리가 나온다.
    await mapMarker(page, bike.id).click();
    await expect(page.locator(".card .battery")).toContainText("12%");
    await shot("battery-12");
    await page.getByRole("button", { name: "다른 자전거 고르기" }).click();

    // 모의 제조사도 0~100 밖의 값은 받지 않는다.
    expect((await setBattery(page, 101)).status()).toBe(400);
  } finally {
    expect((await setBattery(page, before)).status()).toBe(204);
  }
  await expect(mapMarker(page, bike.id)).toHaveAccessibleName(markerName(before), { timeout: 10_000 });
});
