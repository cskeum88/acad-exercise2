import { describe, expect, it } from "vitest";
import { QUIET_ZONE, qrShape } from "./qr";

const URI = "otpauth://totp/CampusMobility:admin?secret=JBSWY3DPEHPK3PXP&issuer=CampusMobility&algorithm=SHA1&digits=6&period=30";

// 경로 "M{x} {y}h{w}v1h-{w}z" 를 칸 좌표로 펼친다.
function darkCells(d: string): Set<string> {
  const cells = new Set<string>();
  for (const m of d.matchAll(/M(\d+) (\d+)h(\d+)v1h-\3z/g)) {
    const [x, y, w] = [Number(m[1]), Number(m[2]), Number(m[3])];
    for (let i = 0; i < w; i++) cells.add(`${x + i},${y}`);
  }
  return cells;
}

describe("qrShape", () => {
  it("draws the whole code with a 4-module quiet zone around it", () => {
    const { size, d } = qrShape(URI);
    // 이 길이의 주소는 버전 5~7 (37~45칸) + 테두리 8칸
    expect(size).toBeGreaterThanOrEqual(37 + 2 * QUIET_ZONE);
    expect(size).toBeLessThanOrEqual(45 + 2 * QUIET_ZONE);
    expect((size - 2 * QUIET_ZONE - 17) % 4).toBe(0); // QR 크기는 17 + 4×버전
    const cells = darkCells(d);
    // 테두리 안에는 아무것도 없다
    for (const c of cells) {
      const [x, y] = c.split(",").map(Number);
      expect(x).toBeGreaterThanOrEqual(QUIET_ZONE);
      expect(y).toBeGreaterThanOrEqual(QUIET_ZONE);
      expect(x).toBeLessThan(size - QUIET_ZONE);
      expect(y).toBeLessThan(size - QUIET_ZONE);
    }
  });

  it("has the three corner finder squares a phone camera looks for", () => {
    const { size, d } = qrShape(URI);
    const cells = darkCells(d);
    const n = size - 2 * QUIET_ZONE;
    for (const [ox, oy] of [
      [0, 0],
      [n - 7, 0],
      [0, n - 7],
    ]) {
      // 7×7 바깥 고리는 검고, 그 안쪽 고리는 희고, 가운데 3×3 은 검다
      for (let i = 0; i < 7; i++) {
        expect(cells.has(`${QUIET_ZONE + ox + i},${QUIET_ZONE + oy}`)).toBe(true);
        expect(cells.has(`${QUIET_ZONE + ox},${QUIET_ZONE + oy + i}`)).toBe(true);
      }
      expect(cells.has(`${QUIET_ZONE + ox + 1},${QUIET_ZONE + oy + 1}`)).toBe(false);
      expect(cells.has(`${QUIET_ZONE + ox + 3},${QUIET_ZONE + oy + 3}`)).toBe(true);
    }
  });

  it("is the same for the same address and differs for another secret", () => {
    expect(qrShape(URI)).toEqual(qrShape(URI));
    expect(qrShape(URI.replace("JBSWY3DPEHPK3PXP", "KRSXG5CTMVRXEZLU")).d).not.toBe(qrShape(URI).d);
  });
});
