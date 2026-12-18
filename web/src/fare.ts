import type { FeeRule, Rental } from "./api/client";
import { clock, errorText, won } from "./rental";
import type { Notice } from "./reservation";

// 3단계 반납과 요금의 화면 문구와 요금 설명 (api/openapi.yaml payExtraFare, Rental.feeRule).
// - 금액은 서버가 정한 값(fareKrw, extraKrw)을 보여 준다. 화면에서 요금을 새로 정하지 않는다.
// - 요금 설명(기본 30분 1,000원 + 추가 10분 × 2 = 600원)은 이 건에 고정된 요금 규칙과 이용 시간으로
//   다시 셈해 보고, 서버 요금과 같을 때만 보인다. 다르면 설명 없이 금액만 보인다.
// - 예약하기 전의 예상 요금은 지금 요금 규칙(getFeeRule)으로, 예약한 뒤의 설명은 그 건에 고정된 규칙(Rental.feeRule)으로 보여 준다.
// - 추가 요금은 카드로만 낸다. 승인 결과를 모르면(202) 결제 확인 중으로 기다리고, 서버 주기 작업이 마무리한다.

// 이 규칙으로 ms 만큼 탔을 때의 요금. 서버(feerule.Rule.Fare)와 같은 셈이다: 기본 시간까지는 기본 요금, 넘으면 단위마다 올림, 최대 요금까지.
export function fareAt(rule: FeeRule, ms: number): number {
  return Math.min(rule.baseKrw + unitsAt(rule, ms) * rule.unitKrw, rule.maxKrw);
}

function unitsAt(rule: FeeRule, ms: number): number {
  return Math.ceil(Math.max(0, ms - rule.baseMinutes * MINUTE) / (rule.unitMinutes * MINUTE));
}

const MINUTE = 60_000;

// 자전거를 고를 때의 예상 요금: 기본 시간, 1시간, 2시간, 최대 요금.
// 기본 시간보다 짧거나 이미 최대 요금에 닿은 시간은 뺀다 (같은 금액을 되풀이하지 않는다).
export function expectedFares(rule: FeeRule): { label: string; krw: number }[] {
  const longer = [60, 120].filter((m) => m > rule.baseMinutes && fareAt(rule, m * MINUTE) < rule.maxKrw);
  return [
    { label: `${minutesText(rule.baseMinutes)}까지`, krw: rule.baseKrw },
    ...longer.map((m) => ({ label: minutesText(m), krw: fareAt(rule, m * MINUTE) })),
    { label: "최대", krw: rule.maxKrw },
  ];
}

// 30 → "30분", 60 → "1시간", 90 → "1시간 30분"
export function minutesText(minutes: number): string {
  const h = Math.floor(minutes / 60);
  const m = minutes % 60;
  return [h > 0 && `${h}시간`, (m > 0 || h === 0) && `${m}분`].filter(Boolean).join(" ");
}

export function extraRuleText(rule: FeeRule): string {
  return `${rule.baseMinutes}분이 넘으면 ${rule.unitMinutes}분마다 ${won(rule.unitKrw)}이 붙어요.`;
}

// 타는 동안 지금 요금 아래에 붙는 한 줄: 기본 시간이 얼마나 남았는지 → 다음 요금이 언제 얼마나 붙는지 → 최대 요금.
// 남은 시간은 휴대폰 시계로 센다. 휴대폰 시계로 셈한 요금이 서버가 알려 준 지금 요금과 다르면 시계가 어긋난 것이므로
// 남은 시간을 말하지 않는다 (null). 최대 요금은 서버 금액만으로 안다.
export function nextFareText(r: Pick<Rental, "feeRule" | "startedAt" | "currentFareKrw">, nowMs: number): string | null {
  const rule = r.feeRule;
  const fare = r.currentFareKrw;
  if (fare === undefined || !r.startedAt) return null;
  if (fare >= rule.maxKrw) return `최대 요금이에요. 더 타도 ${won(rule.maxKrw)}까지만 받아요.`;
  const ridden = Math.max(0, nowMs - Date.parse(r.startedAt));
  if (fareAt(rule, ridden) !== fare) return null;
  const units = unitsAt(rule, ridden);
  const left = clock(Math.ceil(((rule.baseMinutes + units * rule.unitMinutes) * MINUTE - ridden) / 1000));
  if (units === 0) return `기본 ${rule.baseMinutes}분이 ${left} 남았어요.`;
  return `${left} 뒤에 ${won(Math.min(rule.unitKrw, rule.maxKrw - fare))}이 더 붙어요.`;
}

export type FareBreakdown = {
  summary: string; // 한 줄 설명. 예: "기본 30분 1,000원 + 추가 10분 × 2 = 600원" (뒤의 600원은 추가 요금)
  capped: string | null; // 최대 요금에 걸렸을 때의 안내
};

