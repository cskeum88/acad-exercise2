import { expect, test, type Page } from "@playwright/test";
import { USERS, advanceClock, cancelConfirm, creditBalance, expectStep, login, mapMarker, notice, receiptValue, resetClock, screens } from "./helpers";

// 8-2 연동 장애를 화면으로: 제조사나 PG가 응답하지 않으면 새 예약만 멈추고, 타고 있던 사람은 그대로 타고 반납한다.
// 시험 서버는 1초마다 두 곳이 응답하는지 확인하고(playwright.config.ts OUTAGE_CHECK_INTERVAL) 두 번 이어서 실패하면
// 새 예약을 막는다. 화면은 3초마다 목록을 다시 받는다. 연결은 화면의 "모의 장애 시험"으로 끊고 되돌린다.
//
// 계정·자전거: 학생 C(적립금 0원). 뒤의 payment 에서 B006 만 예약한다. B004 는 결제 전에 취소하고(같은 사람만 5분 동안 못 쓴다,
// 뒤의 rental-flow 는 학생 B), B010 은 타고 반납한다(뒤의 qr 은 학생 B). 진행 중인 건을 남기지 않는다.
const user = USERS.studentC;
const mapBikeId = "B004"; // 도서관 2
const rideBikeId = "B010"; // 기숙사 2

// 확인 두 번(1초마다) + 화면의 목록 요청(3초)보다 넉넉히.
const SEEN = { timeout: 15_000 };

const pausedText = (page: Page) =>
  page.getByText("자전거 회사나 카드 결제와 연결이 되지 않아 새 예약을 잠시 받지 않아요. 연결되면 저절로 다시 예약할 수 있어요.");
const rideHint = (page: Page) =>
  page.getByText("지금 연결이 좋지 않아 반납 확인이 늦어질 수 있지만, 요금은 자물쇠를 잠근 시각으로 정해져요.");
const reserveButton = (page: Page) => page.getByRole("button", { name: "예약하고 결제하기" });
const openOutageTest = (page: Page) => page.getByText("모의 장애 시험", { exact: true }).click();

async function restoreAll(page: Page) {
  await page.getByRole("button", { name: "모두 다시 연결하기" }).click();
  await expect(notice(page)).toHaveText("모의로 끊은 연결을 모두 되돌렸어요. 1분 안에 다시 예약할 수 있어요.");
}

// 시험이 중간에 실패해도 뒤의 시험이 예약할 수 있게, 두 연결과 시계를 되돌리고 새 예약이 다시 열릴 때까지 기다린다.
test.afterEach(async ({ page }) => {
  await resetClock(page);
  for (const target of ["vendor", "pg"]) {
    const res = await page.request.post(`/dev/${target}/outage`, { data: { down: false } });
    expect(res.status()).toBe(204);
  }
  const paused = async () => {
    const res = await page.request.get("/api/v1/bikes");
    return ((await res.json()) as { reservationsPaused: boolean }).reservationsPaused;
  };
  await expect.poll(paused, SEEN).toBe(false);
});

test("카드 결제 연결이 끊기면 몇 초 안에 새 예약이 멈췄다고 알리고, 돌아오면 새로 고치지 않아도 다시 예약할 수 있다", async ({ page }, testInfo) => {
  const shot = screens(page, testInfo);
  await login(page, user);
  await mapMarker(page, mapBikeId).click();
  await expect(reserveButton(page)).toBeEnabled();
  await expect(pausedText(page)).toHaveCount(0);

  // PG를 끊는다 → 지도 위의 알림, 예약 버튼은 꺼지고 까닭이 붙는다. 자전거를 둘러보는 것은 그대로 된다.
  await openOutageTest(page);
  await page.getByRole("button", { name: "카드 결제 연결 끊기" }).click();
  await expect(notice(page)).toHaveText("모의로 카드 결제 연결을 끊었어요. 1분 안에 새 예약이 막혀요.");
  await expect(pausedText(page)).toBeVisible(SEEN);
  await expect(reserveButton(page)).toBeDisabled();
  await expect(reserveButton(page)).toHaveAccessibleDescription("연결이 돌아올 때까지 예약할 수 없어요.");
  await expect(page.getByText("연결이 돌아올 때까지 예약할 수 없어요.")).toBeVisible();
  await expect(page.getByRole("alert")).toHaveCount(0);
  await expect(mapMarker(page, mapBikeId)).toBeEnabled();
  await shot("reservations-paused");

  // 되돌린다 → 알림이 저절로 사라지고, 고른 자전거 그대로 예약할 수 있다.
  await restoreAll(page);
  await expect(pausedText(page)).toHaveCount(0, SEEN);
  await expect(mapMarker(page, mapBikeId)).toHaveAttribute("aria-pressed", "true");
  await expect(reserveButton(page)).toBeEnabled();
  await expect(reserveButton(page)).toHaveAccessibleDescription("");
  await reserveButton(page).click();
  await expect(page.getByRole("button", { name: "카드 인증하고 결제" })).toBeVisible();
  await expect(page.getByText("결제 확인 중", { exact: true })).toBeVisible();

  // 정리: 결제 전에 취소한다.
  await page.getByRole("button", { name: "예약 취소" }).click();
  await cancelConfirm(page).getByRole("button", { name: "취소하기" }).click();
  await expect(notice(page)).toHaveText("예약을 취소했어요");
  await expect(mapMarker(page, mapBikeId)).toBeVisible();
});

