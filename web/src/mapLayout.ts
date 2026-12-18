// 지도 위 자전거 표시의 자리 잡기.
//
// 거치대마다 자전거가 지도 단위로 20쯤 떨어져 서 있다. 390px 휴대폰에서 지도는 약 358px 너비라
// 1단위가 0.45px쯤이고, 30px 표시 두 개가 거의 포개져 아래 표시의 가운데를 누를 수 없었다.
// 그래서 가까운 자전거끼리 묶고, 묶음의 가운데를 중심으로 표시를 픽셀 단위로 고르게 벌려 놓는다.
// 벌리는 거리를 픽셀로 정하므로 지도가 작든 크든 표시 가운데끼리는 늘 spacing 만큼 떨어진다.

export type MapPoint = { id: string; mapX: number; mapY: number };

// x, y: 표시를 붙일 지도 좌표(지도 단위). dx, dy: 거기서 벌려 놓을 거리(픽셀, 아래쪽이 +).
export type Placed = { x: number; y: number; dx: number; dy: number };

export const MARKER_PX = 30;
// 이보다 가까우면(지도 단위) 한 묶음으로 본다. 휴대폰 지도(약 0.45px/단위)에서 약 32px.
export const NEAR_UNITS = 72;
// 묶음 안에서 표시 가운데끼리의 거리(픽셀). 고른 표시(38px)가 커져도 이웃의 가운데는 가리지 않는다.
export const SPACING_PX = MARKER_PX + 8;

type Options = { near?: number; spacing?: number };

export function spreadMarkers(points: readonly MapPoint[], { near = NEAR_UNITS, spacing = SPACING_PX }: Options = {}): Map<string, Placed> {
  const out = new Map<string, Placed>();
  for (const group of clusters(points, near)) {
    if (group.length === 1) {
      const [p] = group;
      out.set(p.id, { x: p.mapX, y: p.mapY, dx: 0, dy: 0 });
      continue;
    }
    const cx = group.reduce((s, p) => s + p.mapX, 0) / group.length;
    const cy = group.reduce((s, p) => s + p.mapY, 0) / group.length;
    // 원래 놓인 방향 순서를 지킨다: 가운데에서 본 각도로 줄 세우고(같으면 번호 순), 첫 자전거의 방향부터 고르게 나눈다.
    const ordered = group
      .map((p) => ({ p, angle: Math.atan2(p.mapY - cy, p.mapX - cx) }))
      .sort((a, b) => a.angle - b.angle || a.p.id.localeCompare(b.p.id));
    const radius = spacing / (2 * Math.sin(Math.PI / group.length));
    const start = ordered[0].angle;
    ordered.forEach(({ p }, k) => {
      const t = start + (2 * Math.PI * k) / group.length;
      out.set(p.id, { x: cx, y: cy, dx: round(radius * Math.cos(t)), dy: round(radius * Math.sin(t)) });
    });
  }
  return out;
}

// 서로 near 보다 가까운 점을 잇고, 이어진 것끼리 한 묶음으로 모은다. 입력 순서를 지킨다.
function clusters(points: readonly MapPoint[], near: number): MapPoint[][] {
  const parent = points.map((_, i) => i);
  const find = (i: number): number => (parent[i] === i ? i : (parent[i] = find(parent[i])));
  for (let i = 0; i < points.length; i++) {
    for (let j = i + 1; j < points.length; j++) {
      if (Math.hypot(points[i].mapX - points[j].mapX, points[i].mapY - points[j].mapY) < near) parent[find(j)] = find(i);
    }
  }
  const groups = new Map<number, MapPoint[]>();
  points.forEach((p, i) => {
    const root = find(i);
    groups.set(root, [...(groups.get(root) ?? []), p]);
  });
  return [...groups.values()];
}

// -0 은 0 으로 (CSS 와 비교가 깔끔하도록).
const round = (v: number) => Math.round(v * 10) / 10 || 0;

// 지도 그림 안의 비율(%)에서 픽셀만큼 옮긴 CSS 길이. 예: cssOffset(15, -19) → "calc(15% - 19px)"
export function cssOffset(percent: number, px: number): string {
  if (px === 0) return `${percent}%`;
  return `calc(${percent}% ${px < 0 ? "-" : "+"} ${Math.abs(px)}px)`;
}
