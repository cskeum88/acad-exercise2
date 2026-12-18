import { expect, test, type Page } from "@playwright/test";
import { USERS, campusMap, login, mapMarker, menuItem, screenNamed, screens } from "./helpers";

// 8-3 메뉴: 아래에 늘 떠 있고, 휴대폰의 뒤로 가기가 되고, 자전거 화면이 들고 있던 것은 다른 화면을 다녀와도 그대로다.
// 학생 A 로 둘러보기만 한다. 예약하지 않는다.
const user = USERS.studentA;
const menu = (page: Page) => page.getByRole("navigation", { name: "메뉴" });

test("메뉴로 화면을 옮기고 뒤로 가기로 돌아오며, 자전거 화면은 그동안에도 이어진다", async ({ page }) => {
  await login(page, user);
  await expect(menuItem(page, "자전거")).toHaveAttribute("aria-current", "page");
  await mapMarker(page, "B002").click();
  await page.getByRole("button", { name: "예약하고 결제하기" }).scrollIntoViewIfNeeded();

  let polls = 0;
  page.on("request", (r) => {
    if (r.url().endsWith("/api/v1/rentals/current")) polls += 1;
  });
  for (const name of ["이용 내역", "적립금", "약관"] as const) {
    await menuItem(page, name).click();
    await expect(screenNamed(page, name).getByRole("heading", { level: 1 })).toBeFocused();
    await expect(menuItem(page, name)).toHaveAttribute("aria-current", "page");
    await expect(menu(page).locator("[aria-current]")).toHaveCount(1);
    await expect(campusMap(page)).toBeHidden();
    expect(await page.evaluate(() => window.scrollY)).toBe(0);
    expect(await page.getByRole("status").count()).toBeLessThanOrEqual(1); // 보이는 알림 자리는 하나뿐이다
  }
  await expect.poll(() => polls).toBeGreaterThan(1); // 숨어 있어도 3초마다 묻는다

  await page.goBack();
  await expect(screenNamed(page, "적립금")).toBeVisible();
  await page.goBack();
  await expect(screenNamed(page, "이용 내역")).toBeVisible();
  await page.goBack();
  await expect(screenNamed(page, "자전거").getByRole("heading", { level: 1 })).toBeFocused();
  await expect(mapMarker(page, "B002")).toHaveAttribute("aria-pressed", "true"); // 고른 자전거 그대로

  // 모르는 주소는 자전거 화면
  await page.goto("/#/nowhere");
  await expect(campusMap(page)).toBeVisible();
  await expect(menuItem(page, "자전거")).toHaveAttribute("aria-current", "page");
});

test.describe("좁은 휴대폰 (360px)", () => {
  test.use({ viewport: { width: 360, height: 640 } });

  test("어느 화면도 옆으로 넘치지 않고, 맨 아래 내용이 메뉴에 가리지 않는다", async ({ page }, testInfo) => {
    const shot = screens(page, testInfo);
    await login(page, user);
    await mapMarker(page, "B002").click();
    for (const name of ["자전거", "이용 내역", "적립금", "약관"] as const) {
      await menuItem(page, name).click();
      const screen = screenNamed(page, name);
      await expect(screen).toBeVisible();
      await expect(screen.getByText("불러오는 중이에요…")).toHaveCount(0);
      const at = await page.evaluate(() => {
        window.scrollTo(0, document.documentElement.scrollHeight);
        const boxes = (selector: string) => Array.from(document.querySelectorAll(selector), (e) => ({ shown: e.checkVisibility(), box: e.getBoundingClientRect() }));
        const nav = document.querySelector(".menu")!.getBoundingClientRect();
        return {
          wide: document.documentElement.scrollWidth,
          bottom: Math.max(...boxes(".screen:not([hidden]) *").map((e) => (e.shown ? e.box.bottom : 0))),
          navTop: nav.top,
          navBottom: nav.bottom,
          tab: Math.min(...boxes(".menu a").map((e) => e.box.height)),
          cut: Array.from(document.querySelectorAll(".fares dd"), (e) => ({ height: e.getBoundingClientRect().height, over: e.scrollWidth - e.clientWidth })),
        };
      });
      expect(at.wide, `${name}: 가로 넘침`).toBeLessThanOrEqual(360);
      expect(at.bottom, `${name}: 맨 아래 내용`).toBeLessThanOrEqual(at.navTop);
      expect(at.navBottom).toBe(640);
      expect(at.tab).toBeGreaterThanOrEqual(44);
      if (name === "자전거") {
        expect(at.cut).toHaveLength(4); // 예상 요금 네 칸: 한 줄에 들어가고 칸을 넘지 않는다
        for (const c of at.cut) {
          expect(c.height).toBeLessThan(30);
          expect(c.over).toBeLessThanOrEqual(0);
        }
      }
      await page.screenshot({ path: testInfo.outputPath(`narrow-${name}.png`) });
    }
    await shot("narrow-legal");
  });
});
