import { describe, expect, it } from "vitest";
import { MARKER_PX, SPACING_PX, cssOffset, spreadMarkers, type MapPoint } from "./mapLayout";

// 개발용 자전거 자리 (internal/wiring/wiring.go devBikes). 거치대마다 두 대가 약 22단위 떨어져 있다.
const DEV_BIKES: MapPoint[] = [
  { id: "B001", mapX: 120, mapY: 420 },
  { id: "B002", mapX: 140, mapY: 430 },
  { id: "B003", mapX: 330, mapY: 210 },
  { id: "B004", mapX: 350, mapY: 220 },
  { id: "B005", mapX: 480, mapY: 330 },
  { id: "B006", mapX: 500, mapY: 345 },
  { id: "B007", mapX: 640, mapY: 160 },
  { id: "B008", mapX: 660, mapY: 175 },
  { id: "B009", mapX: 700, mapY: 470 },
  { id: "B010", mapX: 720, mapY: 485 },
];

// 390px 휴대폰: 화면 폭 390 - 좌우 여백 32 = 지도 358px, 지도 그림은 800단위.
const PHONE_SCALE = 358 / 800;

// 지도 폭이 scale(px/단위)일 때 표시 가운데의 화면 좌표.
function centres(points: MapPoint[], scale: number) {
  const placed = spreadMarkers(points);
  return points.map((p) => {
    const at = placed.get(p.id)!;
    return { id: p.id, x: at.x * scale + at.dx, y: at.y * scale + at.dy };
  });
}

function closestPair(points: MapPoint[], scale: number) {
  const c = centres(points, scale);
  let min = Infinity;
  for (let i = 0; i < c.length; i++) for (let j = i + 1; j < c.length; j++) min = Math.min(min, Math.hypot(c[i].x - c[j].x, c[i].y - c[j].y));
  return min;
}

describe("spreadMarkers", () => {
  it("before spreading, the two bikes at a rack overlap on a phone", () => {
    const gap = Math.hypot(140 - 120, 430 - 420) * PHONE_SCALE;
    expect(gap).toBeLessThan(MARKER_PX / 2); // 가운데가 이웃 표시 안에 들어간다
  });

  it("keeps every marker centre clear of its neighbours on a 390px phone and on a desk-sized map", () => {
    // 표시 두 개의 가운데가 지름(30px)보다 멀면 서로의 가운데를 가리지 않는다.
    expect(closestPair(DEV_BIKES, PHONE_SCALE)).toBeGreaterThanOrEqual(SPACING_PX - 0.2);
    expect(closestPair(DEV_BIKES, 1)).toBeGreaterThan(MARKER_PX);
    expect(closestPair(DEV_BIKES, 288 / 800)).toBeGreaterThan(MARKER_PX); // 320px 휴대폰
  });

  it("spreads a pair around its midpoint along the direction they already stand in", () => {
    const placed = spreadMarkers(DEV_BIKES);
    const b1 = placed.get("B001")!;
    const b2 = placed.get("B002")!;
    expect(b1).toMatchObject({ x: 130, y: 425 });
    expect(b2).toMatchObject({ x: 130, y: 425 });
    // B001 은 왼쪽 위, B002 는 오른쪽 아래에 그대로 남는다.
    expect(b1.dx).toBeLessThan(0);
    expect(b1.dy).toBeLessThan(0);
    expect(b2.dx).toBeGreaterThan(0);
    expect(b2.dy).toBeGreaterThan(0);
    expect(Math.hypot(b1.dx - b2.dx, b1.dy - b2.dy)).toBeCloseTo(SPACING_PX, 0);
  });

  it("leaves a bike alone at its own point when nothing is near", () => {
    const alone = DEV_BIKES.filter((b) => b.id !== "B003");
    expect(spreadMarkers(alone).get("B004")).toEqual({ x: 350, y: 220, dx: 0, dy: 0 });
    expect(spreadMarkers([]).size).toBe(0);
  });

  it("gives the same places whatever order the bikes come in", () => {
    const reversed = spreadMarkers([...DEV_BIKES].reverse());
    const forward = spreadMarkers(DEV_BIKES);
    for (const b of DEV_BIKES) expect(reversed.get(b.id)).toEqual(forward.get(b.id));
  });

  it("puts three or more close bikes evenly on a circle, even if they stand on the same point", () => {
    const same: MapPoint[] = [
      { id: "C2", mapX: 100, mapY: 100 },
      { id: "C1", mapX: 100, mapY: 100 },
      { id: "C3", mapX: 100, mapY: 100 },
    ];
    const placed = spreadMarkers(same);
    const pts = ["C1", "C2", "C3"].map((id) => placed.get(id)!);
    expect(pts.every((p) => p.x === 100 && p.y === 100)).toBe(true);
    expect(pts[0]).toMatchObject({ dy: 0 }); // 번호가 가장 앞선 C1 부터 오른쪽에서 시작한다
    expect(pts[0].dx).toBeGreaterThan(0);
    for (let i = 0; i < 3; i++) {
      const a = pts[i];
      const b = pts[(i + 1) % 3];
      expect(Math.hypot(a.dx - b.dx, a.dy - b.dy)).toBeCloseTo(SPACING_PX, 0);
    }
  });

  it("chains bikes that are each near the next into one group", () => {
    const chain: MapPoint[] = [
      { id: "A", mapX: 0, mapY: 0 },
      { id: "B", mapX: 50, mapY: 0 },
      { id: "C", mapX: 100, mapY: 0 },
    ];
    const placed = spreadMarkers(chain);
    expect(new Set(chain.map((p) => `${placed.get(p.id)!.x},${placed.get(p.id)!.y}`))).toEqual(new Set(["50,0"]));
    expect(spreadMarkers(chain, { near: 40 }).get("B")).toEqual({ x: 50, y: 0, dx: 0, dy: 0 });
  });
});

describe("cssOffset", () => {
  it("writes a plain percentage when there is no shift", () => {
    expect(cssOffset(15, 0)).toBe("15%");
  });
  it("adds or subtracts pixels", () => {
    expect(cssOffset(15, 17.4)).toBe("calc(15% + 17.4px)");
    expect(cssOffset(15, -19)).toBe("calc(15% - 19px)");
  });
});
