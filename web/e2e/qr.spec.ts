import { execFileSync } from "node:child_process";
import path from "node:path";
import { pathToFileURL } from "node:url";
import { expect, test, type Browser, type Page } from "@playwright/test";
import { allowCamera, cameraStates, launchWithCamera, launchWithCameraDenied, watchCamera, writeVideo } from "./fakeCamera";
import { USERS, bikeListRow, cancelConfirm, creditBalance, expectStep, login, notice, screens, type DemoUser } from "./helpers";

// F09 QR 스캔으로 잠금 해제: 진짜 카메라 길(getUserMedia → 영상 → 해독)을 그대로 지난다.
// 카메라 영상은 시험이 만든 파일이다 (fakeCamera.ts). 영상마다 Chrome 을 새로 띄운다.
//
// 계정·자전거 (모두 이용을 마치고 적립금 0원으로 끝내 뒤의 시험에 남기지 않는다):
//   학생 D + B003, 학생 B + B010(취소)·B008(적립금 쓰기), 교직원 E + B001.
//   취소한 자전거는 같은 사람이 5분 동안 다시 예약할 수 없다. 학생 B는 뒤의 rental-flow 에서 B004 만 쓴다.
let browser: Browser | undefined;
test.afterEach(async () => {
  await browser?.close();
  browser = undefined;
});

const scanButton = (page: Page) => page.getByRole("button", { name: "QR 찍기", exact: true });
const scanner = (page: Page) => page.getByRole("region", { name: "자전거 QR 찍기" });
const mockUnlock = (page: Page) => page.getByRole("button", { name: "모의: 카메라 없이 잠금 풀기" });
const giveBack = (page: Page) => page.getByRole("button", { name: "반납하기 (모의: 자물쇠 잠그기)" });

// 로그인 → 예약 → 카드 결제 → 예약됨
async function reserveAndPay(page: Page, user: DemoUser, bikeId: string) {
  await login(page, user);
  await bikeListRow(page, bikeId).click();
  await page.getByRole("button", { name: "예약하고 결제하기" }).click();
  await page.getByRole("button", { name: "카드 인증하고 결제" }).click();
  await expect(scanButton(page)).toBeVisible();
}

async function expectReturned(page: Page) {
  await expect(page.getByText("반납 완료", { exact: true })).toBeVisible({ timeout: 15_000 });
}

test("예약한 자전거의 QR을 카메라로 찍으면 잠금이 풀려 이용 중이 되고 카메라가 꺼진다", async () => {
  const testInfo = test.info();
  const bikeId = "B003";
  const video = testInfo.outputPath("right-bike.y4m");
  writeVideo(video, [{ text: bikeId, seconds: 1 }]);
  browser = await launchWithCamera(video);
  const page = await browser.newPage();
  const shot = screens(page, testInfo);
  await watchCamera(page, { holdFirst: true });
  // 운영처럼 제조사가 모의 연동이 아닌 화면으로 본다: "모의:" 버튼이 없어야 한다.
  await page.route("**/api/v1/me", async (route) => {
    const res = await route.fetch();
    await route.fulfill({ response: res, json: { ...((await res.json()) as object), mockDevice: false } });
  });
  const decoderLoads: string[] = [];
  page.on("request", (r) => {
    if (/\/jsqr[^/]*\.js$/i.test(r.url())) decoderLoads.push(r.url());
  });

  await reserveAndPay(page, USERS.studentD, bikeId);
  await expect(mockUnlock(page)).toHaveCount(0);

  // 허락을 묻는 사이에 닫으면, 늦게 켜진 카메라도 바로 꺼진다.
  await scanButton(page).click();
  await expect(scanner(page)).toBeFocused();
  await expect.poll(() => cameraStates(page)).toEqual(["live"]);
  await scanner(page).getByRole("button", { name: "닫기" }).click();
  await expect(scanner(page)).toHaveCount(0);
  await expect(scanButton(page)).toBeFocused();
  await allowCamera(page);
  await expect.poll(() => cameraStates(page)).toEqual(["ended"]);
  expect(decoderLoads, "해독 코드는 QR을 읽기 시작할 때만 받는다").toEqual([]);

  // 다시 찍기 → 읽은 번호로 잠금 해제 요청이 한 번 나간다 → 이용 중
  const unlocks: unknown[] = [];
  page.on("request", (r) => {
    if (r.url().endsWith("/unlock")) unlocks.push(r.postDataJSON());
  });
  await scanButton(page).click();
  await expect(page.getByText("이용 중", { exact: true })).toBeVisible();
  await expectStep(page, "이용");
  expect(unlocks).toEqual([{ bikeId }]);
  expect(decoderLoads).toHaveLength(1);
  expect(await cameraStates(page)).toEqual(["ended", "ended"]);
  await expect(giveBack(page)).toHaveCount(0);
  await shot("qr-in-use");

  // 정리: 손으로 자물쇠를 잠근 것으로 하면(모의 제조사) 버튼 없이 반납된다.
  expect((await page.request.post(`/dev/vendor/bikes/${bikeId}/lock`)).ok()).toBe(true);
  await expectReturned(page);
});

