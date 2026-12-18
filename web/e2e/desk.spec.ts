import { devices, expect, test, type Browser, type BrowserContext, type Locator, type Page } from "@playwright/test";
import { adminLogin } from "./adminLogin";
import { ADMIN, ADMIN_BASE_URL, BASE_URL } from "./env";
import { USERS, advanceClock, giveBack, login, menuItem, mockUnlock, notice, reserveAndPay, resetClock, screenNamed, screens, type DemoUser } from "./helpers";

// 8-4 관리자 화면: 고장 신고 처리와 이용 종료(F28), 이용 이력(F23), 결제(F24), 요금 규칙(F25), 감사 기록(F26), 이상 상황(F27),
// 자전거 표의 고장·배터리 부족 표시(F21).
// 맨 끝에 돈다. fault.spec 이 남긴 것(타이어 신고로 이용 중지된 B007과 학생 G의 신고 다섯 건)에서 시작한다.
// 인증 앱 번호는 30초에 한 번만 쓸 수 있어 한 번 로그인한 화면을 시험들이 이어서 쓴다.
// B002(정문 2)는 학생 B가 타다가 운영자가 이용을 끝낸다. B009(기숙사 1)는 학생 C가 타고 추가 요금을 내지 않는다.
// 두 사람은 앞의 시험들이 진행 중인 건도 적립금도 남기지 않은 계정이다. 학생 G는 신고한 이용 내역을 볼 때만 쓴다.
const faulty = { id: "B007", name: "공학관 1" };
const stuck = { id: "B002", name: "정문 2" };
const unpaid = { id: "B009", name: "기숙사 1" };
const reporter = USERS.studentG;
const rider = USERS.studentB;
const debtor = USERS.studentC;

test.describe.configure({ mode: "serial" });

const contexts: BrowserContext[] = [];
let page: Page; // 관리자
let reporterPage: Page; // 학생 G의 휴대폰
let riderPage: Page; // 학생 B의 휴대폰
let debtorPage: Page; // 학생 C의 휴대폰

const { defaultBrowserType: _ignored, ...phone } = devices["Pixel 7"];
async function open(browser: Browser, options: Parameters<Browser["newContext"]>[0]): Promise<Page> {
  const context = await browser.newContext({ locale: "ko-KR", timezoneId: "Asia/Seoul", ...options });
  contexts.push(context);
  return context.newPage();
}
async function openPhone(browser: Browser, user: DemoUser): Promise<Page> {
  const p = await open(browser, { ...phone, baseURL: BASE_URL });
  await login(p, user);
  return p;
}

// 관리자 메뉴. 이름 뒤에 처리할 일의 개수가 붙는다. 예: "고장 신고 5 처리할 것 5건"
const tab = (name: string) => page.getByRole("navigation", { name: "관리자 메뉴" }).getByRole("link", { name: new RegExp(`^${name}`) });
const view = (name: string) => page.getByRole("region", { name, exact: true });
async function goTab(name: string) {
  await tab(name).click();
  await expect(view(name).getByText(/\d{2}:\d{2}:\d{2} 기준/)).toBeVisible(); // 다 받았다
}
const refresh = () => page.getByRole("button", { name: "새로 고침" }).click();
const bikeRow = (id: string) => page.locator(`tr[data-bike="${id}"]`);
const faultCard = (name: string) => page.getByRole("article", { name: `${name} 신고`, exact: true });
const say = () => page.getByRole("status");

async function resumeBike(bike: { id: string; name: string }, reason: string) {
  await page.getByRole("button", { name: `${bike.id} 이용 재개`, exact: true }).click();
  const form = page.getByRole("form", { name: `${bike.id} ${bike.name} 이용 재개` });
  await form.getByLabel(`${bike.id} ${bike.name} 이용 재개 사유`).fill(reason);
  await form.getByRole("button", { name: "이용 재개하기" }).click();
  await expect(say()).toContainText(`${bike.id} ${bike.name}: 다시 이용할 수 있게 했어요.`);
}