test("타는 동안 자전거 회사 연결이 끊겨도 이용은 이어지고, 돌아오면 확인한 시각이 아니라 잠근 시각으로 요금이 정해진다", async ({ page }, testInfo) => {
  const shot = screens(page, testInfo);
  await login(page, user);

  // 예약 → 결제 → 잠금 해제 → 이용 중
  await mapMarker(page, rideBikeId).click();
  await reserveButton(page).click();
  await page.getByRole("button", { name: "카드 인증하고 결제" }).click();
  await page.getByRole("button", { name: "모의: 카메라 없이 잠금 풀기" }).click();
  const giveBack = page.getByRole("button", { name: "반납하기 (모의: 자물쇠 잠그기)" });
  const riding = page.getByText("이용 중", { exact: true });
  await expect(giveBack).toBeVisible();
  await expect(riding).toBeVisible();
  await expect(rideHint(page)).toHaveCount(0);

  // 제조사를 끊는다 → 이용은 그대로고 한 문장이 붙는다. 새 예약 안내는 지도 화면에만 나온다.
  await openOutageTest(page);
  await page.getByRole("button", { name: "자전거 회사 연결 끊기" }).click();
  await expect(notice(page)).toHaveText("모의로 자전거 회사 연결을 끊었어요. 1분 안에 새 예약이 막혀요.");
  await expect(rideHint(page)).toBeVisible(SEEN);
  await expect(riding).toBeVisible();
  await expect(pausedText(page)).toHaveCount(0);

  // 끊긴 동안 자물쇠를 잠근다. 통보도 조회도 되지 않아, 그 뒤 40분이 지나도 화면은 이용 중이고 지금 요금은 계속 오른다.
  // 40분하고 몇 초 = 기본 30분 1,000원 + 추가 10분 × 2 = 1,600원.
  await giveBack.click();
  await expect(notice(page)).toHaveText(""); // 잠그기가 되면 앞의 알림이 지워진다
  await expect(page.getByRole("alert")).toHaveCount(0);
  await advanceClock(page, 40);
  await expect(page.locator(".ride .mid")).toHaveText("1,600원");
  await expect(riding).toBeVisible();
  await expectStep(page, "이용");
  await expect(rideHint(page)).toBeVisible();
  await shot("riding-vendor-down");

  // 되돌린다 → 서버가 제조사에 다시 물어(1분마다, 서버 시계) 반납을 확인한다. 1분을 기다리지 않으려고 시계를 2분 더 옮긴다.
  await restoreAll(page);
  await advanceClock(page, 2);
  await expect(page.getByText("반납 완료", { exact: true })).toBeVisible({ timeout: 15_000 });
  await expect(receiptValue(page, "이용 시간")).toHaveText(/^[12]분$/);
  await expect(receiptValue(page, "요금")).toHaveText("1,000원");
  await expect(receiptValue(page, "추가 결제")).toHaveText("0원");
  await expect(creditBalance(page)).toHaveText("적립금 0원");
  await shot("receipt-lock-time");

  // 다시 예약하기 → 지도. 새 예약도 다시 받는다.
  await page.getByRole("button", { name: "다시 예약하기" }).click();
  await expect(pausedText(page)).toHaveCount(0, SEEN);
  await mapMarker(page, rideBikeId).click();
  await expect(reserveButton(page)).toBeEnabled();
});
