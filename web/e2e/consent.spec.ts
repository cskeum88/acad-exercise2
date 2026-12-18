import { expect, test, type Page } from "@playwright/test";
import {
  USERS,
  agreeToAll,
  bikeListRow,
  campusMap,
  cancelConfirm,
  consentCard,
  expectSignedIn,
  login,
  mapMarker,
  menuItem,
  notice,
  openSchoolLogin,
  screenNamed,
  screens,
  submitSchoolLogin,
} from "./helpers";
import { DEMO_PASSWORD } from "./env";

// 8-3 약관·개인정보 동의(F16). 학생 G 는 이 시험에서 처음 로그인한다 (동의한 적이 없는 사람).
// 자전거: B010 을 결제 전에 취소한다 (같은 사람만 5분 동안 못 쓴다. 학생 G 의 다른 시험은 B010 을 쓰지 않는다). 적립금은 생기지 않는다.
const user = USERS.studentG;
const bike = { id: "B010", name: "기숙사 2" };
const draftText = "아직 법률 검토를 받지 않은 초안이에요. 정식 문서는 내용이 달라질 수 있어요.";

type Doc = { kind: string; version: string; title: string; body: string[]; consentRequired: boolean; draft: boolean };
async function published(page: Page): Promise<Doc[]> {
  const res = await page.request.get("/api/v1/legal-documents");
  expect(res.status()).toBe(200);
  return ((await res.json()) as { documents: Doc[] }).documents;
}
const agreeButton = (page: Page) => consentCard(page).getByRole("button", { name: "동의하고 시작하기" });
const needed = async (page: Page) => ((await (await page.request.get("/api/v1/me")).json()) as { consentsNeeded: string[] }).consentsNeeded;

test("로그인하지 않아도 게시한 문서를 모두 읽을 수 있고, 초안이면 초안이라고 알린다", async ({ page }, testInfo) => {
  const shot = screens(page, testInfo);
  const docs = await published(page);
  expect(docs.length).toBeGreaterThan(0);
  await page.goto("/");
  await expect(page.getByText("로그인하면 학교에서 학번·교번과 이름을 받아요.")).toBeVisible();
  await page.getByRole("link", { name: "약관과 개인정보 처리방침 보기" }).click();

  const list = screenNamed(page, "약관");
  await expect(list.getByRole("heading", { level: 1 })).toBeFocused();
  await expect(list.getByRole("listitem")).toHaveCount(docs.length);
  for (const d of docs) {
    const row = list.getByRole("link", { name: new RegExp(`^${d.title}`) });
    await expect(row).toContainText(d.version);
    await expect(row.getByText("초안", { exact: true })).toHaveCount(d.draft ? 1 : 0);
  }
  await shot("legal-list");

  // 하나의 전문: 모든 문단이 그대로 나온다.
  for (const d of docs) {
    await list.getByRole("link", { name: new RegExp(`^${d.title}`) }).click();
    const doc = screenNamed(page, d.title);
    await expect(doc.getByRole("heading", { level: 1 })).toBeFocused();
    await expect(doc.locator(".document .body")).toHaveText(d.body);
    await expect(doc.getByText(draftText)).toHaveCount(d.draft ? 1 : 0);
    if (d === docs[0]) await shot("legal-document");
    await page.goBack();
    await expect(list).toBeVisible();
  }
  await list.getByRole("link", { name: "로그인 화면으로" }).click();
  await expect(page.getByRole("link", { name: "학교 계정으로 로그인" })).toBeVisible();
});