const bikeAvailable = async (id: string) => {
  const res = await page.request.get(`${BASE_URL}/api/v1/bikes`);
  return ((await res.json()) as { bikes: { id: string; available: boolean }[] }).bikes.some((b) => b.id === id && b.available);
};

test.beforeAll(async ({ browser }) => {
  test.setTimeout(120_000);
  // 관리자가 로그인하기 전에 47분 탄 미수금을 만든다: 로그인한 뒤에 시계를 옮기면 관리자도 30분 미사용으로 로그아웃된다.
  debtorPage = await openPhone(browser, debtor);
  try {
    await reserveAndPay(debtorPage, unpaid.id);
    await mockUnlock(debtorPage).click();
    await expect(giveBack(debtorPage)).toBeVisible();
    await advanceClock(debtorPage, 47);
    await giveBack(debtorPage).click();
    await expect(debtorPage.getByText("추가 요금 있음", { exact: true })).toBeVisible({ timeout: 15_000 });
  } finally {
    await resetClock(debtorPage);
  }
  reporterPage = await openPhone(browser, reporter);
  riderPage = await openPhone(browser, rider);
  page = await open(browser, { baseURL: ADMIN_BASE_URL, viewport: { width: 1280, height: 900 } });
  await adminLogin(page);
});

test.afterAll(async () => {
  for (const c of contexts) await c.close();
});

