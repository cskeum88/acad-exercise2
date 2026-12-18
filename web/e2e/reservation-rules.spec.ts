import { expect, test, type Page } from "@playwright/test";
import { USERS, bikeListRow, cancelConfirm, creditBalance, expectStep, login, mapMarker, notice, screens } from "./helpers";

// 2단계 예약 규칙을 화면으로: 예약 취소, 적립금(취소한 금액을 적립하고 다음 예약에서 먼저 씀), 같은 자전거 5분 재예약 제한.
// 운영 시간(평일 08~22시)은 playwright.config.ts 의 RESERVE_ANYTIME 으로 끄고, 가짜 시계로 Go 시험이 확인한다.
//
// 자전거: B002와, 앞선 시험(map, qr, refund)이 지도에 돌려놓은 B003 만 쓴다 (B007 은 fault.spec 이 이용 중지로 남긴다).
// 두 시험 모두 끝날 때 예약을 취소해 두 자전거를 지도에 돌려놓는다.
// 계정: 다른 시험에서 지도만 보는 학생 A(적립금 0원에서 시작)와 교직원 E(qr.spec 에서 B001 을 타고 적립금 0원으로 끝낸다). 진행 중인 건을 남기지 않는다.
const cancelBike = { id: "B002", name: "정문 2" };
const creditBike = { id: "B003", name: "도서관 1" };

async function reserve(page: Page) {
  await page.getByRole("button", { name: "예약하고 결제하기" }).click();
}

async function confirmCancel(page: Page, question: string | RegExp) {
  await page.getByRole("button", { name: "예약 취소" }).click();
  await expect(cancelConfirm(page)).toBeVisible();
  await expect(cancelConfirm(page)).toContainText(question);
  await expect(cancelConfirm(page)).toBeFocused();
  await cancelConfirm(page).getByRole("button", { name: "취소하기" }).click();
}

// 한국 시각 HH:MM, 초가 있으면 다음 분 (화면의 koreanClock 과 같은 규칙).
function kstMinute(ms: number): string {
  const d = new Date(Math.ceil(ms / 60_000) * 60_000 + 9 * 3_600_000);
  return `${String(d.getUTCHours()).padStart(2, "0")}:${String(d.getUTCMinutes()).padStart(2, "0")}`;
}

test("결제한 예약을 취소하면 1,000원이 적립되고, 다음 예약은 결제창 없이 적립금으로 바로 예약된다", async ({ page }, testInfo) => {
  const shot = screens(page, testInfo);
  await login(page, USERS.studentA);
  await expect(creditBalance(page)).toHaveText("적립금 0원");

  // 예약 → 카드 결제 → 예약됨
  await mapMarker(page, cancelBike.id).click();
  await reserve(page);
  await expect(page.getByText("모의 결제창 — 실제 PG가 아닙니다")).toBeVisible();
  await page.getByRole("button", { name: "카드 인증하고 결제" }).click();
  const mockUnlock = page.getByRole("button", { name: "모의: 카메라 없이 잠금 풀기" });
  await expect(mockUnlock).toBeVisible();
  await expect(page.locator(".countdown")).toContainText(/남은 예약 시간\s*[45]:\d{2}/);

  // 예약 취소 → 한 번 더 묻는다 → 돌아가기: 그대로 예약됨, 초점은 "예약 취소" 버튼으로
  await page.getByRole("button", { name: "예약 취소" }).click();
  await expect(cancelConfirm(page)).toContainText("취소하면 낸 1,000원을 적립금으로 돌려드려요.");
  await expect(mockUnlock).toBeHidden();
  await shot("cancel-confirm");
  await cancelConfirm(page).getByRole("button", { name: "돌아가기" }).click();
  await expect(cancelConfirm(page)).toBeHidden();
  await expect(mockUnlock).toBeVisible();
  await expect(page.getByRole("button", { name: "예약 취소" })).toBeFocused();

  // 이번에는 취소하기 → 1,000원 적립 → 지도로, 자전거도 지도에 돌아온다
  await confirmCancel(page, "취소하면 낸 1,000원을 적립금으로 돌려드려요.");
  await expect(notice(page)).toHaveText("1,000원을 적립했어요");
  await expect(creditBalance(page)).toHaveText("적립금 1,000원");
  await expect(page.getByRole("list", { name: "진행 단계" })).toBeHidden();
  await expect(mapMarker(page, cancelBike.id)).toBeVisible();
  await shot("cancelled-credited");

  // 다른 자전거 예약: 적립금이 1,000원을 다 덮어 결제창 없이 바로 예약됨
  await bikeListRow(page, creditBike.id).click();
  await expect(page.getByText(/적립금 1,000원을 먼저 쓰고/)).toBeVisible();
  await reserve(page);
  await expect(page.getByText("예약됨", { exact: true })).toBeVisible();
  await expectStep(page, "잠금 해제");
  await expect(mockUnlock).toBeVisible();
  await expect(page.getByText("모의 결제창 — 실제 PG가 아닙니다")).toHaveCount(0);
  await expect(page.getByRole("button", { name: "카드 인증하고 결제" })).toHaveCount(0);
  await expect(notice(page)).toHaveText("적립금 1,000원으로 결제했어요");
  await expect(creditBalance(page)).toHaveText("적립금 0원");
  await shot("reserved-with-credit");

  // 정리: 예약됨에서 취소하면 적립금으로 낸 1,000원도 다시 적립된다
  await confirmCancel(page, "취소하면 낸 1,000원을 적립금으로 돌려드려요.");
  await expect(notice(page)).toHaveText("1,000원을 적립했어요");
  await expect(creditBalance(page)).toHaveText("적립금 1,000원");
  await expect(mapMarker(page, creditBike.id)).toBeVisible();
});

