import { expect, test } from "@playwright/test";
import { USERS, advanceClock, bikeListRow, expectStep, giveBack, login, mapMarker, mockUnlock, notice, resetClock } from "./helpers";

const user = USERS.studentC;
const bikeId = "B006"; // 학생회관 2

test("거절되는 카드는 오류를 보이고 결제 화면에 남으며, 그다음 정상 카드로 결제하면 예약된다", async ({ page }) => {
  await login(page, user);

  // 목록에서 고르기
  await bikeListRow(page, bikeId).click();
  await page.getByRole("button", { name: "예약하고 결제하기" }).click();

  const payOk = page.getByRole("button", { name: "카드 인증하고 결제" });
  const payDecline = page.getByRole("button", { name: "거절되는 카드로 시험" });
  await expect(payOk).toBeVisible();

  // 거절: 오류 문구, 결제 화면 그대로, 다시 결제할 수 있다.
  await payDecline.click();
  await expect(page.getByRole("alert")).toHaveText("카드 결제가 승인되지 않았어요. 다시 시도해 주세요.");
  await expect(page.getByText("결제 확인 중", { exact: true })).toBeVisible();
  await expectStep(page, "예약·결제");
  await expect(payOk).toBeEnabled();
  await expect(page.getByRole("button", { name: /QR 찍기/ })).toHaveCount(0);

  // 정상 카드: 예약됨, 오류 문구는 사라진다.
  await payOk.click();
  await expect(mockUnlock(page)).toBeVisible();
  await expect(page.getByText("예약됨", { exact: true })).toBeVisible();
  await expectStep(page, "잠금 해제");
  await expect(page.getByRole("alert")).toHaveCount(0);

  // 정리: 타고 반납한다. 진행 중인 건도 적립금도 남기지 않아야 맨 끝의 desk.spec 이 학생 C 로 다시 예약할 수 있다.
  await mockUnlock(page).click();
  await giveBack(page).click();
  await expect(page.getByText("반납 완료", { exact: true })).toBeVisible({ timeout: 15_000 });
});

// 결제하지 않은 예약이 3분 뒤 풀리는 것: 3분을 기다리지 않으려고 개발 전용 시계를 4분 앞으로 옮긴다.
// 마감 시각 그 자체의 경계는 가짜 시계로 Go 시험이 확인한다: test/skeleton/screenflow_test.go TestUnpaidReservationExpires.
// 계정·자전거: 학생 B(rental-flow 는 B004 만 예약)와 B001(map.spec 은 누르기만 한다). 만료된 건이라 진행 중인 건을 남기지 않는다.
test.describe("결제 마감", () => {
  test.afterEach(async ({ page }) => {
    await resetClock(page);
  });

  test("결제하지 않은 예약은 3분 뒤 풀리고 자전거가 다시 지도에 나온다", async ({ page }) => {
    const timeoutBike = "B001"; // 정문 1
    await login(page, USERS.studentB);
    await mapMarker(page, timeoutBike).click();
    await page.getByRole("button", { name: "예약하고 결제하기" }).click();
    await expect(page.getByRole("button", { name: "카드 인증하고 결제" })).toBeVisible();
    await expect(mapMarker(page, timeoutBike)).toBeVisible(); // 예약한 자전거 하나만 보인다

    await advanceClock(page, 4);
    await expect(notice(page)).toHaveText("3분 안에 결제하지 않아 예약이 풀렸어요");
    await expect(page.getByRole("list", { name: "진행 단계" })).toBeHidden();
    await expect(page.getByRole("button", { name: "카드 인증하고 결제" })).toHaveCount(0);
    // 고른 자전거가 지도에 돌아오고, 고른 채로 남아 다시 예약할 수 있는 화면이다.
    await expect(mapMarker(page, timeoutBike)).toBeEnabled();
    await expect(mapMarker(page, timeoutBike)).toHaveAttribute("aria-pressed", "true");
    await expect(page.getByRole("button", { name: "예약하고 결제하기" })).toBeEnabled();
  });
});