// 이용 시간(분, 올림)에 이 건의 요금 규칙을 적용한 설명. 서버 요금을 설명하지 못하면 null.
// 분을 올림한 이용 시간으로 셈해도 단위 수는 서버(초 단위 이용 시간)와 같다: 단위가 정수 분이기 때문이다.
export function fareBreakdown(r: Pick<Rental, "feeRule" | "rideMinutes" | "fareKrw">): FareBreakdown | null {
  const rule = r.feeRule;
  if (r.rideMinutes === undefined || r.fareKrw === undefined || rule.unitMinutes <= 0) return null;
  const units = Math.ceil(Math.max(0, r.rideMinutes - rule.baseMinutes) / rule.unitMinutes);
  const extra = units * rule.unitKrw;
  const fare = Math.min(rule.baseKrw + extra, rule.maxKrw);
  if (fare !== r.fareKrw) return null;

  const base = `기본 ${rule.baseMinutes}분 ${won(rule.baseKrw)}`;
  if (units === 0) return { summary: base, capped: null };
  return {
    summary: `${base} + 추가 ${rule.unitMinutes}분 × ${units} = ${won(extra)}`,
    capped: fare < rule.baseKrw + extra ? `최대 요금 ${won(rule.maxKrw)}까지만 받아요` : null,
  };
}

// 영수증의 추가 요금 칸에 보일 것.
//   pay: 미수금, 결제창을 보인다      waiting: 승인 결과를 기다린다
//   paid: 추가 요금을 냈다(시각 표시)  none: 추가 요금이 없다
export type ExtraView = "pay" | "waiting" | "paid" | "none";

export function extraView(r: Pick<Rental, "state" | "extraPaidAt">, approvalSent: boolean): ExtraView {
  if (r.state === "due") return approvalSent ? "waiting" : "pay";
  return r.state === "settled" && r.extraPaidAt ? "paid" : "none";
}

// 카드로 낼 추가 요금. 결제창 정보가 있으면 그 금액(PG에 맡긴 금액)을 쓴다.
export function extraAmount(r: Pick<Rental, "extraKrw" | "extraCheckout">): number {
  return r.extraCheckout?.amountKrw ?? r.extraKrw ?? 0;
}

// 한국 시각 "12월 14일 09:48". 지나간 시각이라 분 아래는 버린다 (서머타임이 없어 UTC+9 로 고정).
export function koreanDateTime(iso: string): string {
  const d = new Date(Math.floor(Date.parse(iso) / 60_000) * 60_000 + 9 * 3_600_000);
  const hh = String(d.getUTCHours()).padStart(2, "0");
  const mm = String(d.getUTCMinutes()).padStart(2, "0");
  return `${d.getUTCMonth() + 1}월 ${d.getUTCDate()}일 ${hh}:${mm}`;
}

// 운영자가 이용을 끝낸 건의 설명 (자전거를 잠글 수 없었음 등). 아니면 null.
// 요금을 센 마지막 시각(lockedAt)은 고장을 신고한 시각일 수도, 끝낸 시각일 수도 있다: 어느 쪽인지 말하지 않고 그 시각을 보인다.
export function operatorEndText(r: Pick<Rental, "endedByOperator" | "lockedAt">): string | null {
  if (!r.endedByOperator || !r.lockedAt) return null;
  return `운영자가 이용을 끝냈어요. 요금은 ${koreanDateTime(r.lockedAt)}까지만 계산했어요.`;
}

export function extraDueText(r: Pick<Rental, "extraKrw" | "extraCheckout" | "feeRule">): string {
  return `${r.feeRule.baseMinutes}분을 넘겨 탄 추가 요금 ${won(extraAmount(r))}을 내 주세요.`;
}

export const EXTRA_WAITING_TEXT = "추가 요금 결제를 확인하고 있어요. 잠시만 기다려 주세요…";

export function extraPaidNotice(r: Pick<Rental, "extraKrw">): Notice {
  return { kind: "ok", text: `추가 요금 ${won(r.extraKrw)}을 냈어요` };
}

// 추가 요금 결제의 오류 문구. 승인 결과를 기다리는 중(PAYMENT_IN_PROGRESS)은 화면이 기다림으로 바꾸므로 따로 쓴다.
const extraErrors: Record<string, string> = {
  NO_EXTRA_FARE: "낼 추가 요금이 없어요.",
  PAYMENT_IN_PROGRESS: "앞서 낸 추가 요금 결제를 확인하고 있어요. 잠시만 기다려 주세요.",
  PAYMENT_UNAVAILABLE: "지금은 결제를 받을 수 없어요. 잠시 뒤 다시 시도해 주세요.",
};

export function extraErrorText(code: string | undefined, fallback: string): string {
  return (code && extraErrors[code]) || errorText(code, fallback);
}
