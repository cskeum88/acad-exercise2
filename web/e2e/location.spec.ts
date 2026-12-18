import { expect, test, type Page } from "@playwright/test";
import campusMap from "../src/campus/campus-map.json" with { type: "json" };
import { USERS, bikeListRow, campusMap as mapPicture, login, mapMarker, screens } from "./helpers";

// 내 위치와 거리 (7단계, F02·F05). 예약은 하지 않는다. 가상 지도의 기준점(정문·공학관)에 서 있는 것으로 브라우저 위치를 흉내 낸다.
const user = USERS.studentA;
const place = (name: string) => {
  const r = campusMap.reference.find((p) => p.name === name);
  if (!r) throw new Error(`기준점이 없습니다: ${name}`);
  return { latitude: r.lat, longitude: r.lng, accuracy: 8 };
};
const me = (page: Page) => page.getByRole("img", { name: "내 위치" });
const askPlace = (page: Page) => page.getByRole("button", { name: "내 위치로 거리 보기" });
const farText = /직선으로 약 \d+m 떨어져 있어요\. 걸어서 \d+분쯤/;

test.describe("위치를 허용한 사람", () => {
  test.use({ permissions: ["geolocation"], geolocation: place("정문") });

  test("내 위치와 거리가 보이고, 400m 넘게 먼 자전거는 예약이 풀릴 수 있다고 알리며, 위치는 서버로 가지 않는다", async ({ page, context }, testInfo) => {
    const shot = screens(page, testInfo);
    const sent: string[] = [];
    page.on("request", (r) => sent.push(`${r.method()} ${r.url()} ${JSON.stringify(r.headers())} ${r.postData() ?? ""}`));

    await login(page, user);
    await expect(me(page)).toBeVisible();
    await expect(page.getByText("서버로 보내지 않아요")).toBeVisible();

    // 가까운 순서: 정문 자전거가 맨 위, 거리가 함께 보인다
    const rows = page.locator(".bike-list .bike-row");
    await expect(rows.first()).toContainText("정문");
    await expect(rows.first()).toContainText(/약 \d+m · 배터리/);
    await shot("my-place");

    // 먼 자전거: 경고가 보이지만 예약은 막지 않는다
    await mapMarker(page, "B008").click();
    await expect(page.getByText(farText)).toBeVisible();
    await expect(page.getByRole("button", { name: "예약하고 결제하기" })).toBeEnabled();
    await shot("too-far");

    // 공학관으로 걸어가면 같은 자전거의 경고가 사라진다
    await context.setGeolocation(place("공학관"));
    await expect(page.getByText(farText)).toBeHidden();
    await expect(page.locator(".card .row").filter({ hasText: "여기서 거리" })).toContainText(/약 \d{2}m/);

    // 위치 끄기: 점과 거리가 사라진다
    await page.getByRole("button", { name: "다른 자전거 고르기" }).click();
    await page.getByRole("button", { name: "위치 끄기" }).click();
    await expect(me(page)).toBeHidden();
    await expect(bikeListRow(page, "B008")).not.toContainText("약");

    // 이 화면이 보낸 모든 요청에 위경도가 없다 (소수점 아래 3자리까지 본다)
    expect(sent.length).toBeGreaterThan(5);
    const digits = campusMap.reference.flatMap((r) => [r.lat.toFixed(7).slice(0, 6), r.lng.toFixed(7).slice(0, 7)]);
    expect(sent.filter((s) => digits.some((d) => s.includes(d)))).toEqual([]);
  });
});

test.describe("캠퍼스 밖에 있는 사람", () => {
  test.use({ permissions: ["geolocation"], geolocation: { latitude: 35.1, longitude: 129.0, accuracy: 10 } });

  test("지도 밖이라고 알리고, 가상 지도에서는 정문에 있는 것으로 시험해 볼 수 있다", async ({ page }) => {
    await login(page, user);
    await expect(page.getByText("지금 캠퍼스 지도 밖에 있어요.")).toBeVisible();
    await expect(me(page)).toBeHidden();
    await page.getByRole("button", { name: "모의: 정문에 있는 것으로 보기" }).click();
    await expect(me(page)).toBeVisible();
    await expect(page.locator(".bike-list .bike-row").first()).toContainText("정문");
  });
});

test.describe("위치를 거절한 사람", () => {
  test.use({ permissions: [] });

  test("까닭을 알려 주고, 위치 없이도 자전거를 고를 수 있다", async ({ page }) => {
    await login(page, user);
    await expect(mapPicture(page)).toBeVisible();
    await expect(me(page)).toBeHidden();
    await askPlace(page).click();
    await expect(page.getByText(/위치 권한이 꺼져 있어요/)).toBeVisible();
    await expect(askPlace(page)).toBeEnabled();
    await mapMarker(page, "B001").click();
    await expect(page.getByRole("button", { name: "예약하고 결제하기" })).toBeEnabled();
    await expect(page.getByText("여기서 거리")).toBeHidden();
  });
});

test.describe("지도 밖에 있는 자전거", () => {
  const bikeId = "B009"; // 기숙사 1. 자리를 옮겼다가 되돌린다
  const move = async (page: Page, at: { mapX: number; mapY: number }) =>
    expect((await page.request.post(`/dev/vendor/bikes/${bikeId}/position`, { data: at })).status()).toBe(204);
  test.afterEach(async ({ page }) => move(page, { mapX: 700, mapY: 470 }));

  test("지도 가장자리에 표시하고, 고르면 지도 밖에 있다고 알린다", async ({ page }) => {
    const outside = page.getByText("이 자전거는 캠퍼스 지도 밖에 있어요.");
    await login(page, user);
    await mapMarker(page, bikeId).click();
    await expect(page.locator(".card .sub")).toHaveText(bikeId);
    await expect(outside).toBeHidden();

    await move(page, { mapX: 1500, mapY: 470 }); // 2초마다 모으는 상태에 잡히면 화면이 바뀐다
    await expect(outside).toBeVisible();
    const map = await page.locator(".map").boundingBox();
    const marker = await mapMarker(page, bikeId).boundingBox();
    if (!map || !marker) throw new Error("지도나 표시가 화면에 없습니다");
    expect(marker.x + marker.width).toBeLessThanOrEqual(map.x + map.width);
    expect(marker.x).toBeGreaterThan(map.x + map.width / 2);
  });
});
