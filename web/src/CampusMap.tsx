import campusMap from "./campus/campus-map.json";
import mapImage from "./campus/campus-map.svg?no-inline";
import { onMap, type MapXY } from "./campus/place";
import { cssOffset, spreadMarkers } from "./mapLayout";

// 캠퍼스 지도 그림(campus/campus-map.svg)과 설명(campus/campus-map.json). 실제 지도로 바꿀 때는 이 두 파일만 바꾼다.
// 자전거 좌표(mapX, mapY)는 이 그림 위의 픽셀이다.
const { width: W, height: H } = campusMap;
// 가장자리 표시가 잘리지 않게 남기는 폭 (지도 단위). 지도 밖 자전거는 옆 자전거와 벌려 놓아도(spreadMarkers) 잘리지 않게 더 안쪽에 둔다.
const EDGE = 30;
const OUTSIDE_EDGE = 90;

// 지도 그림 밖에 있는 자전거(캠퍼스 밖 반납)는 가장 가까운 지도 가장자리에 그린다.
const ontoMap = ({ mapX, mapY }: { mapX: number; mapY: number }) => {
  const edge = onMap({ x: mapX, y: mapY }) ? EDGE : OUTSIDE_EDGE;
  return { mapX: Math.min(Math.max(mapX, edge), W - edge), mapY: Math.min(Math.max(mapY, edge), H - edge) };
};

// 지도에 올리는 자전거. 이용자 화면의 Bike 와 관리자 화면의 AdminBike 가 모두 이 모양을 갖는다.
export type MapBike = { id: string; name: string; mapX: number; mapY: number; batteryPercent: number };

// 관리자 화면: 상태마다 표시 색과 읽어 줄 이름을 따로 준다.
export type MarkerTone = { color: string; label: string };

type Props<T extends MapBike> = {
  bikes: T[];
  picked: string | null;
  highlight?: string | null; // 예약·이용 중인 내 자전거
  onPick?: (id: string) => void;
  tone?: (bike: T) => MarkerTone;
  me?: MapXY | null; // 이용자 화면: 내 위치
};

export function CampusMap<T extends MapBike>({ bikes, picked, highlight, onPick, tone, me }: Props<T>) {
  // 가까운 자전거 표시는 겹치지 않게 벌려 놓는다 (mapLayout.ts).
  const placed = spreadMarkers(bikes.map((b) => ({ id: b.id, ...ontoMap(b) })));
  return (
    <div className="map">
      <img src={mapImage} alt={campusMap.label} width={campusMap.width} height={campusMap.height} draggable={false} />
      {bikes.map((b) => {
        const on = b.id === picked || b.id === highlight;
        const at = placed.get(b.id) ?? { x: b.mapX, y: b.mapY, dx: 0, dy: 0 };
        const t = tone?.(b);
        return (
          <button
            key={b.id}
            type="button"
            className={["marker", on && "on", t && "toned"].filter(Boolean).join(" ")}
            style={{ left: cssOffset((at.x / W) * 100, at.dx), top: cssOffset((at.y / H) * 100, at.dy), background: t?.color }}
            aria-label={t ? `${b.name} ${b.id}, ${t.label}, 배터리 ${b.batteryPercent}%` : `${b.name} ${b.id}, 배터리 ${b.batteryPercent}%`}
            aria-pressed={b.id === picked}
            disabled={!onPick}
            onClick={() => onPick?.(b.id)}
          >
            <BikeIcon size={14} />
          </button>
        );
      })}
      {me && onMap(me) && <span className="me" role="img" aria-label="내 위치" style={{ left: `${(me.x / W) * 100}%`, top: `${(me.y / H) * 100}%` }} />}
    </div>
  );
}

export function BikeIcon({ size = 18 }: { size?: number }) {
  return (
    <svg width={size} height={size} viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <circle cx="5.5" cy="17" r="3.5" />
      <circle cx="18.5" cy="17" r="3.5" />
      <path d="M5.5 17l4-8h6l3 8M9.5 9L8 6H6M15.5 9l-2.5 8" />
    </svg>
  );
}
