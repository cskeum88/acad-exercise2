import { expect, test, type Page } from "@playwright/test";
import { USERS, advanceClock, creditBalance, expectStep, giveBack, login, menuItem, mockUnlock, notice, receiptValue, reserveAndPay, resetClock, screenNamed, screens } from "./helpers";

// 8-3 고장 신고(F15): 예약·이용 중·영수증·이용 내역에서 신고한다. 신고해도 상태와 요금은 그대로다.
// 브레이크·타이어를 신고하면 그 자전거는 곧바로 이용 중지된다 (8-4).
// 계정·자전거: 학생 G, B007(공학관 1)을 타고 반납한다. 첫 시험은 이용 중지하지 않고 끝나고, 둘째 시험이 이용 중지해 둔 B007과
// 신고 다섯 건은 그대로 남는다. 뒤의 시험은 B007을 쓰지 않고, 맨 끝의 desk.spec(관리자)이 이 신고를 처리하고 재개한다.
const user = USERS.studentG;
const bikeId = "B007";
const bikeName = "공학관 1";

const openForm = (page: Page) => page.getByRole("button", { name: "고장 신고", exact: true });
const form = (page: Page) => page.getByRole("form", { name: "고장 신고" });
const reports = (page: Page) => page.getByRole("list", { name: "신고한 고장" }).getByRole("listitem");
const send = (page: Page) => form(page).getByRole("button", { name: "신고하기" }).click();
const at = String.raw`\d+월 \d+일 \d{2}:\d{2}`;

test.afterEach(async ({ page }) => {
  await resetClock(page);
});

test("끝난 지 24시간이 지나면 서버가 거절한 까닭을 알린다", async ({ page }) => {
  await login(page, user);
  await reserveAndPay(page, bikeId);
  await mockUnlock(page).click();
  await giveBack(page).click();
  await expect(page.getByText("반납 완료", { exact: true })).toBeVisible({ timeout: 15_000 });

  // 서버 시계만 24시간 1분 앞으로 옮긴다 (로그인은 12시간이면 끝나 다시 로그인한다). 화면은 아직 받을 줄 알고 버튼을 보인다.
  await advanceClock(page, 1440);
  await advanceClock(page, 1);
  await expect(page.getByRole("link", { name: "학교 계정으로 로그인" })).toBeVisible();
  await login(page, user);
  await menuItem(page, "이용 내역").click();
  await screenNamed(page, "이용 내역").getByRole("link").filter({ hasText: bikeName }).first().click();
  const detail = screenNamed(page, "이용 자세히 보기");
  await detail.getByRole("button", { name: "고장 신고" }).click();
  await detail.getByRole("radio", { name: "타이어" }).check();
  await detail.getByRole("button", { name: "신고하기" }).click();
  await expect(detail.getByRole("alert")).toHaveText("끝난 지 24시간이 지나 신고할 수 없어요.");
  await expect(detail.getByRole("list", { name: "신고한 고장" })).toHaveCount(0);
});

