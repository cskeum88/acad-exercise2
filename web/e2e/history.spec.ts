import { expect, test, type Page } from "@playwright/test";
import {
  USERS,
  advanceClock,
  bikeListRow,
  cancelConfirm,
  creditBalance,
  giveBack,
  login,
  mapMarker,
  menuItem,
  mockUnlock,
  notice,
  receiptValue,
  reserveAndPay,
  resetClock,
  screenNamed,
  screens,
} from "./helpers";

// 8-3 이용 내역과 영수증(F12): 결제 취소된 건, 추가 요금까지 낸 건, 취소해서 적립된 건, 그리고 "더 보기".
// 계정·자전거: 학생 G(이 시험이 앞당긴 시계에서 취소하기를 되풀이하므로, 뒤의 시험은 이 계정으로 예약하지 않는다). B006(결제 취소), B008(47분 이용), B005(예약 취소).
// 결제 취소는 자전거 회사 연결이 끊겨 해제 요청이 닿지 않은 경우로 만든다: 이때는 자전거를 이용 중지하지 않아 뒤의 시험이 그대로 쓴다.
const user = USERS.studentG;
const refundBike = { id: "B006", name: "학생회관 2" };
const rideBike = { id: "B008", name: "공학관 2" };
const cancelBike = { id: "B005", name: "학생회관 1" };

const history = (page: Page) => screenNamed(page, "이용 내역");
const detail = (page: Page) => screenNamed(page, "이용 자세히 보기");
const row = (page: Page, text: string | RegExp) => history(page).getByRole("listitem").filter({ hasText: text });
const vendorDown = async (page: Page, down: boolean) =>
  expect((await page.request.post("/dev/vendor/outage", { data: { down } })).status()).toBe(204);
const reserveOpen = async (page: Page) => !((await (await page.request.get("/api/v1/bikes")).json()) as { reservationsPaused: boolean }).reservationsPaused;

test.afterEach(async ({ page }) => {
  await resetClock(page);
  await vendorDown(page, false);
  await expect.poll(() => reserveOpen(page), { timeout: 15_000 }).toBe(true);
});

