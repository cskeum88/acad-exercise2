import { expect, test } from "@playwright/test";
import { USERS, cancelConfirm, creditBalance, giveBack, login, menuItem, mockUnlock, notice, reserveAndPay, bikeListRow, screenNamed, screens } from "./helpers";

// 8-3 적립금(F13): 잔액과 내역. 취소로 받은 1,000원을 다음 예약에서 쓰고 0원으로 끝낸다.
// 계정·자전거: 학생 G, B002(취소, 같은 사람만 5분 동안 못 쓴다)·B007(적립금으로 타고 반납). 진행 중인 건을 남기지 않는다.
const user = USERS.studentG;

test("취소해서 받은 적립금과 예약에 쓴 적립금이 이유·금액·잔액과 함께 내역에 나오고, 아무것도 브라우저에 남지 않는다", async ({ page, context }, testInfo) => {
  const shot = screens(page, testInfo);
  await login(page, user);

  // 윗줄의 적립금을 누르면 적립금 화면. 아직 아무것도 없다.
  await expect(creditBalance(page)).toHaveText("적립금 0원");
  await creditBalance(page).click();
  const credits = screenNamed(page, "적립금");
  await expect(credits.getByRole("heading", { level: 1 })).toBeFocused();
  await expect(menuItem(page, "적립금")).toHaveAttribute("aria-current", "page");
  await expect(credits.getByText("아직 적립금을 받거나 쓴 적이 없어요.")).toBeVisible();
  await expect(credits.getByText("적립금은 다음에 결제할 때 먼저 쓰이고, 현금으로 돌려드리지 않아요.")).toBeVisible();
  await expect(credits.locator(".balance .big")).toHaveText("0원");
  await shot("credits-empty");

  // 카드로 낸 예약을 취소한다 → +1,000원
  await menuItem(page, "자전거").click();
  await reserveAndPay(page, "B002");
  await page.getByRole("button", { name: "예약 취소" }).click();
  await cancelConfirm(page).getByRole("button", { name: "취소하기" }).click();
  await expect(notice(page)).toHaveText("1,000원을 적립했어요");

  // 다른 자전거를 적립금으로 예약해 타고 반납한다 → −1,000원
  await bikeListRow(page, "B007").click();
  await page.getByRole("button", { name: "예약하고 결제하기" }).click();
  await mockUnlock(page).click();
  await giveBack(page).click();
  await expect(page.getByText("반납 완료", { exact: true })).toBeVisible({ timeout: 15_000 });

  await menuItem(page, "적립금").click();
  const rows = credits.getByRole("list", { name: "적립금 내역" }).getByRole("listitem");
  await expect(rows).toHaveCount(2);
  await expect(rows.nth(0)).toContainText(/예약할 때 사용−1,000원공학관 1 · \d+월 \d+일 \d{2}:\d{2}잔액 0원/);
  await expect(rows.nth(1)).toContainText(/예약을 취소해서 돌려받음\+1,000원정문 2 · \d+월 \d+일 \d{2}:\d{2}잔액 1,000원/);
  await expect(credits.locator(".balance .big")).toHaveText("0원");
  await expect(creditBalance(page)).toHaveText("적립금 0원");
  await shot("credits");

  // 줄을 누르면 그 이용 건의 영수증.
  await rows.nth(0).getByRole("link").click();
  const detail = screenNamed(page, "이용 자세히 보기");
  await expect(detail.getByText("공학관 1", { exact: true })).toBeVisible();
  await expect(detail.locator(".row").filter({ hasText: "적립금 사용" })).toContainText("1,000원");
  await page.goBack();
  await expect(rows).toHaveCount(2);

  // 자전거 화면의 영수증은 그대로 남아 있었다.
  await menuItem(page, "자전거").click();
  await page.getByRole("button", { name: "다시 예약하기" }).click();

  // 개인의 내역은 브라우저에 저장하지 않는다.
  const stored = await page.evaluate(async () => ({ local: localStorage.length, session: sessionStorage.length, caches: await caches.keys(), databases: await indexedDB.databases() }));
  expect(stored).toEqual({ local: 0, session: 0, caches: [], databases: [] });
  // 쿠키는 로그인에 쓰는 둘뿐이고, 화면의 코드가 읽을 수 없다.
  const cookies = (await context.cookies()).map((c) => [c.name, c.httpOnly]).sort();
  expect(cookies).toEqual([["cm_auth_state", true], ["cm_session", true]]);
});
