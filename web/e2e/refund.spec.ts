import { expect, test } from "@playwright/test";
import { USERS, advanceClock, bikeListRow, cancelConfirm, creditBalance, expectStep, login, mapMarker, notice, resetClock, screens } from "./helpers";

// 8단계 결제 취소를 화면으로: 잠금이 1분 안에 풀리지 않으면 서버가 카드 결제를 취소하고, 다른 자전거를 바로 예약할 수 있다.
// 1분을 기다리지 않으려고 개발 전용 시계(DEV_CLOCK_ADJUSTABLE)를 2분 앞으로 옮기고, 끝나면 되돌린다.
//
// 계정: 학생 D(적립금 0원). 뒤의 two-users 에서 B008 만 예약한다. 진행 중인 건을 남기지 않는다.
// 자전거: 고장 낼 B001 은 시험이 끝나도 이용 중지로 남는다. 관리자로 재개하려면 인증 앱을 등록해야 하는데,
// 그 등록은 admin.spec 이 빈 DB 에서 처음부터 시험한다. B001 은 앞선 시험(location, map, payment, qr)만 쓰고 뒤에서는 아무도 쓰지 않는다.
// 다시 예약하는 B003 도 앞선 시험(map, qr)만 쓴다. 결제 전에 취소해 지도에 돌려놓는다.
const user = USERS.studentD;
const jammedBikeId = "B001"; // 정문 1
const nextBikeId = "B003"; // 도서관 1

test.afterEach(async ({ page }) => {
  await resetClock(page);
  const res = await page.request.post(`/dev/vendor/bikes/${jammedBikeId}/jam`, { data: { jammed: false } });
  expect(res.status()).toBe(204);
});

test("잠금이 풀리지 않으면 카드 결제가 자동으로 취소되고 자전거는 지도에서 사라지며, 다른 자전거를 바로 예약할 수 있다", async ({ page }, testInfo) => {
  const shot = screens(page, testInfo);
  await login(page, user);
  await expect(creditBalance(page)).toHaveText("적립금 0원");

  // 예약 → 카드 결제 → 예약됨
  await mapMarker(page, jammedBikeId).click();
  await page.getByRole("button", { name: "예약하고 결제하기" }).click();
  await page.getByRole("button", { name: "카드 인증하고 결제" }).click();
  await expect(page.getByText("예약됨", { exact: true })).toBeVisible();

  // 고장 낸 뒤 잠금 해제 요청 → 기다리는 화면
  await page.getByRole("button", { name: "모의: 잠금이 안 풀리는 고장", exact: true }).click();
  await expect(page.getByText("잠금 해제 중", { exact: true })).toBeVisible();
  await expect(page.getByText("잠금을 푸는 중이에요…")).toBeVisible();
  await expectStep(page, "잠금 해제");

  // 15초쯤 기다리면 어떻게 되는지 한 문장을 덧붙인다 (화면의 시계라 진짜로 기다린다).
  const slow = page.getByText("1분 안에 잠금이 풀리지 않으면 결제는 자동으로 취소돼요.");
  await expect(slow).toHaveCount(0);
  await expect(slow).toBeVisible({ timeout: 20_000 });
  await expect(page.getByText("잠금을 푸는 중이에요…")).toBeVisible();
  await shot("unlock-slow");

  // 2분 뒤: 서버가 결제를 취소한다. 카드 취소가 끝났는지에 따라 "취소하고 있어요" 또는 "취소했어요".
  await advanceClock(page, 2);
  const refunded = /^잠금이 풀리지 않아 카드 결제 1,000원을 취소(하고 있|했)어요\. 다른 자전거를 바로 예약할 수 있어요$/;
  await expect(notice(page)).toHaveText(refunded);
  await expect(page.getByRole("alert")).toHaveCount(0);
  await expect(page.getByRole("list", { name: "진행 단계" })).toBeHidden();
  // 카드로 낸 돈은 적립하지 않는다.
  await expect(creditBalance(page)).toHaveText("적립금 0원");
  // 고장 난 자전거는 이용 중지되어 지도와 목록에 없다.
  await expect(mapMarker(page, nextBikeId)).toBeVisible();
  await expect(mapMarker(page, jammedBikeId)).toHaveCount(0);
  await expect(bikeListRow(page, jammedBikeId)).toHaveCount(0);
  await shot("refund-notice");

  // 다른 자전거를 바로 예약할 수 있다. 알림은 그때까지 남아 있다.
  await bikeListRow(page, nextBikeId).click();
  await expect(notice(page)).toHaveText(refunded);
  await page.getByRole("button", { name: "예약하고 결제하기" }).click();
  await expect(page.getByRole("button", { name: "카드 인증하고 결제" })).toBeVisible();
  await expect(page.getByText("결제 확인 중", { exact: true })).toBeVisible();
  await expect(notice(page)).toHaveText("");

  // 정리: 결제 전에 취소한다.
  await page.getByRole("button", { name: "예약 취소" }).click();
  await cancelConfirm(page).getByRole("button", { name: "취소하기" }).click();
  await expect(notice(page)).toHaveText("예약을 취소했어요");
  await expect(mapMarker(page, nextBikeId)).toBeVisible();
  await expect(mapMarker(page, jammedBikeId)).toHaveCount(0);
});
