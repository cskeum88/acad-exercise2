import { expect, test } from "@playwright/test";
import { USERS, login, mapMarker } from "./helpers";

// 거치대마다 두 대가 붙어 있어 예전에는 휴대폰에서 표시가 포개져 B001·B003·B009 를 누르면 이웃이 눌렸다.
// 이제 가까운 표시는 벌려 놓으므로(src/mapLayout.ts) 모든 표시의 가운데를 누를 수 있다. 예약은 하지 않는다.
const user = USERS.studentA;

test("휴대폰 지도에서 모든 자전거 표시의 가운데를 누를 수 있고, 붙어 있던 B001·B003·B009 도 골라진다", async ({ page }) => {
  await login(page, user);
  const markers = page.locator(".map .marker");
  await expect(markers.first()).toBeVisible();

  // 표시마다 가운데 점에서 맨 위에 있는 것이 그 표시인지 본다.
  const blocked = await markers.evaluateAll((els) =>
    els
      .filter((el) => {
        const r = el.getBoundingClientRect();
        const hit = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
        return !(hit && el.contains(hit));
      })
      .map((el) => el.getAttribute("aria-label")),
  );
  expect(blocked).toEqual([]);

  for (const [bikeId, name] of [
    ["B001", "정문 1"],
    ["B003", "도서관 1"],
    ["B009", "기숙사 1"],
  ]) {
    const marker = mapMarker(page, bikeId);
    await marker.click(); // Playwright 는 다른 표시가 가로채면 누르지 않고 기다린다
    await expect(marker).toHaveAttribute("aria-pressed", "true");
    await expect(page.locator(".card .title")).toHaveText(name);
    await expect(page.locator(".card .sub")).toHaveText(bikeId);
    await page.getByRole("button", { name: "다른 자전거 고르기" }).click();
    await expect(marker).toHaveAttribute("aria-pressed", "false");
  }
});