test("취소한 자전거는 같은 사람이 5분 동안 다시 예약할 수 없고(다시 되는 시각을 보여 줌), 다른 자전거는 바로 된다", async ({ page }, testInfo) => {
  const shot = screens(page, testInfo);
  await login(page, USERS.staffE);

  // 예약 → 결제 화면에서 바로 취소 (아직 낸 돈 없음)
  await mapMarker(page, cancelBike.id).click();
  await reserve(page);
  await expect(page.getByRole("button", { name: "카드 인증하고 결제" })).toBeVisible();
  const before = Date.now();
  await confirmCancel(page, "아직 낸 돈이 없어 돌려드릴 금액은 없어요.");
  await expect(notice(page)).toHaveText("예약을 취소했어요");
  await expect(creditBalance(page)).toHaveText("적립금 0원");

  // 같은 자전거 다시 예약 → 재예약 제한. 다시 되는 시각(한국 시각 HH:MM)은 취소 5분 뒤
  await mapMarker(page, cancelBike.id).click();
  await reserve(page);
  const alert = page.getByRole("alert");
  await expect(alert).toContainText("방금 취소·만료한 자전거예요.");
  await expect(alert).toContainText("다시 예약할 수 있어요 (다른 자전거는 바로 돼요).");
  const after = Date.now();
  const allowed = [...new Set([kstMinute(before + 5 * 60_000), kstMinute(after + 5 * 60_000)])];
  const text = (await alert.textContent()) ?? "";
  const shown = /(\d{2}:\d{2})부터/.exec(text)?.[1];
  expect(allowed).toContain(shown);
  await expect(page.getByRole("list", { name: "진행 단계" })).toBeHidden();
  await shot("cooldown");

  // 다른 자전거는 바로 예약된다 → 결제 화면. 정리로 취소해 둔다.
  await page.getByRole("button", { name: "다른 자전거 고르기" }).click();
  await bikeListRow(page, creditBike.id).click();
  await reserve(page);
  await expect(page.getByRole("button", { name: "카드 인증하고 결제" })).toBeVisible();
  await expect(page.getByRole("alert")).toHaveCount(0);
  await expectStep(page, "예약·결제");
  await confirmCancel(page, "아직 낸 돈이 없어 돌려드릴 금액은 없어요.");
  await expect(notice(page)).toHaveText("예약을 취소했어요");
  await expect(mapMarker(page, creditBike.id)).toBeVisible();
});