test("결제 취소된 건, 추가 요금을 낸 건, 취소한 건의 영수증이 저마다 실제로 오간 돈을 보여 준다", async ({ page }, testInfo) => {
  test.setTimeout(120_000);
  const shot = screens(page, testInfo);
  await login(page, user);
  await expect(creditBalance(page)).toHaveText("적립금 0원");

  await test.step("결제 취소: 취소하는 중 → 운영자 확인 → 취소됨이 열어 둔 화면에서 바뀐다", async () => {
    await reserveAndPay(page, refundBike.id);
    await vendorDown(page, true);
    await mockUnlock(page).click();
    await expect(page.getByText("잠금 해제 중", { exact: true })).toBeVisible();
    await vendorDown(page, false);
    await advanceClock(page, 2);
    await expect(notice(page)).toHaveText(/^잠금이 풀리지 않아 카드 결제 1,000원을 취소/);
    await expect(mapMarker(page, refundBike.id)).toBeVisible(); // 이용 중지되지 않았다

    await menuItem(page, "이용 내역").click();
    await expect(history(page).getByRole("heading", { level: 1 })).toBeFocused();
    const refunded = row(page, refundBike.name);
    await expect(refunded).toContainText("결제 취소됨");
    await expect(refunded).toContainText("카드 1,000원 취소됨");

    // 취소가 늦어지는 동안의 화면: 서버의 답을 잠깐 "취소 중, 운영자 확인"으로 바꿔 본다.
    let delayed = true;
    await page.route("**/api/v1/rentals/*", async (route) => {
      if (!delayed || route.request().url().endsWith("/current")) return route.fallback();
      const res = await route.fetch();
      const { refundedAt: _done, ...r } = (await res.json()) as Record<string, unknown>;
      await route.fulfill({ response: res, json: { ...r, state: "refunding", refundDelayed: true } });
    });
    await refunded.getByRole("link").click();
    await expect(detail(page).getByRole("heading", { level: 1 })).toBeFocused();
    await expect(detail(page)).toContainText("잠금이 풀리지 않아 카드 결제 1,000원을 취소하고 있어요. 취소가 늦어져 운영자가 확인하고 있어요.");
    await expect(receiptValue(page, "카드 결제 취소 (운영자가 확인하는 중)")).toHaveText("1,000원");
    await expect(detail(page).getByText("결제 취소 확인")).toHaveCount(0);
    await shot("detail-refunding");
    delayed = false; // 새로 고치지 않아도 몇 초 안에 끝난 것이 보인다
    await expect(receiptValue(page, "카드 결제 취소 (취소됨)")).toHaveText("1,000원");
    await page.unrouteAll();
    await expect(receiptValue(page, "낸 금액")).toHaveText("1,000원");
    await expect(receiptValue(page, "결제 취소 확인")).toHaveText(/^\d+월 \d+일 \d{2}:\d{2}$/);
    await expect(detail(page)).toContainText("잠금이 풀리지 않아 카드 결제 1,000원을 취소했어요.");
    await expect(detail(page).getByText("적립금으로 돌려받음")).toHaveCount(0);
    await shot("detail-refunded");
  });

  await test.step("47분 이용: 요금 설명, 선결제, 추가 요금과 낸 시각", async () => {
    await menuItem(page, "자전거").click();
    await reserveAndPay(page, rideBike.id);
    await mockUnlock(page).click();
    await expect(giveBack(page)).toBeVisible();
    await advanceClock(page, 47);
    await expect(page.locator(".ride .mid")).toHaveText("1,600원");

    // 타는 동안의 내역에는 자전거 화면으로 가는 길만 있고, 다녀와도 이용은 이어진다.
    await menuItem(page, "이용 내역").click();
    await row(page, rideBike.name).getByRole("link").click();
    await expect(detail(page)).toContainText("아직 진행 중이에요.");
    await detail(page).getByRole("link", { name: "자전거 화면으로" }).click();
    await giveBack(page).click();
    await page.getByRole("button", { name: "추가 요금 결제" }).click({ timeout: 20_000 });
    await expect(page.getByText("반납 완료", { exact: true })).toBeVisible();

    await menuItem(page, "이용 내역").click();
    const settled = row(page, rideBike.name);
    await expect(settled).toContainText("반납 완료");
    await expect(settled).toContainText("1,600원 결제");
    await expect(settled).toContainText(/\d+월 \d+일 \d{2}:\d{2} 예약/);
    await settled.getByRole("link").click();
    await expect(receiptValue(page, "이용 시간").last()).toHaveText(/^4[78]분$/);
    const receipt = detail(page);
    for (const [label, value] of [
      ["요금", "1,600원"],
      ["선결제", "1,000원"],
      ["추가 결제", "600원"],
    ]) {
      await expect(receipt.locator(".row").filter({ has: page.getByText(label, { exact: true }) })).toHaveText(`${label}${value}`);
    }
    await expect(receipt.getByText("기본 30분 1,000원 + 추가 10분 × 2 = 600원", { exact: true })).toBeVisible();
    for (const label of ["예약", "이용 시작", "반납", "추가 결제 시각"]) {
      await expect(receipt.locator(".row").filter({ has: page.getByText(label, { exact: true }) })).toHaveText(new RegExp(`^${label}\\d+월 \\d+일 \\d{2}:\\d{2}$`));
    }
    await expect(receipt.getByText("모의 결제창")).toHaveCount(0);
    await shot("detail-settled");
  });

  await test.step("예약 취소: 낸 돈을 모두 적립금으로 돌려받았다", async () => {
    await menuItem(page, "자전거").click();
    await page.getByRole("button", { name: "다시 예약하기" }).click();
    await reserveAndPay(page, cancelBike.id);
    await page.getByRole("button", { name: "예약 취소" }).click();
    await cancelConfirm(page).getByRole("button", { name: "취소하기" }).click();
    await expect(notice(page)).toHaveText("1,000원을 적립했어요");

    await menuItem(page, "이용 내역").click();
    const cancelled = row(page, cancelBike.name);
    await expect(cancelled).toContainText("취소·만료");
    await expect(cancelled).toContainText("1,000원 적립금으로 돌려받음");
    await shot("history-list");
    await cancelled.getByRole("link").click();
    await expect(detail(page)).toContainText("직접 예약을 취소했어요.");
    await expect(receiptValue(page, "낸 금액")).toHaveText("1,000원");
    await expect(receiptValue(page, "적립금으로 돌려받음")).toHaveText("1,000원");
    await expect(receiptValue(page, "취소")).toHaveText(/^\d+월 \d+일 \d{2}:\d{2}$/);
    await shot("detail-cancelled");
  });
});

