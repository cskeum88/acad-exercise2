import { expect, test, type Page } from "@playwright/test";
import { USERS, advanceClock, giveBack, login, mapMarker, menuItem, mockUnlock, receiptValue, resetClock, screenNamed, screens } from "./helpers";

// 8-3 자전거 상세(F04)와 이용 중 요금(F10). 요금은 모두 서버의 요금 규칙으로 보여 준다.
// 계정·자전거: 학생 G, B004(도서관 2)를 타고 추가 요금까지 낸다. 서버 시계를 옮기고 끝나면 되돌린다.
const user = USERS.studentG;
const bikeId = "B004";
type Rule = { version: number; baseMinutes: number; baseKrw: number; unitMinutes: number; unitKrw: number; maxKrw: number; holdMinutes: number };

const card = (page: Page) => page.locator(".find .card");
const fares = (page: Page) => page.getByRole("group", { name: "예상 요금" });
const nextFare = (page: Page) => page.locator(".next-fare");

test.afterEach(async ({ page }) => {
  await resetClock(page);
});

test("자전거를 고르면 배터리·거리 안내·예상 요금이 지금 규칙대로 나오고, 규칙이 바뀌거나 못 받으면 옛 금액을 보이지 않는다", async ({ page }, testInfo) => {
  const shot = screens(page, testInfo);
  await login(page, user);
  await mapMarker(page, bikeId).click();
  await expect(card(page)).toContainText(/배터리\d+%/);
  await expect(card(page)).toContainText("내 위치를 켜면 이 자전거까지의 거리를 볼 수 있어요.");
  await expect(fares(page).locator("dl > div")).toHaveText(["30분까지1,000원", "1시간1,900원", "2시간3,700원", "최대20,000원"]);
  await expect(card(page)).toContainText("30분 요금 1,000원을 먼저 내요. 30분이 넘으면 10분마다 300원이 붙어요. 결제 후 5분 동안 이 자전거를 잡아 둡니다.");
  await shot("bike-detail");

  // 운영자가 규칙을 바꾼 뒤 다른 자전거를 고르면 새 금액이 나온다.
  const rule = (await (await page.request.get("/api/v1/fee-rule")).json()) as Rule;
  const changed: Rule = { ...rule, baseMinutes: 20, baseKrw: 800, unitMinutes: 15, unitKrw: 500, maxKrw: 9000, holdMinutes: 7 };
  await page.route("**/api/v1/fee-rule", (route) => route.fulfill({ json: changed }));
  await mapMarker(page, "B003").click();
  await expect(fares(page).locator("dl > div")).toHaveText(["20분까지800원", "1시간2,300원", "2시간4,300원", "최대9,000원"]);
  await expect(card(page)).toContainText("결제 후 7분 동안 이 자전거를 잡아 둡니다.");
  await expect(card(page)).not.toContainText("1,000원");

  // 규칙을 받지 못하면 금액을 아예 보이지 않는다. 예약은 할 수 있다.
  await page.unroute("**/api/v1/fee-rule");
  await page.route("**/api/v1/fee-rule", (route) => route.abort());
  await mapMarker(page, bikeId).click();
  await expect(card(page)).toContainText("지금은 요금을 불러오지 못했어요.");
  await expect(fares(page)).toHaveCount(0);
  await expect(card(page)).not.toContainText(/\d원/);
  await expect(page.getByRole("button", { name: "예약하고 결제하기" })).toBeEnabled();
});

test("타는 동안 기본 시간 → 다음 요금 → 최대 요금을 알리고, 휴대폰과 서버의 시계가 어긋나면 남은 시간을 말하지 않는다", async ({ page }, testInfo) => {
  const shot = screens(page, testInfo);
  await login(page, user);
  await mapMarker(page, bikeId).click();
  await page.getByRole("button", { name: "예약하고 결제하기" }).click();
  await page.getByRole("button", { name: "카드 인증하고 결제" }).click();
  await mockUnlock(page).click();
  await expect(giveBack(page)).toBeVisible();
  const rule = page.getByText("30분이 넘으면 10분마다 300원이 붙어요. 아무리 오래 타도 20,000원까지만 받아요.");
  await expect(rule).toBeVisible();

  // 기본 시간이 1초씩 줄어든다.
  await expect(nextFare(page)).toHaveText(/^기본 30분이 (30:00|29:5\d) 남았어요\.$/);
  const before = await nextFare(page).textContent();
  await expect(nextFare(page)).not.toHaveText(before ?? "");
  await shot("ride-base");

  // 서버 시계만 35분 앞으로: 지금 요금은 1,300원인데 휴대폰 시계로는 1,000원이라 규칙만 보인다.
  const serverNow = Date.parse(await advanceClock(page, 35));
  await expect(page.locator(".ride .mid")).toHaveText("1,300원");
  await expect(nextFare(page)).toBeHidden();
  await expect(rule).toBeVisible();

  // 휴대폰 시계도 같은 시각이 되면 다음 요금까지 남은 시간과 금액이 나온다.
  await page.clock.setSystemTime(serverNow);
  await expect(nextFare(page)).toHaveText(/^[45]:\d{2} 뒤에 300원이 더 붙어요\.$/);
  await shot("ride-extra");

  // 11시간 넘게: 최대 요금. 서버가 알려 준 금액만으로 안다.
  await advanceClock(page, 640);
  await expect(page.locator(".ride .mid")).toHaveText("20,000원");
  await expect(nextFare(page)).toHaveText("최대 요금이에요. 더 타도 20,000원까지만 받아요.");
  await shot("ride-max");

  // 정리: 반납하고 남은 19,000원을 낸다.
  await giveBack(page).click();
  await expect(page.getByText("최대 요금 20,000원까지만 받아요")).toBeVisible({ timeout: 15_000 });
  await expect(receiptValue(page, "추가 요금")).toHaveText("19,000원");

  // 이용 내역의 같은 건에는 결제창이 없고 자전거 화면으로 보낸다.
  await menuItem(page, "이용 내역").click();
  const row = screenNamed(page, "이용 내역").getByRole("link").filter({ hasText: "추가 요금 있음" });
  await expect(row).toContainText("1,000원 결제 · 추가 요금 19,000원 남음");
  await row.click();
  const detail = screenNamed(page, "이용 자세히 보기");
  await expect(detail.getByText("30분을 넘겨 탄 추가 요금 19,000원을 내 주세요.")).toBeVisible();
  await expect(detail.getByRole("button", { name: "추가 요금 결제" })).toHaveCount(0);
  await shot("detail-due");
  await detail.getByRole("link", { name: "추가 요금 내러 가기" }).click();
  await page.getByRole("button", { name: "추가 요금 결제" }).click();
  await expect(page.getByText("반납 완료", { exact: true })).toBeVisible();
});