test("고장 신고를 인정하면 결제가 취소되고, 자전거는 따로 재개해야 이용자가 다시 예약할 수 있다", async () => {
  const shot = screens(page, test.info());

  await test.step("자전거 표에 자동 이용 중지와 고장이 보이고, 메뉴에 처리할 개수가 보인다", async () => {
    await expect(bikeRow(faulty.id).locator('td[data-label="상태"]')).toContainText("이용 중지");
    await expect(bikeRow(faulty.id).locator('td[data-label="이용 중지"]')).toContainText("타이어 고장 신고 (자동 중지) · ");
    await expect(tab("고장 신고")).toHaveAccessibleName(/처리할 것 5건$/);
    await expect(tab("결제")).toHaveAccessibleName(/처리할 것 \d+건$/);
    expect(await bikeAvailable(faulty.id)).toBe(false);
    await expect(page.getByRole("button", { name: `${faulty.id} 이용 재개`, exact: true })).toBeInViewport({ ratio: 1 }); // 고장 표시가 길어도 버튼을 밀어내지 않는다
    await shot("desk-bikes");
    await bikeRow(faulty.id).getByRole("link", { name: /^고장: .*타이어/ }).click();
    await expect(page.getByRole("heading", { name: "처리할 신고 5건" })).toBeVisible();
    await expect(view("고장 신고").getByRole("article")).toHaveCount(5);
    await shot("desk-faults");
  });

  await test.step("돈이 걸린 결정은 미리 골라 두지 않는다. 인정하면 카드 결제가 취소된다", async () => {
    const card = faultCard(`${faulty.id} 타이어`);
    await card.getByRole("button", { name: `${faulty.id} 타이어 처리`, exact: true }).click();
    const form = card.getByRole("form", { name: `${faulty.id} 타이어 신고 처리` });
    const send = form.getByRole("button", { name: "처리하기" });
    await expect(form.getByRole("radio", { checked: true })).toHaveCount(0);
    await send.click();
    await expect(form.getByRole("alert")).toHaveText("결제를 취소할지 골라 주세요.");
    await form.getByRole("radio", { name: "고장을 인정하고 결제를 취소하기" }).check();
    await expect(form).toContainText("선결제 카드 결제 1,000원을 취소해요.");
    await send.click();
    await expect(form.getByRole("alert")).toHaveText("처리 내용을 적어 주세요.");
    await form.getByLabel("처리 내용").fill("현장에서 앞바퀴 펑크를 확인함");
    await shot("desk-resolve-form");
    await send.click();
    await expect(say()).toContainText(`${faulty.id} 타이어 신고를 처리했어요.`);
    await expect(say()).toContainText("자전거는 아직 이용 중지예요.");
    await expect(page.getByRole("heading", { name: "처리할 신고 4건" })).toBeVisible();
    await expect(tab("고장 신고")).toHaveAccessibleName(/처리할 것 4건$/);
  });

  await test.step("같은 이용 건의 다른 신고는 결제를 다시 취소할 수 없고 닫기만 한다", async () => {
    const card = faultCard(`${faulty.id} 브레이크`);
    await card.getByRole("button", { name: `${faulty.id} 브레이크 처리`, exact: true }).click();
    const form = card.getByRole("form", { name: `${faulty.id} 브레이크 신고 처리` });
    await expect(form.getByRole("radio", { name: "고장을 인정하고 결제를 취소하기" })).toBeDisabled();
    await expect(form.getByRole("radio", { name: "결제를 그대로 두기" })).toBeChecked();
    await form.getByLabel("처리 내용").fill("브레이크는 이상 없음");
    await form.getByRole("button", { name: "처리하기" }).click();
    await expect(page.getByRole("heading", { name: "처리할 신고 3건" })).toBeVisible();
    const done = page.locator("tr[data-fault]");
    await expect(done).toHaveCount(2);
    await expect(done.filter({ hasText: "타이어" }).locator('td[data-label="결정"]')).toHaveText("결제 취소");
    await expect(done.filter({ hasText: "브레이크" }).locator('td[data-label="결정"]')).toHaveText("결제 그대로");
    await expect(done.filter({ hasText: "타이어" })).toContainText(`현장에서 앞바퀴 펑크를 확인함${ADMIN.id} `);
  });

  await test.step("이용자는 이용 내역에서 왜, 얼마가 취소됐는지 본다. 운영자가 적은 처리 내용은 보이지 않는다", async () => {
    await menuItem(reporterPage, "이용 내역").click();
    const refunded = screenNamed(reporterPage, "이용 내역").getByRole("link").filter({ hasText: faulty.name }).filter({ hasText: "결제 취소" });
    const more = reporterPage.getByRole("button", { name: "더 보기" });
    // 앞의 시험이 모두 돌았으면 history.spec 이 만든 건들 뒤, 다음 쪽에 있다.
    await expect(refunded.or(more).first()).toBeVisible();
    if ((await refunded.count()) === 0) await more.click();
    await refunded.click();
    const detail = screenNamed(reporterPage, "이용 자세히 보기");
    await expect(detail).toContainText("고장 신고를 인정해 카드 결제 1,000원을 취소했어요");
    await expect(detail).toContainText("최종 요금0원");
    await expect(detail).not.toContainText("앞바퀴 펑크");
    await screens(reporterPage, test.info())("desk-user-refunded");
  });

  await test.step("자전거로 가서 재개한다. 남은 신고가 있다고 알리고, 이용자 지도에 다시 나온다", async () => {
    await faultCard(`${faulty.id} 체인·페달`).getByRole("link", { name: `자전거 ${faulty.id}`, exact: true }).click();
    await expect(page).toHaveURL(new RegExp(`#bikes/${faulty.id}$`));
    await expect(bikeRow(faulty.id)).toHaveClass("picked");
    await page.getByRole("button", { name: `${faulty.id} 이용 재개`, exact: true }).click();
    const form = page.getByRole("form", { name: `${faulty.id} ${faulty.name} 이용 재개` });
    await expect(form).toContainText(/처리하지 않은 고장 신고가 있어요 \(.*체인·페달.*\)/);
    await form.getByRole("button", { name: "취소" }).click();
    await resumeBike(faulty, "앞바퀴를 고침");
    await expect.poll(() => bikeAvailable(faulty.id), { timeout: 5_000 }).toBe(true);
  });
});