test("처음 로그인한 사람은 필수 문서에 모두 동의해야 지도가 나오고, 그 전에도 다른 메뉴와 로그아웃은 된다", async ({ page }, testInfo) => {
  const shot = screens(page, testInfo);
  const required = (await published(page)).filter((d) => d.consentRequired);
  expect(required.length).toBeGreaterThan(1);

  await openSchoolLogin(page);
  await submitSchoolLogin(page, user.id, DEMO_PASSWORD);
  await expectSignedIn(page, user);
  const card = consentCard(page);
  await expect(card).toBeVisible();
  await expect(campusMap(page)).toHaveCount(0);
  await expect(page.locator(".bike-list")).toHaveCount(0);
  await expect(card.getByRole("checkbox")).toHaveCount(required.length + 1); // 모두 동의 + 문서마다
  await expect(card.getByText("내용 읽기 (초안)")).toHaveCount(required.filter((d) => d.draft).length);
  await expect(agreeButton(page)).toBeDisabled();
  await shot("consent-card");

  // 다른 메뉴는 동의 없이도 열린다. 로그아웃도 된다.
  await menuItem(page, "이용 내역").click();
  await expect(screenNamed(page, "이용 내역").getByText("아직 이용한 자전거가 없어요.")).toBeVisible();
  await menuItem(page, "약관").click();
  await expect(screenNamed(page, "약관").getByRole("listitem").first()).toBeVisible();
  await page.getByRole("button", { name: "로그아웃" }).click();
  await expect(page.getByRole("link", { name: "로그인 화면으로" })).toBeVisible();
  expect((await page.request.get("/api/v1/me")).status()).toBe(401);
  await openSchoolLogin(page);
  await submitSchoolLogin(page, user.id, DEMO_PASSWORD);
  await expect(card).toBeVisible();

  // 그 자리에서 읽는다.
  const first = required[0];
  await card.getByText("내용 읽기").first().click();
  await expect(card.locator(".document .body").first()).toHaveText(first.body[0]);
  await shot("consent-reading");
  await card.getByText("내용 읽기").first().click();

  // 하나씩 동의: 다 하기 전에는 시작할 수 없다. "모두 동의"는 저절로 켜지고 꺼진다.
  const all = card.getByRole("checkbox", { name: "모두 동의" });
  for (const d of required) {
    await expect(agreeButton(page)).toBeDisabled();
    await card.getByRole("checkbox", { name: `(필수) ${d.title}` }).check();
  }
  await expect(all).toBeChecked();
  await expect(agreeButton(page)).toBeEnabled();
  await all.uncheck();
  await expect(agreeButton(page)).toBeDisabled();
  await expect(card.getByRole("checkbox", { name: `(필수) ${first.title}` })).not.toBeChecked();

  // 누르는 사이 문서가 새 판으로 바뀐 경우(서버의 409 를 흉내 낸다): 다시 받고 처음부터 다시 묻는다.
  const sent: unknown[] = [];
  let reloads = 0;
  page.on("request", (r) => {
    if (r.url().endsWith("/api/v1/consents")) sent.push(r.postDataJSON());
    if (r.url().endsWith("/api/v1/legal-documents")) reloads += 1;
  });
  await page.route("**/api/v1/consents", (route) => route.fulfill({ status: 409, json: { code: "DOCUMENT_CHANGED", message: "문서가 바뀌었습니다" } }), { times: 1 });
  await agreeToAll(page);
  await expect(notice(page)).toHaveText("문서가 새 판으로 바뀌었어요. 바뀐 내용을 확인하고 다시 동의해 주세요.");
  await expect(card).toBeVisible();
  await expect(all).not.toBeChecked();
  await expect(agreeButton(page)).toBeDisabled();
  expect(reloads).toBe(1);
  expect(await needed(page)).toEqual(required.map((d) => d.kind));

  // 이번에는 기록된다: 화면에 보인 문서의 종류와 판을 보낸다 → 지도.
  await agreeToAll(page);
  await expect(campusMap(page)).toBeVisible();
  await expect(card).toHaveCount(0);
  await expect(notice(page)).toHaveText("동의했어요. 이제 예약할 수 있어요.");
  expect(sent.at(-1)).toEqual({ documents: required.map(({ kind, version }) => ({ kind, version })) });
  expect(await needed(page)).toEqual([]);

  // 다시 열어도 묻지 않는다.
  await page.reload();
  await expect(campusMap(page)).toBeVisible();
  await expect(card).toHaveCount(0);
});

test("예약할 때 새 동의가 필요하다고 거절되면 동의 카드가 나오고, 이미 예약한 사람은 동의 때문에 막히지 않는다", async ({ page }) => {
  await login(page, user);
  const kinds = (await published(page)).filter((d) => d.consentRequired).map((d) => d.kind);

  // 새 판이 게시된 것처럼 서버의 답을 바꾼다: 내 정보에는 동의할 문서가 생기고, 예약은 CONSENT_REQUIRED 로 거절된다.
  const askAgain = () =>
    page.route("**/api/v1/me", async (route) => {
      const res = await route.fetch();
      await route.fulfill({ response: res, json: { ...((await res.json()) as object), consentsNeeded: kinds } });
    });
  await bikeListRow(page, bike.id).click();
  await askAgain();
  await page.route("**/api/v1/rentals", (route) => route.fulfill({ status: 403, json: { code: "CONSENT_REQUIRED", message: "x" } }), { times: 1 });
  await page.getByRole("button", { name: "예약하고 결제하기" }).click();
  await expect(consentCard(page)).toBeVisible();
  await expect(page.getByRole("alert")).toHaveText("이용약관과 개인정보 수집·이용에 동의하면 예약할 수 있어요.");
  await expect(campusMap(page)).toHaveCount(0);

  // 동의하면 고른 자전거 그대로 지도로 돌아온다.
  await page.unroute("**/api/v1/me");
  await agreeToAll(page);
  await expect(mapMarker(page, bike.id)).toHaveAttribute("aria-pressed", "true");
  await page.getByRole("button", { name: "예약하고 결제하기" }).click();
  const pay = page.getByRole("button", { name: "카드 인증하고 결제" });
  await expect(pay).toBeVisible();

  // 진행 중인 건이 있으면 동의할 문서가 남았어도 그 건의 화면이 나온다. 그 앞에 동의 카드나 지도가 스치지 않는다.
  await askAgain();
  await page.addInitScript(() => {
    const seen: string[] = [];
    Object.assign(window, { seen });
    new MutationObserver(() => {
      if (document.body.innerText.includes("약관 동의")) seen.push("consent");
      if (document.querySelector(".bike-list")) seen.push("map");
    }).observe(document, { childList: true, subtree: true });
  });
  await page.reload();
  await expect(pay).toBeVisible();
  await expect(page.getByText(bike.name, { exact: true })).toBeVisible();
  expect(await page.evaluate(() => (window as unknown as { seen: string[] }).seen)).toEqual([]);

  // 정리: 결제 전에 취소한다. 진행 중인 건이 없어지면 그때 동의를 묻는다.
  await page.getByRole("button", { name: "예약 취소" }).click();
  await cancelConfirm(page).getByRole("button", { name: "취소하기" }).click();
  await expect(notice(page)).toHaveText("예약을 취소했어요");
  await expect(consentCard(page)).toBeVisible();
});
