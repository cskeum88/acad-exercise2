import { describe, expect, it } from "vitest";
import campusMap from "./campus-map.json";
import { FAR_M, distanceM, distanceText, farWarning, geoMap, nearestFirst, onMap, placeErrorText, toMap, type Reference } from "./place";

const M_PER_DEG = 111_320;
const LAT0 = 36;
// 기준점 (LAT0, 128)에서 동쪽 e m, 북쪽 n m 떨어진 곳
const at = (e: number, n: number) => ({ lat: LAT0 + n / M_PER_DEG, lng: 128 + e / (M_PER_DEG * Math.cos((LAT0 * Math.PI) / 180)) });

describe("geoMap: 위경도 → 지도 그림 픽셀", () => {
  it("지금 지도의 기준점은 자기 자리(1픽셀 안)로 간다", () => {
    for (const r of campusMap.reference) {
      const p = toMap(r);
      expect(Math.hypot(p.x - r.x, p.y - r.y), r.name).toBeLessThan(1);
    }
  });

  it("북쪽이 위인 지도: 동쪽은 오른쪽, 북쪽은 위쪽이다 (기준점 2개, 2m 에 1픽셀)", () => {
    const refs: Reference[] = [
      { x: 100, y: 300, ...at(0, 0) },
      { x: 200, y: 200, ...at(200, 200) },
    ];
    const { toMap, pxPerM } = geoMap(refs);
    expect(pxPerM).toBeCloseTo(0.5, 4);
    const p = toMap(at(100, 0));
    expect(p.x).toBeCloseTo(150, 2);
    expect(p.y).toBeCloseTo(300, 2);
    const north = toMap(at(0, 100));
    expect(north.x).toBeCloseTo(100, 2);
    expect(north.y).toBeCloseTo(250, 2);
  });

  it("동쪽이 위가 되게 돌려 그린 지도도 맞는다", () => {
    // 동쪽으로 100m 가면 그림에서 100픽셀 위, 북쪽으로 100m 가면 100픽셀 왼쪽
    const refs: Reference[] = [
      { x: 500, y: 500, ...at(0, 0) },
      { x: 500, y: 400, ...at(100, 0) },
    ];
    const p = geoMap(refs).toMap(at(0, 100));
    expect(p.x).toBeCloseTo(400, 2);
    expect(p.y).toBeCloseTo(500, 2);
  });

  it("기준점이 하나뿐이거나 모두 같은 곳이면 거절한다", () => {
    const one: Reference = { x: 1, y: 1, ...at(0, 0) };
    expect(() => geoMap([one])).toThrow(/기준점/);
    expect(() => geoMap([one, { ...one, x: 5 }])).toThrow(/기준점/);
  });
});

describe("거리와 400m 경고 (F05)", () => {
  it("가상 지도는 1픽셀이 1m 다: 정문에서 공학관까지 약 680m", () => {
    expect(distanceM({ x: 115, y: 487 }, { x: 670, y: 95 })).toBeCloseTo(679.5, 0);
  });

  it.each([
    [0, "약 10m"],
    [67, "약 70m"],
    [994, "약 990m"],
    [996, "약 1.0km"],
    [12_340, "약 12.3km"],
  ])("%dm → %s", (m, text) => expect(distanceText(m)).toBe(text));

  it("400m 부터 경고하고 그보다 가까우면 경고하지 않는다", () => {
    expect(farWarning(FAR_M - 1)).toBeNull();
    expect(farWarning(FAR_M, 5)).toBe("이 자전거는 직선으로 약 400m 떨어져 있어요. 걸어서 5분쯤 걸려서, 도착하기 전에 예약(5분)이 풀릴 수 있어요.");
    expect(farWarning(679, 5)).toContain("약 680m 떨어져 있어요. 걸어서 9분쯤");
  });
  it("예약 시간은 지금 규칙의 값을 쓰고, 규칙을 모르면 시간을 말하지 않는다", () => {
    expect(farWarning(FAR_M, 10)).toContain("도착하기 전에 예약(10분)이 풀릴 수 있어요.");
    expect(farWarning(FAR_M)).toContain("도착하기 전에 예약이 풀릴 수 있어요.");
  });

  it("위치를 알면 가까운 순서, 모르면 받은 순서", () => {
    const bikes = [
      { id: "far", mapX: 700, mapY: 100 },
      { id: "near", mapX: 120, mapY: 480 },
    ];
    expect(nearestFirst(bikes, { x: 115, y: 487 }).map((b) => b.bike.id)).toEqual(["near", "far"]);
    const unknown = nearestFirst(bikes, null);
    expect(unknown.map((b) => [b.bike.id, b.m])).toEqual([
      ["far", null],
      ["near", null],
    ]);
  });

  it("10m 단위로 같은 거리면 받은 순서를 지킨다 (위치가 흔들려도 줄이 바뀌지 않게)", () => {
    const bikes = [
      { id: "a", mapX: 103, mapY: 0 },
      { id: "b", mapX: 101, mapY: 0 },
    ];
    expect(nearestFirst(bikes, { x: 0, y: 0 }).map((b) => b.bike.id)).toEqual(["a", "b"]);
  });

  it.each([
    [{ x: 0, y: 0 }, true],
    [{ x: 800, y: 560 }, true],
    [{ x: -1, y: 10 }, false],
    [{ x: 801, y: 10 }, false],
    [{ x: 10, y: -1 }, false],
    [{ x: 10, y: 561 }, false],
  ])("onMap(%o) = %s", (p, inside) => expect(onMap(p)).toBe(inside));
});

it("권한 거절과 그 밖의 실패를 다르게 알리고, 둘 다 위치 없이 예약할 수 있다고 알린다", () => {
  expect(placeErrorText(1)).toContain("권한");
  expect(placeErrorText(2)).toContain("찾지 못했어요");
  for (const code of [1, 2, 3]) expect(placeErrorText(code)).toContain("위치 없이도 예약할 수 있어요");
});