test("자전거 QR이 아니면 알려 주고 계속 찍으며, 다른 자전거의 QR이면 오류를 보이고 예약은 남아 취소할 수 있다", async () => {
  const testInfo = test.info();
  const otherBike = "B003";
  const video = testInfo.outputPath("wrong-bike.y4m");
  writeVideo(video, [
    { text: "https://example.com", seconds: 4 },
    { text: otherBike, seconds: 4 },
  ]);
  browser = await launchWithCamera(video);
  const page = await browser.newPage();
  const shot = screens(page, testInfo);
  await watchCamera(page);
  await reserveAndPay(page, USERS.studentB, "B010");

  // 찍는 동안: 남은 시간은 보이고 다른 버튼은 숨긴다. 자전거 QR이 아닌 것은 알려 주고 계속 찍는다.
  const unlock = page.waitForRequest((r) => r.url().endsWith("/unlock"));
  await scanButton(page).click();
  await expect(scanner(page).getByRole("status")).toHaveText("자전거 QR이 아니에요. 자전거에 붙은 QR을 비춰 주세요.");
  await expect(page.locator(".countdown")).toContainText(/[45]:\d{2}/);
  await expect(page.getByRole("button", { name: "예약 취소" })).toHaveCount(0);
  await expect(mockUnlock(page)).toHaveCount(0);
  await shot("qr-not-a-bike");

  // 다른 자전거의 QR: 찍은 번호를 그대로 보내고, 서버가 거절하면 오류를 보인다.
  expect((await unlock).postDataJSON()).toEqual({ bikeId: otherBike });
  await expect(page.getByRole("alert")).toHaveText("예약한 자전거의 QR이 아니에요.");
  await expect(page.getByText("예약됨", { exact: true })).toBeVisible();
  await expect(scanButton(page)).toBeEnabled();
  expect(await cameraStates(page)).toEqual(["ended"]);
  await shot("qr-wrong-bike");

  // 다시 찍기 시작하면 앞의 오류는 사라진다.
  await scanButton(page).click();
  await expect(scanner(page)).toBeVisible();
  await expect(page.getByText("예약한 자전거의 QR이 아니에요.")).toHaveCount(0);
  await scanner(page).getByRole("button", { name: "닫기" }).click();

  // 예약은 그대로라 취소할 수 있다.
  await page.getByRole("button", { name: "예약 취소" }).click();
  await cancelConfirm(page).getByRole("button", { name: "취소하기" }).click();
  await expect(notice(page)).toHaveText("1,000원을 적립했어요");

  // 정리: 적립된 1,000원을 다른 자전거로 써서 0원으로 돌려놓는다.
  await bikeListRow(page, "B008").click();
  await page.getByRole("button", { name: "예약하고 결제하기" }).click();
  await mockUnlock(page).click();
  await giveBack(page).click();
  await expectReturned(page);
  await expect(creditBalance(page)).toHaveText("적립금 0원");
});

test("카메라 허락을 거절하면 이유와 할 일을 알려 준다", async () => {
  const testInfo = test.info();
  browser = await launchWithCameraDenied();
  const page = await browser.newPage();
  const shot = screens(page, testInfo);
  await watchCamera(page);
  await reserveAndPay(page, USERS.staffE, "B001");

  await scanButton(page).click();
  await expect(scanner(page).getByRole("alert")).toHaveText(
    "카메라 사용이 막혀 있어요. 브라우저 설정에서 이 사이트의 카메라를 허용한 뒤 다시 찍어 주세요.",
  );
  expect(await cameraStates(page)).toEqual([]);
  await shot("qr-denied");
  await page.keyboard.press("Escape");
  await expect(scanner(page)).toHaveCount(0);

  // 정리: 모의 버튼으로 잠금을 풀고 반납한다.
  await mockUnlock(page).click();
  await giveBack(page).click();
  await expectReturned(page);
});

test("인쇄용 QR 모음(make qr-sheet)의 QR은 저마다 그 자전거의 번호로 읽힌다", async ({ page }) => {
  execFileSync(process.execPath, ["scripts/qr-sheet.mjs"]);
  await page.goto(pathToFileURL(path.resolve("qr-sheet/index.html")).href);
  await page.addScriptTag({ path: "node_modules/jsqr/dist/jsQR.js" });
  const read = await page.locator("section").evaluateAll((sections) =>
    Promise.all(
      sections.map(async (s) => {
        const img = new Image();
        img.src = `data:image/svg+xml,${encodeURIComponent(s.querySelector("svg")!.outerHTML)}`;
        await img.decode();
        const ctx = Object.assign(document.createElement("canvas"), { width: 300, height: 300 }).getContext("2d")!;
        ctx.drawImage(img, 0, 0, 300, 300);
        const { jsQR } = window as unknown as { jsQR: typeof import("jsqr").default };
        return [jsQR(ctx.getImageData(0, 0, 300, 300).data, 300, 300)?.data, s.querySelector("h2")!.textContent];
      }),
    ),
  );
  const ids = ["B001", "B002", "B003", "B004", "B005", "B006", "B007", "B008", "B009", "B010"];
  expect(read).toEqual(ids.map((id) => [id, id]));
  await expect(page.locator("section").first()).toContainText("정문 1");
});
