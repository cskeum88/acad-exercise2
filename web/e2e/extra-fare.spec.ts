import { expect, test } from "@playwright/test";
import { USERS, advanceClock, expectStep, koreanDateTime, login, mapMarker, notice, receiptValue, resetClock, screens } from "./helpers";

// 3단계 반납과 요금을 화면으로: 30분을 넘겨 타면 추가 요금이 미수금으로 남고, 카드로 내면 정산 완료.
// 47분을 기다리지 않으려고 개발 전용 시계(DEV_CLOCK_ADJUSTABLE)를 47분 앞으로 옮기고, 끝나면 되돌린다.
// 47분 = 기본 30분 1,000원 + 추가 10분 × 2 = 1,600원 (arch-story.md 요금 규칙 예시). 선결제 1,000원 뒤 600원.
//
// 계정·자전거: 학생 D와 B009(기숙사 1). map.spec 은 B009 를 누르기만 하고, 학생 D는 two-users 에서 B008, qr.spec 에서 B003 만 예약한다.
// 시험이 끝나면 정산 완료라 진행 중인 건을 남기지 않는다.
const user = USERS.studentD;
const bike = { id: "B009", name: "기숙사 1" };

test.afterEach(async ({ page }) => {
  await resetClock(page);
});

test("47분을 타면 600원이 미수금으로 남고, 거절되는 카드는 오류를 보이며, 정상 카드로 내면 낸 시각과 함께 정산 완료된다", async ({ page }, testInfo) => {
  const shot = screens(page, testInfo);
  await login(page, user);

  // 예약 → 결제 → 잠금 해제 → 이용 중
  await mapMarker(page, bike.id).click();
  await page.getByRole("button", { name: "예약하고 결제하기" }).click();
  await page.getByRole("button", { name: "카드 인증하고 결제" }).click();
  await page.getByRole("button", { name: "모의: 카메라 없이 잠금 풀기" }).click();
  const giveBack = page.getByRole("button", { name: "반납하기 (모의: 자물쇠 잠그기)" });
  await expect(giveBack).toBeVisible();
  await expect(page.getByText("이용 중", { exact: true })).toBeVisible();

  // 47분 탄 것으로: 서버 시계를 47분 앞으로 옮기면 지금 요금이 1,600원이 된다.
  const advancedAt = Date.now();
  const serverNow = Date.parse(await advanceClock(page, 47));
  await expect(page.locator(".ride .mid")).toHaveText("1,600원");
  await shot("riding-47min");

  // 반납 (모의 자물쇠 잠그기) → 미수금: 요금 설명, 낼 금액, 추가 요금 결제창
  await giveBack.click();
  await expect(page.getByText("추가 요금 있음", { exact: true })).toBeVisible({ timeout: 15_000 });
  await expectStep(page, "정산");
  // 잠근 시각까지 47분하고 몇 초: 분은 올려서 보인다 (요금은 10분 단위라 그대로 1,600원).
  await expect(receiptValue(page, "이용 시간")).toHaveText(/^4[78]분$/);
  await expect(receiptValue(page, "요금")).toHaveText("1,600원");
  await expect(page.getByText("기본 30분 1,000원 + 추가 10분 × 2 = 600원", { exact: true })).toBeVisible();
  await expect(receiptValue(page, "선결제")).toHaveText("1,000원");
  await expect(receiptValue(page, "추가 결제")).toHaveText("600원");
  await expect(page.getByText("30분을 넘겨 탄 추가 요금 600원을 내 주세요.")).toBeVisible();
  await expect(page.getByText("모의 결제창 — 실제 PG가 아닙니다")).toBeVisible();
  await expect(receiptValue(page, "추가 요금")).toHaveText("600원");
  await expect(page.getByRole("button", { name: "다시 예약하기" })).toHaveCount(0);
  await shot("due");

  // 거절되는 카드: 오류 문구, 미수금 그대로, 다시 낼 수 있다.
  const payExtra = page.getByRole("button", { name: "추가 요금 결제" });
  await page.getByRole("button", { name: "거절되는 카드로 시험" }).click();
  await expect(page.getByRole("alert")).toHaveText("카드 결제가 승인되지 않았어요. 다시 시도해 주세요.");
  await expect(page.getByText("추가 요금 있음", { exact: true })).toBeVisible();
  await expect(payExtra).toBeEnabled();
  await shot("declined");

  // 정상 카드: 정산 완료. 요금 설명은 그대로, 추가 요금을 낸 시각(서버 시계)을 보인다.
  await payExtra.click();
  await expect(page.getByText("반납 완료", { exact: true })).toBeVisible();
  await expect(notice(page)).toHaveText("추가 요금 600원을 냈어요");
  await expect(page.getByRole("alert")).toHaveCount(0);
  await expect(receiptValue(page, "요금")).toHaveText("1,600원");
  await expect(page.getByText("기본 30분 1,000원 + 추가 10분 × 2 = 600원", { exact: true })).toBeVisible();
  await expect(receiptValue(page, "추가 결제")).toHaveText("600원");
  await expect(payExtra).toHaveCount(0);
  const paidAt = (await receiptValue(page, "추가 결제 시각").textContent()) ?? "";
  const minutes: string[] = [];
  for (let m = Math.floor(serverNow / 60_000); m <= Math.floor((serverNow + Date.now() - advancedAt) / 60_000); m++) {
    minutes.push(koreanDateTime(m * 60_000));
  }
  expect(minutes).toContain(paidAt);
  await shot("settled");

  // 다시 예약하기 → 지도. 반납한 자전거가 지도에 돌아와 있다.
  await page.getByRole("button", { name: "다시 예약하기" }).click();
  await expect(page.getByRole("list", { name: "진행 단계" })).toBeHidden();
  await expect(mapMarker(page, bike.id)).toBeVisible();
});