test("이용 내역과 적립금 내역은 더 보기로 끝까지 이어지고, 받지 못하면 다시 시도할 수 있다", async ({ page }) => {
  await login(page, user);
  const count = async (path: string, list: string) => {
    let total = 0;
    let before: string | number | undefined;
    do {
      const res = await page.request.get(`${path}${before === undefined ? "" : `?before=${before}`}`);
      expect(res.status()).toBe(200);
      const body = (await res.json()) as Record<string, unknown[]> & { nextBefore?: string | number };
      total += body[list].length;
      before = body.nextBefore;
    } while (before !== undefined);
    return total;
  };

  // 적립금 1,000원으로 예약했다 취소하기를 되풀이한다. 같은 자전거는 5분 동안 못 쓰므로 한 바퀴 돌 때마다 시계를 6분 옮긴다.
  await expect(creditBalance(page)).toHaveText("적립금 1,000원");
  // 앞 시험이 49분 앞선 시계에서 B005 를 취소했으므로 그 5분도 지나도록 한 시간 앞에서 시작한다.
  await advanceClock(page, 60);
  // B007 은 앞의 fault.spec 이 타이어를 신고해 이용 중지되어 있다.
  const bikeIds = ["B001", "B002", "B003", "B004", "B005", "B006", "B008", "B009", "B010"];
  for (let round = 0; round < 3; round++) {
    await advanceClock(page, 6);
    for (const bikeId of bikeIds) {
      const made = await page.request.post("/api/v1/rentals", { data: { bikeId } });
      expect(made.status(), await made.text()).toBe(201);
      const { id } = (await made.json()) as { id: string };
      expect((await page.request.post(`/api/v1/rentals/${id}/cancel`)).status()).toBe(200);
    }
  }

  // 첫 쪽을 받지 못하면 까닭과 "다시 시도".
  await page.route("**/api/v1/rentals", (route) => route.abort());
  await menuItem(page, "이용 내역").click();
  await expect(history(page).getByRole("alert")).toHaveText("불러오지 못했어요. 연결을 확인하고 다시 시도해 주세요.");
  await page.unrouteAll();
  await history(page).getByRole("button", { name: "다시 시도" }).click();

  const rentals = await count("/api/v1/rentals", "rentals");
  expect(rentals).toBeGreaterThan(20);
  const rows = history(page).getByRole("listitem");
  const more = page.getByRole("button", { name: "더 보기" });
  await expect(rows).toHaveCount(20);

  // 다음 쪽을 받지 못해도 보던 것은 남는다.
  await page.route("**/api/v1/rentals?before=*", (route) => route.abort());
  await more.click();
  await expect(history(page).getByRole("alert")).toHaveText("다음 내역을 불러오지 못했어요. 다시 눌러 주세요.");
  await expect(rows).toHaveCount(20);
  await page.unrouteAll();
  await more.click();
  await expect(rows).toHaveCount(Math.min(40, rentals));
  await expect(rows.nth(20).getByRole("link")).toBeFocused(); // 새로 나온 첫 줄
  while (await more.isVisible()) {
    const shown = await rows.count();
    await more.click();
    await expect.poll(() => rows.count()).toBeGreaterThan(shown);
  }
  await expect(rows).toHaveCount(rentals);
  const links = await rows.getByRole("link").evaluateAll((all) => all.map((a) => a.getAttribute("href")));
  expect(new Set(links).size).toBe(rentals);

  // 적립금 내역은 한 번에 50건.
  await menuItem(page, "적립금").click();
  const entries = screenNamed(page, "적립금").getByRole("listitem");
  await expect(entries).toHaveCount(50);
  const credits = await count("/api/v1/credits", "entries");
  await more.click();
  await expect(entries).toHaveCount(credits);
  await expect(more).toHaveCount(0);
  await expect(screenNamed(page, "적립금").locator(".balance .big")).toHaveText("1,000원");
});

test("없는 이용 건의 주소는 찾을 수 없다고 알리고 목록으로 돌아갈 수 있다", async ({ page }) => {
  await login(page, user);
  await page.goto("/#/history/no-such-rental");
  await expect(detail(page).getByText("이용 내역을 찾을 수 없어요.")).toBeVisible();
  await detail(page).getByRole("link", { name: "이용 내역으로" }).click();
  await expect(history(page).getByRole("listitem").first()).toBeVisible();
  await expect(bikeListRow(page, "B002")).toBeHidden(); // 자전거 화면은 숨어 있다
});
