import { expect, test } from "@playwright/test";
import { USERS, bikeListRow, expectStep, login, mapMarker, receiptValue, screens } from "./helpers";

// 시나리오 A (Walking Skeleton) 를 화면으로: 예약 → 결제 → 잠금 해제 → 이용 → 반납 → 영수증 → 다시 지도.
const user = USERS.studentB;
const bikeId = "B004"; // 도서관 2. 이웃 B003 과 겹치지 않게 벌려 그려진다 (map.spec.ts 가 둘 다 눌러 본다).
const bikeName = "도서관 2";

test("지도에서 자전거를 골라 예약·결제·잠금 해제·이용·반납하고, 영수증을 본 뒤 그 자전거가 다시 지도에 나온다", async ({ page }, testInfo) => {
  const shot = screens(page, testInfo);

  await page.goto("/");
  await expect(page.getByRole("link", { name: "학교 계정으로 로그인" })).toBeVisible();
  await shot("login");

  await login(page, user);
  const marker = mapMarker(page, bikeId);
  await expect(marker).toBeVisible();
  await shot("map");

  // 지도에서 고르기
  await marker.click();
  await expect(marker).toHaveAttribute("aria-pressed", "true");
  await expect(page.getByText(bikeName, { exact: true })).toBeVisible();
  const reserve = page.getByRole("button", { name: "예약하고 결제하기" });
  await expect(reserve).toBeEnabled();
  await shot("picked");

  // 예약 → 모의 결제창
  await reserve.click();
  await expect(page.getByText("결제 확인 중", { exact: true })).toBeVisible();
  await expectStep(page, "예약·결제");
  await expect(page.getByText("모의 결제창 — 실제 PG가 아닙니다")).toBeVisible();
  await expect(page.getByText("1,000원", { exact: true })).toBeVisible();
  await shot("checkout");

  // 결제 → 예약됨
  await page.getByRole("button", { name: "카드 인증하고 결제" }).click();
  const mockUnlock = page.getByRole("button", { name: "모의: 카메라 없이 잠금 풀기" });
  await expect(mockUnlock).toBeVisible();
  await expect(page.getByText("예약됨", { exact: true })).toBeVisible();
  await expectStep(page, "잠금 해제");
  await shot("reserved");

  // 잠금 해제 (카메라 없이) → 이용 중. 진짜 QR 찍기는 qr.spec.ts
  await mockUnlock.click();
  const giveBack = page.getByRole("button", { name: "반납하기 (모의: 자물쇠 잠그기)" });
  await expect(giveBack).toBeVisible();
  await expect(page.getByText("이용 중", { exact: true })).toBeVisible();
  await expectStep(page, "이용");
  await expect(page.getByText("지금 요금")).toBeVisible();
  await expect(page.getByText("1,000원", { exact: true })).toBeVisible();
  await expect(page.getByText(/^\d+:\d{2}$/)).toBeVisible(); // 이용 시간 m:ss
  await shot("in-use");

  // 반납 (모의 자물쇠 잠그기) → 영수증
  await giveBack.click();
  const again = page.getByRole("button", { name: "다시 예약하기" });
  await expect(again).toBeVisible({ timeout: 15_000 });
  await expect(page.getByText("반납 완료", { exact: true })).toBeVisible();
  await expect(receiptValue(page, "이용 시간")).toHaveText(/^\d+분$/);
  await expect(receiptValue(page, "요금")).toHaveText("1,000원");
  await expect(receiptValue(page, "선결제")).toHaveText("1,000원");
  await expect(receiptValue(page, "추가 결제")).toHaveText("0원");
  await shot("receipt");

  // 다시 예약하기 → 지도. 반납한 자전거를 다시 고를 수 있다.
  await again.click();
  await expect(page.getByRole("list", { name: "진행 단계" })).toBeHidden();
  await expect(mapMarker(page, bikeId)).toBeVisible();
  await expect(mapMarker(page, bikeId)).toBeEnabled();
  await expect(bikeListRow(page, bikeId)).toBeVisible();
  await shot("map-again");
});
