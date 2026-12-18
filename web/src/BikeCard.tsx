import { useId } from "react";
import type { Bike, FeeRule } from "./api/client";
import { distanceText, farWarning, onMap } from "./campus/place";
import { expectedFares, extraRuleText, minutesText } from "./fare";
import type { reservePause } from "./outage";
import { won } from "./rental";

type Props = {
  bike: Bike;
  distanceM: number | null; // 내 위치를 모르면 null
  rule: FeeRule | null; // 지금 요금 규칙. 받지 못했으면 null 이고, 그때는 금액을 보이지 않는다
  balance: number; // 적립금 잔액
  pause: ReturnType<typeof reservePause>;
  busy: boolean;
  onReserve: () => void;
  onBack: () => void;
};

// 고른 자전거의 자세히 보기(F04): 배터리, 거리, 예상 요금, 예약 버튼.
export function BikeCard({ bike, distanceM, rule, balance, pause, busy, onReserve, onBack }: Props) {
  const id = useId();
  const tooFar = distanceM === null ? null : farWarning(distanceM, rule?.holdMinutes);
  return (
    <div className="card">
      <div className="card-head">
        <span className="title">{bike.name}</span>
        <span className="sub">{bike.id}</span>
      </div>
      <div className="battery">
        <div className="row">
          <span>배터리</span>
          <span>{bike.batteryPercent}%</span>
        </div>
        <div className="meter">
          <div className={bike.batteryPercent < 50 ? "low" : ""} style={{ width: `${bike.batteryPercent}%` }} />
        </div>
      </div>
      {distanceM === null ? (
        <p className="hint">내 위치를 켜면 이 자전거까지의 거리를 볼 수 있어요.</p>
      ) : (
        <div className="row">
          <span>여기서 거리</span>
          <span>{distanceText(distanceM)}</span>
        </div>
      )}
      {!onMap({ x: bike.mapX, y: bike.mapY }) && (
        <p className="hint">이 자전거는 캠퍼스 지도 밖에 있어요. 지도에는 가장 가까운 가장자리에 표시했어요.</p>
      )}
      {tooFar && <p className="message warn far">{tooFar}</p>}
      {rule ? (
        <>
          <div className="fares" role="group" aria-labelledby={`${id}-f`}>
            <p id={`${id}-f`} className="hint">
              예상 요금
            </p>
            <dl>
              {expectedFares(rule).map(({ label, krw }) => (
                <div key={label}>
                  <dt>{label}</dt>
                  <dd>{won(krw)}</dd>
                </div>
              ))}
            </dl>
          </div>
          <p className="body">
            {minutesText(rule.baseMinutes)} 요금 {won(rule.baseKrw)}을 먼저 내요. {extraRuleText(rule)} 결제 후 {rule.holdMinutes}분 동안 이 자전거를 잡아 둡니다.
          </p>
        </>
      ) : (
        <p className="body">지금은 요금을 불러오지 못했어요. 낼 금액은 예약한 뒤 결제하기 전에 보여 드려요.</p>
      )}
      <p className="hint">
        {balance > 0 ? `적립금 ${won(balance)}을 먼저 쓰고 모자란 만큼만 카드로 내요. ` : ""}
        취소하거나 {rule ? `${rule.holdMinutes}분 안에` : "예약 시간 안에"} 타지 않으면 낸 돈은 적립금으로 돌려드려요.
      </p>
      {pause && (
        <p id={`${id}-p`} className="warn-text small">
          {pause.reason}
        </p>
      )}
      <button type="button" disabled={busy || pause !== null} aria-describedby={pause ? `${id}-p` : undefined} onClick={onReserve}>
        예약하고 결제하기
      </button>
      <button type="button" className="secondary" onClick={onBack}>
        다른 자전거 고르기
      </button>
    </div>
  );
}