test("잠글 수 없는 자전거는 운영자가 이용을 끝내고, 요금은 신고한 시각까지다", async () => {
  const shot = screens(page, test.info());
  await reserveAndPay(riderPage, stuck.id);
  await mockUnlock(riderPage).click();
  await expect(giveBack(riderPage)).toBeVisible();
  await riderPage.getByRole("button", { name: "고장 신고", exact: true }).click();
  await riderPage.getByRole("radio", { name: "자물쇠가 잠기지 않음" }).check();
  await riderPage.getByRole("button", { name: "신고하기" }).click();
  await expect(notice(riderPage)).toContainText("고장을 신고했어요 (자물쇠가 잠기지 않음).");

  const name = `${stuck.id} 자물쇠가 잠기지 않음`;
  await goTab("고장 신고");
  const card = faultCard(name);
  await expect(card).toContainText("이용이 끝나야 결제를 취소할지 정할 수 있어요.");
  await expect(card).toContainText("자전거를 잠그거나 자물쇠를 고치기 전에 이용 종료부터 하세요.");
  await expect(card.getByRole("button", { name: `${name} 처리`, exact: true })).toHaveCount(0);
  await expect(card.getByText("자전거 이용 중지됨")).toHaveCount(0); // 자물쇠 신고만으로는 중지하지 않는다

  await card.getByRole("button", { name: `${name} 이용 종료`, exact: true }).click();
  const form = card.getByRole("form", { name: `${stuck.id} 이용 종료` });
  await expect(form.getByRole("radio", { name: /^자물쇠가 잠기지 않음 신고 시각까지 \(/ })).toBeChecked();
  await form.getByRole("button", { name: "이용 종료하기" }).click();
  await expect(form.getByRole("alert")).toHaveText("사유를 적어 주세요.");
  await form.getByLabel("이용 종료 사유").fill("자물쇠 걸쇠가 부러져 회수함");
  await shot("desk-end-ride");
  await form.getByRole("button", { name: "이용 종료하기" }).click();
  await expect(say()).toHaveText(`${stuck.id} 이용을 끝냈어요. 요금은 1,000원이에요. 자전거는 이용 중지 상태예요. 이제 이 신고를 처리할 수 있어요.`);
  await expect(card.getByRole("button", { name: `${name} 처리`, exact: true })).toBeVisible();

  // 이용자 화면은 스스로 영수증으로 바뀌고, 누가 왜 끝냈는지와 요금을 어디까지 셌는지 알린다.
  await expect(riderPage.getByText(/^운영자가 이용을 끝냈어요\. 요금은 \d+월 \d+일 \d{2}:\d{2}까지만 계산했어요\.$/)).toBeVisible();
  await screens(riderPage, test.info())("desk-user-ended");

  // 이용 건 화면: 운영자가 끝낸 시각, 원장, 자전거는 사유와 함께 이용 중지.
  await card.getByRole("link", { name: `${name} 이용 건 보기` }).click();
  await expect(page.getByRole("heading", { name: "이용 건", exact: true })).toBeFocused();
  await expect(view("이용 건")).toContainText("운영자가 끝냄");
  await expect(view("이용 건")).toContainText("요금을 센 마지막 시각");
  await expect(page.locator('tr[data-ledger="prepay_approved"] td[data-label="금액"]')).toHaveText("+1,000원");
  await expect(page.getByRole("button", { name: "이용 종료", exact: true })).toHaveCount(0);
  await shot("desk-rental");
  await page.getByRole("link", { name: "자전거 보기" }).click();
  await expect(bikeRow(stuck.id).locator('td[data-label="이용 중지"]')).toContainText(`자물쇠 걸쇠가 부러져 회수함 · ${ADMIN.id} · `);
  await resumeBike(stuck, "자물쇠를 바꿈");
});

test("이용 이력은 익명으로 보이고, 누구인지는 눌러야 보이며, 본 사람이 감사 기록에 남는다", async () => {
  const shot = screens(page, test.info());
  await goTab("이용 이력");
  const rows = page.locator("tr[data-rental]");
  // 한 번에 30건씩. 앞의 시험이 모두 돌았으면 더 있고, 혼자 돌리면 한 쪽뿐이다.
  const more = page.getByRole("button", { name: "더 보기" });
  if ((await rows.count()) === 30) {
    await more.click();
    await expect.poll(() => rows.count()).toBeGreaterThan(30);
  } else await expect(more).toHaveCount(0);
  for (const u of [reporter, rider, debtor]) await expect(view("이용 이력")).not.toContainText(u.name);

  const search = page.getByRole("form", { name: "이용 이력 찾기" });
  await search.getByLabel("학번·교번").fill("99999999");
  await search.getByRole("button", { name: "찾기" }).click();
  await expect(view("이용 이력").getByRole("alert")).toBeVisible();
  await expect(rows).toHaveCount(0);

  await search.getByLabel("학번·교번").fill(rider.id);
  await search.getByLabel("자전거 번호").fill(stuck.id);
  await search.getByRole("button", { name: "찾기" }).click();
  await expect(rows).toHaveCount(1);
  await expect(rows.locator('td[data-label="상태"]')).toContainText("정산 완료");
  expect(page.url()).not.toContain(rider.id);
  await shot("desk-rentals");

  await rows.getByRole("link").click();
  const person = page.getByRole("region", { name: "이용자", exact: true });
  await expect(person).not.toContainText(rider.name);
  await person.getByRole("button", { name: "이용자 확인" }).click();
  await expect(person.getByRole("definition")).toHaveText(["학생", rider.id, rider.name]);
  const rentalId = decodeURIComponent(page.url().split("#rentals/")[1]);

  // 돌아오면 찾던 목록 그대로이고, 다시 들어가면 이름은 지워져 있다.
  await page.goBack();
  await expect(rows).toHaveCount(1);
  await rows.getByRole("link").click();
  await expect(person.getByRole("button", { name: "이용자 확인" })).toBeVisible();
  await expect(page.getByText(rider.name, { exact: true })).toHaveCount(0);

  await goTab("감사 기록");
  const entries = page.locator("tr[data-audit]");
  await expect(entries.filter({ hasText: "이용 종료" }).first()).toContainText("자물쇠 걸쇠가 부러져 회수함");
  const filter = page.getByRole("form", { name: "감사 기록 찾기" });
  await filter.getByLabel("기록 종류").selectOption({ label: "개인정보를 본 기록" });
  await filter.getByRole("button", { name: "찾기" }).click();
  const seen = entries.filter({ hasText: rentalId });
  await expect(seen).toHaveCount(1);
  await expect(seen).toHaveAttribute("data-audit", "admin.person_viewed");
  await expect(seen).toContainText(ADMIN.id);
  // 감사 기록에는 본 사람의 학번도, 찾으려고 넣은 학번도 남지 않는다.
  for (const secret of [rider.id, "99999999", rider.name]) await expect(view("감사 기록")).not.toContainText(secret);
  await shot("desk-audit");
});

test("미수금은 이용자가 낼 때까지 결제 탭에 남는다", async () => {
  const shot = screens(page, test.info());
  await goTab("결제");
  const total = page.getByTestId("unpaid-total");
  await expect(total).toHaveText("1건, 받을 추가 요금 600원");
  const row = page.locator("tr[data-rental]").filter({ hasText: unpaid.id });
  await expect(row.locator('td[data-label="요금"]')).toHaveText("1,600원");
  await expect(row.locator('td[data-label="받을 추가 요금"]')).toHaveText("600원");
  await shot("desk-payments");

  await debtorPage.getByRole("button", { name: "추가 요금 결제" }).click();
  await expect(debtorPage.getByText("반납 완료", { exact: true })).toBeVisible();
  await refresh();
  await expect(total).toHaveText("내지 않은 추가 요금이 없어요.");
  await expect(row).toHaveCount(0);
});

test("연결 장애와 배터리 부족이 이상 상황에 나오고, 나아지면 저절로 끝난다", async () => {
  const shot = screens(page, test.info());
  const down = async (value: boolean) => expect((await page.request.post(`${BASE_URL}/dev/pg/outage`, { data: { down: value } })).status()).toBe(204);
  const battery = async (percent: number) => expect((await page.request.post(`${BASE_URL}/dev/vendor/bikes/${stuck.id}/battery`, { data: { percent } })).status()).toBe(204);
  const { bikes } = (await (await page.request.get("/admin/api/v1/bikes")).json()) as { bikes: { id: string; batteryPercent: number }[] };
  const before = bikes.find((b) => b.id === stuck.id)!.batteryPercent;

  await goTab("이상 상황");
  const now = page.getByRole("region", { name: /^지금 \d+건$/ });
  const ended = page.getByRole("region", { name: "최근에 끝난 것" });
  // 앞의 시험에서 오래 탄 다른 자전거도 배터리 부족으로 나와 있을 수 있다.
  const low = (where: Locator) => where.locator('tr[data-alert="low_battery"]').filter({ hasText: stuck.id });
  // 이 화면은 저절로 다시 묻지 않는다 (볼 때마다 감사 기록에 남는다). 새로 고치며 기다린다.
  const until = (check: () => Promise<void>) =>
    expect(async () => {
      await refresh();
      await check();
    }).toPass({ timeout: 20_000, intervals: [1_000] });
  try {
    await down(true);
    await battery(15);
    await until(async () => {
      await expect(now.locator('tr[data-alert="pg_down"]')).toContainText("카드 결제(PG) 연결 끊김", { timeout: 1_000 });
      await expect(low(now)).toHaveCount(1, { timeout: 1_000 });
    });
    await shot("desk-alerts");
    await low(now).getByRole("link", { name: `자전거 ${stuck.id}` }).click();
    await expect(bikeRow(stuck.id).locator('td[data-label="배터리"]')).toHaveText("15%배터리 부족");
    expect(await bikeAvailable(stuck.id)).toBe(true); // 보여 주기만 하고 예약을 막지 않는다
  } finally {
    await down(false);
    await battery(before);
  }
  await goTab("이상 상황");
  await until(async () => {
    await expect(now.locator('tr[data-alert="pg_down"]').or(low(now))).toHaveCount(0, { timeout: 1_000 });
    await expect(low(ended).first()).toBeVisible({ timeout: 1_000 });
  });
});

test("요금 규칙은 보기만 하고, 모든 탭은 좁은 화면에서도 옆으로 넘치지 않는다", async () => {
  const shot = screens(page, test.info());
  await goTab("요금 규칙");
  const current = page.getByRole("region", { name: "지금 규칙" });
  await expect(current).toContainText("30분까지 1,000원이에요.");
  await expect(current).toContainText("30분이 넘으면 10분마다 300원이 붙고, 최대 20,000원까지만 받아요.");
  await expect(page.getByText("반영하지 못한 파일이 없어요.")).toBeVisible();
  await expect(view("요금 규칙").getByRole("textbox")).toHaveCount(0);
  await shot("desk-fees");

  for (const width of [768, 390]) {
    await page.setViewportSize({ width, height: 844 });
    for (const name of ["고장 신고", "이용 이력", "결제", "이상 상황", "요금 규칙", "감사 기록", "자전거"]) {
      await tab(name).click();
      if (name === "자전거") await expect(bikeRow(stuck.id)).toBeVisible();
      else await expect(view(name).getByText(/\d{2}:\d{2}:\d{2} 기준/)).toBeVisible();
      const over = await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth);
      expect(over, `${name} ${width}px`).toBeLessThanOrEqual(0);
      await shot(`desk-${width}-${name}`);
    }
  }
});
