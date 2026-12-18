import { useCallback, useEffect, useState } from "react";
import campusMap from "./campus-map.json";
import { NO_LOCATION_TEXT, ROUGH_M, distanceText, onMap, placeErrorText, toMap, type MapXY } from "./place";

// 내 위치 (F02). 브라우저 안에서만 쓰고 서버로 보내지 않는다. 저장도 하지 않아 화면을 닫으면 사라진다.
export type MyPlace = { kind: "off" } | { kind: "asking" } | { kind: "failed"; text: string } | { kind: "on"; at: MapXY; accuracyM: number };

type Control = { place: MyPlace; start: () => void; stop: () => void; pretend: () => void };

// needed: 지금 화면에 내 위치가 쓰이는가. 자전거를 타는 동안은 쓸 데가 없어 배터리를 아끼려고 쉰다.
export function useMyPlace(needed: boolean): Control {
  const [watching, setWatching] = useState(false);
  const [place, setPlace] = useState<MyPlace>({ kind: "off" });

  const start = useCallback(() => {
    if (!window.isSecureContext || !("geolocation" in navigator)) {
      setPlace({ kind: "failed", text: NO_LOCATION_TEXT });
      return;
    }
    setPlace({ kind: "asking" });
    setWatching(true);
  }, []);

  const stop = useCallback(() => {
    setWatching(false);
    setPlace({ kind: "off" });
  }, []);

  // 가상 지도는 실제 장소가 아니어서 진짜 위치로는 거리를 시험할 수 없다. 첫 기준점(정문)에 있는 것으로 친다.
  const pretend = useCallback(() => {
    const { x, y } = campusMap.reference[0];
    setWatching(false);
    setPlace({ kind: "on", at: { x, y }, accuracyM: 0 });
  }, []);

  // 전에 위치를 허용한 사람은 다시 누르지 않아도 거리와 400m 경고(F05)가 보이게 한다. 허용한 적이 없으면 묻지 않는다.
  useEffect(() => {
    if (!window.isSecureContext || !("permissions" in navigator)) return;
    let left = false;
    navigator.permissions.query({ name: "geolocation" }).then(
      (p) => {
        if (p.state === "granted" && !left) start();
      },
      () => undefined,
    );
    return () => {
      left = true;
    };
  }, [start]);

  useEffect(() => {
    if (!watching || !needed) return;
    const id = navigator.geolocation.watchPosition(
      ({ coords }) => setPlace({ kind: "on", at: toMap({ lat: coords.latitude, lng: coords.longitude }), accuracyM: coords.accuracy }),
      (e) => {
        // 한 번 찾은 뒤의 일시적인 실패는 마지막 위치를 그대로 쓴다. 권한을 끄면 바로 지운다.
        setPlace((p) => (p.kind === "on" && e.code !== e.PERMISSION_DENIED ? p : { kind: "failed", text: placeErrorText(e.code) }));
      },
      { enableHighAccuracy: true, maximumAge: 10_000, timeout: 15_000 },
    );
    return () => navigator.geolocation.clearWatch(id);
  }, [watching, needed]);

  return { place, start, stop, pretend };
}

type Props = Control & { mockAllowed: boolean };

export function MyPlaceBar({ place, start, stop, pretend, mockAllowed }: Props) {
  const lost = place.kind === "failed" || (place.kind === "on" && !onMap(place.at));
  return (
    <div className="my-place">
      {place.kind === "on" ? (
        <div className="my-place-on">
          <p className="hint">{placeText(place.at, place.accuracyM)} 내 위치는 이 휴대폰 안에서만 쓰고 서버로 보내지 않아요.</p>
          <button type="button" className="link" onClick={stop}>
            위치 끄기
          </button>
        </div>
      ) : (
        <button type="button" className="secondary" disabled={place.kind === "asking"} onClick={start}>
          {place.kind === "asking" ? "위치를 찾는 중…" : "내 위치로 거리 보기"}
        </button>
      )}
      {place.kind === "failed" && (
        <p className="warn-text small" role="alert">
          {place.text}
        </p>
      )}
      {campusMap.virtual && mockAllowed && lost && (
        <button type="button" className="secondary" onClick={pretend}>
          모의: {campusMap.reference[0].name}에 있는 것으로 보기
        </button>
      )}
    </div>
  );
}

function placeText(at: MapXY, accuracyM: number): string {
  if (!onMap(at)) return "지금 캠퍼스 지도 밖에 있어요.";
  if (accuracyM > ROUGH_M) return `위치가 ${distanceText(accuracyM)}까지 어긋날 수 있어요.`;
  return "파란 점이 내 위치예요.";
}
