// 내 위치와 거리 (F02, F05). 모든 계산은 브라우저 안에서만 한다. 내 위치는 서버로 보내지도, 저장하지도 않는다.
import campusMap from "./campus-map.json";

export type LatLng = { lat: number; lng: number };
export type MapXY = { x: number; y: number };
export type Reference = MapXY & LatLng;

const M_PER_DEG = 111_320; // 위도 1도의 길이(m). 캠퍼스 크기에서는 지구를 평면으로 봐도 된다.

// 위경도를 지도 그림의 픽셀로 바꾸는 식을 기준점에서 구한다. 기준점은 2개면 되고, 더 있으면 오차를 나눠 갖는다.
// 그림을 돌리거나 줄인 지도도 맞지만, 가로와 세로 비율이 실제와 다른 그림(약도)은 맞지 않는다.
export function geoMap(reference: readonly Reference[]): { toMap: (p: LatLng) => MapXY; pxPerM: number } {
  const n = reference.length;
  const o = reference[0];
  // 첫 기준점에서 동쪽(e)·남쪽(s)으로 몇 m 인지. 그림의 y 가 아래로 커지므로 남쪽을 +로 둔다.
  const flat = ({ lat, lng }: LatLng) => ({ e: (lng - o.lng) * M_PER_DEG * Math.cos((o.lat * Math.PI) / 180), s: (o.lat - lat) * M_PER_DEG });
  const pts = reference.map((r) => ({ ...flat(r), x: r.x, y: r.y }));
  const mean = (k: "e" | "s" | "x" | "y") => pts.reduce((sum, p) => sum + p[k], 0) / n;
  const c = { e: mean("e"), s: mean("s"), x: mean("x"), y: mean("y") };
  // 확대와 회전: x = a·e − b·s, y = b·e + a·s (최소제곱)
  let a = 0;
  let b = 0;
  let size = 0;
  for (const p of pts) {
    const [e, s, x, y] = [p.e - c.e, p.s - c.s, p.x - c.x, p.y - c.y];
    a += e * x + s * y;
    b += e * y - s * x;
    size += e * e + s * s;
  }
  if (!(size > 0)) throw new Error("campus-map.json: 서로 다른 기준점(reference)이 2개 이상 있어야 합니다");
  a /= size;
  b /= size;
  return {
    pxPerM: Math.hypot(a, b),
    toMap: (p) => {
      const q = flat(p);
      const [e, s] = [q.e - c.e, q.s - c.s];
      return { x: c.x + a * e - b * s, y: c.y + b * e + a * s };
    },
  };
}

const campus = geoMap(campusMap.reference);
export const toMap = campus.toMap;

// 지도 위 두 점 사이의 직선 거리(m)
export const distanceM = (p: MapXY, q: MapXY) => Math.hypot(p.x - q.x, p.y - q.y) / campus.pxPerM;

export const onMap = ({ x, y }: MapXY) => x >= 0 && x <= campusMap.width && y >= 0 && y <= campusMap.height;

// 거리 표기: 10m 단위, 1km 부터는 0.1km 단위. 위치 자체에 수 m 오차가 있어 "약"을 붙인다.
export function distanceText(m: number): string {
  const tens = Math.max(10, Math.round(m / 10) * 10);
  return tens < 1000 ? `약 ${tens}m` : `약 ${(tens / 1000).toFixed(1)}km`;
}

// 약 400m 이상 먼 자전거는 예약 시간(5분) 안에 걸어가기 어렵다 (F05). 예약은 막지 않고 알려만 준다.
export const FAR_M = 400;
const WALK_M_PER_MIN = 80;

// holdMinutes: 지금 요금 규칙의 예약 시간. 규칙을 받지 못했으면 시간 없이 알린다.
export function farWarning(m: number, holdMinutes?: number): string | null {
  if (m < FAR_M) return null;
  return `이 자전거는 직선으로 ${distanceText(m)} 떨어져 있어요. 걸어서 ${Math.ceil(m / WALK_M_PER_MIN)}분쯤 걸려서, 도착하기 전에 예약${holdMinutes ? `(${holdMinutes}분)` : ""}이 풀릴 수 있어요.`;
}

// 가까운 순서. 위치가 몇 m 흔들려도 줄이 자꾸 바뀌지 않게 화면에 보이는 10m 단위로 견준다. 내 위치를 모르면 받은 순서 그대로 두고 거리는 비운다.
export function nearestFirst<T extends { mapX: number; mapY: number }>(bikes: readonly T[], me: MapXY | null): { bike: T; m: number | null }[] {
  if (!me) return bikes.map((bike) => ({ bike, m: null }));
  return bikes.map((bike) => ({ bike, m: distanceM(me, { x: bike.mapX, y: bike.mapY }) })).sort((p, q) => Math.round(p.m / 10) - Math.round(q.m / 10));
}

// 이보다 오차가 크면 화면에 알린다 (건물 안에서는 수백 m 어긋나기도 한다).
export const ROUGH_M = 100;

// 위치를 얻지 못한 까닭. code 는 브라우저 GeolocationPositionError.code
export function placeErrorText(code: number): string {
  if (code === 1) return "위치 권한이 꺼져 있어요. 브라우저 설정에서 이 사이트의 위치를 허용하면 거리를 볼 수 있어요. 위치 없이도 예약할 수 있어요.";
  return "지금은 위치를 찾지 못했어요. 잠시 뒤 다시 눌러 주세요. 위치 없이도 예약할 수 있어요.";
}

export const NO_LOCATION_TEXT = "이 주소에서는 위치를 쓸 수 없어요. https 로 시작하는 주소로 열어 주세요. 위치 없이도 예약할 수 있어요.";