test("예약·이용 중·영수증에서 고장을 신고하면 시각과 함께 남고, 같은 종류는 다시 신고할 수 없으며, 상태와 요금은 바뀌지 않는다", async ({ page }, testInfo) => {
  const shot = screens(page, testInfo);
  await login(page, user);
  await reserveAndPay(page, bikeId);

  // 예약됨: 열면 묶음에 초점, Esc 로 닫으면 버튼으로 돌아간다.
  await openForm(page).click();
  await expect(form(page)).toBeFocused();
  await expect(form(page)).toContainText("잠금을 풀지 말고 예약을 취소해 주세요.");
  await expect(form(page)).toContainText("이름·전화번호는 적지 마세요.");
  await page.keyboard.press("Escape");
  await expect(openForm(page)).toBeFocused();

  // 빠뜨린 것을 그 자리에서 알린다: 종류, "그 밖"의 설명, 200자.
  await openForm(page).click();
  await send(page);
  await expect(form(page).getByRole("alert")).toHaveText("고장 종류를 골라 주세요.");
  await form(page).getByRole("radio", { name: "그 밖" }).check();
  await send(page);
  await expect(form(page).getByRole("alert")).toHaveText("어디가 고장 났는지 설명을 적어 주세요.");
  const note = form(page).getByRole("textbox", { name: "설명 (꼭 적어 주세요)" });
  await note.fill("가".repeat(201));
  await expect(form(page).getByText("201/200자")).toBeVisible();
  await send(page);
  await expect(form(page).getByRole("alert")).toHaveText("설명은 200자까지 적을 수 있어요.");
  await note.fill("바구니가 떨어지려고 해요");
  await expect(form(page).getByText("13/200자")).toBeVisible();
  await expect(form(page).getByRole("alert")).toHaveCount(0); // 고치면 앞선 오류는 사라진다
  await shot("fault-form");
  await send(page);
  await expect(notice(page)).toHaveText("고장을 신고했어요 (그 밖). 운영자가 확인할게요.");
  await expect(form(page)).toHaveCount(0);
  await expect(reports(page)).toHaveText([new RegExp(`^그 밖${at} 신고함바구니가 떨어지려고 해요$`)]);
  await expect(page.getByText("예약됨", { exact: true })).toBeVisible();

  // 타는 동안: 고른 종류에 맞는 안내. 이미 신고한 종류는 고를 수 없다.
  await mockUnlock(page).click();
  await expect(giveBack(page)).toBeVisible();
  await openForm(page).click();
  await expect(form(page).getByRole("radio", { name: /^그 밖/ })).toBeDisabled();
  await expect(form(page).getByRole("radio", { name: new RegExp(`그 밖 · ${at} 신고함`) })).toBeVisible();
  await form(page).getByRole("radio", { name: "브레이크" }).check();
  await expect(form(page)).toContainText("타지 말고 안전한 곳에 세워 주세요.");
  await expect(form(page)).toContainText("신고하면 이 자전거는 바로 이용이 중지돼 다른 사람이 예약할 수 없어요.");
  await form(page).getByRole("radio", { name: "자물쇠가 잠기지 않음" }).check();
  await expect(form(page)).toContainText("요금은 신고한 시각까지만 계산해요. 신고만으로 이용이 바로 끝나지는 않아요.");
  await expect(form(page)).not.toContainText("요금이 바뀌지 않아요");
  await shot("fault-lock-riding");
  const answered = page.waitForResponse((r) => r.url().endsWith("/fault"));
  await send(page);
  const first = (await (await answered).json()) as { reportedAt: string };
  await expect(notice(page)).toHaveText("고장을 신고했어요 (자물쇠가 잠기지 않음). 운영자가 확인할게요.");
  await expect(reports(page)).toHaveCount(2);
  await expect(page.getByText("운영자가 이용을 끝내면 요금은 자물쇠 고장을 신고한 시각까지만 계산해요.")).toBeVisible();
  await expect(page.getByText("이용 중", { exact: true })).toBeVisible();
  await expectStep(page, "이용");
  await expect(page.locator(".ride .mid")).toHaveText("1,000원");

  // 다른 창에서 이미 신고한 종류를 보내면 처음 신고한 시각을 알린다 (한 번만 기록한다).
  const { id } = (await (await page.request.get("/api/v1/rentals/current")).json()) as { id: string };
  const listed = async () => ((await (await page.request.get("/api/v1/bikes")).json()) as { bikes: { id: string; available: boolean }[] }).bikes.some((b) => b.id === bikeId && b.available);
  expect((await page.request.post(`/api/v1/rentals/${id}/fault`, { data: { kind: "tire" } })).status()).toBe(201);
  const again = await page.request.post(`/api/v1/rentals/${id}/fault`, { data: { kind: "lock", note: "또 신고" } });
  expect([again.status(), ((await again.json()) as typeof first).reportedAt]).toEqual([200, first.reportedAt]);

  // 반납한 뒤 영수증에서도 보이고, 더 신고할 수 있다.
  await giveBack(page).click();
  await expect(page.getByText("반납 완료", { exact: true })).toBeVisible({ timeout: 15_000 });
  await expect(reports(page)).toHaveText([/^그 밖/, /^자물쇠가 잠기지 않음/, /^타이어/]);
  await expect(receiptValue(page, "요금")).toHaveText("1,000원");
  await openForm(page).click();
  await form(page).getByRole("radio", { name: "체인·페달" }).check();
  await send(page);
  await expect(reports(page)).toHaveCount(4);
  await expect(creditBalance(page)).toHaveText("적립금 0원");
  await shot("fault-receipt");

  // 타이어를 신고한 자전거는 반납한 뒤에도 지도에 나오지 않고 예약할 수 없다.
  expect(await listed()).toBe(false);
  const reserve = await page.request.post("/api/v1/rentals", { data: { bikeId } });
  expect([reserve.status(), ((await reserve.json()) as { code: string }).code]).toEqual([403, "BIKE_UNAVAILABLE"]);

  // 이용 내역의 자세히 보기에도 같은 신고가 나온다. 남은 종류까지 신고하면 버튼이 사라진다.
  await menuItem(page, "이용 내역").click();
  await screenNamed(page, "이용 내역").getByRole("link").filter({ hasText: bikeName }).first().click(); // 최근 것이 위. 아래는 첫 시험의 이용 건
  const detail = screenNamed(page, "이용 자세히 보기");
  await expect(detail.getByRole("list", { name: "신고한 고장" }).getByRole("listitem")).toHaveCount(4);
  await detail.getByRole("button", { name: "고장 신고" }).click();
  await detail.getByRole("radio", { name: "브레이크" }).check();
  await detail.getByRole("button", { name: "신고하기" }).click();
  await expect(notice(page)).toHaveText("고장을 신고했어요 (브레이크). 이 자전거는 이용이 중지돼 다른 사람이 예약할 수 없어요. 운영자가 확인할게요.");
  await expect(detail.getByRole("list", { name: "신고한 고장" }).getByRole("listitem")).toHaveCount(5);
  await expect(detail.getByRole("button", { name: "고장 신고" })).toHaveCount(0);
});
