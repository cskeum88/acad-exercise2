import type { Rental, RentalState } from "./api/client";

// 화면이 상태마다 보여 줄 문구와 다음 행동. 상태 10개는 architecture.md 6.5.
export type NextAction = "pay" | "unlock" | "wait" | "ride" | "receipt" | "none";

const labels: Record<RentalState, string> = {
  payment_pending: "결제 확인 중",
  reserved: "예약됨",
  unlocking: "잠금 해제 중",
  in_use: "이용 중",
  returning: "반납 처리 중",
  due: "추가 요금 있음",
  settled: "반납 완료",
  cancelled: "취소·만료",
  refunding: "결제 취소 중",
  refunded: "결제 취소됨",
};

export function stateLabel(state: RentalState): string {
  return labels[state];
}

// 이용 건에 붙이는 상태 이름. 운영자가 이용을 끝낸 건(endedByOperator)은 이용자가 반납한 것이 아니다.
export function rentalLabel(r: Pick<Rental, "state" | "endedByOperator">): string {
  return r.state === "settled" && r.endedByOperator ? "이용 종료" : stateLabel(r.state);
}

// 시스템이 일하는 동안의 한 줄 (nextAction 이 "wait" 인 상태).
export function waitText(r: Pick<Rental, "state" | "endedByOperator">): string {
  switch (r.state) {
    case "payment_pending":
      return "결제 결과를 확인하고 있어요…";
    case "unlocking":
      return "잠금을 푸는 중이에요…";
    case "returning":
      return r.endedByOperator ? "운영자가 이용을 끝냈어요. 요금을 정하고 있어요…" : "반납을 확인하고 요금을 정하고 있어요…";
    default:
      return "처리하고 있어요…";
  }
}

export function nextAction(state: RentalState, approvalRequested = false): NextAction {
  switch (state) {
    case "payment_pending":
      return approvalRequested ? "wait" : "pay";
    case "reserved":
      return "unlock";
    case "unlocking":
    case "returning":
      return "wait";
    case "in_use":
      return "ride";
    case "settled":
    case "due":
      return "receipt";
    default: // cancelled, refunding, refunded: 이용자가 기다리거나 낼 돈이 없다. 알림을 보이고 지도로 돌아간다
      return "none";
  }
}

// 기다리는 상태는 1초마다, 나머지는 3초마다 다시 묻는다 (architecture.md 8장).
// waiting: 상태는 그대로지만 바깥 결과를 기다리는 중 (미수금에서 추가 요금 승인 결과를 기다림).
export function pollInterval(state: RentalState | undefined, waiting = false): number {
  return waiting || state === "unlocking" || state === "payment_pending" || state === "returning" ? 1000 : 3000;
}

// 잠금이 15초 넘게 풀리지 않으면 덧붙이는 안내. 1분이 지났을 때 제조사가 "잠겨 있다"고 답하면 서버가 결제를 취소한다.
// 75초가 지나도 기다리는 중이면 제조사가 답하지 않은 것이다: 서버는 아무것도 정하지 않고 1분마다 다시 묻는다.
// 시간에 따라 바뀌는 글자를 넣지 않는다: 화면 낭독기가 안내마다 한 번만 읽는다.
export const UNLOCK_SLOW_MS = 15_000;
export const UNLOCK_NO_ANSWER_MS = 75_000;

export function unlockSlowText(state: RentalState, waitedMs: number): string | null {
  if (state !== "unlocking" || waitedMs < UNLOCK_SLOW_MS) return null;
  if (waitedMs < UNLOCK_NO_ANSWER_MS) return "1분 안에 잠금이 풀리지 않으면 결제는 자동으로 취소돼요.";
  return "자전거 회사가 아직 답하지 않아 1분마다 다시 확인하고 있어요. 잠금이 풀리지 않았다면 답이 오는 대로 결제는 자동으로 취소돼요.";
}

// 남은 시간을 m:ss 로. 지났으면 0:00.
export function remaining(deadlineIso: string, nowMs: number): string {
  const left = Math.max(0, Math.floor((Date.parse(deadlineIso) - nowMs) / 1000));
  return clock(left);
}

// 지난 시간을 m:ss (1시간부터 h:mm:ss) 로.
export function elapsed(startIso: string, nowMs: number): string {
  return clock(Math.max(0, Math.floor((nowMs - Date.parse(startIso)) / 1000)));
}

export function clock(totalSeconds: number): string {
  const h = Math.floor(totalSeconds / 3600);
  const m = Math.floor((totalSeconds % 3600) / 60);
  const s = String(totalSeconds % 60).padStart(2, "0");
  return h > 0 ? `${h}:${String(m).padStart(2, "0")}:${s}` : `${m}:${s}`;
}

// 금액은 원 단위 정수. 1000 → "1,000원"
export function won(amount: number | undefined): string {
  return `${(amount ?? 0).toLocaleString("ko-KR")}원`;
}

// 진행 단계 표시: 예약·결제 → 잠금 해제 → 이용 → 반납 → 정산
export type StepStatus = "done" | "now" | "todo";
export const STEP_LABELS = ["예약·결제", "잠금 해제", "이용", "반납", "정산"] as const;

const stepOf: Partial<Record<RentalState, number>> = {
  payment_pending: 0,
  reserved: 1,
  unlocking: 1,
  in_use: 2,
  returning: 3,
  due: 4,
  settled: 5,
  // 결제를 취소한 건은 거기서 끝났다: 지금 단계가 없다.
  refunding: -1,
  refunded: -1,
};

export function progress(state: RentalState): StepStatus[] {
  const at = stepOf[state] ?? 0;
  return STEP_LABELS.map((_, i) => (i < at ? "done" : i === at ? "now" : "todo"));
}

// 남은 초. 지났으면 0. 예약 시간과 결제 시간이 끝났는지 볼 때 쓴다.
export function secondsLeft(deadlineIso: string, nowMs: number): number {
  return Math.max(0, Math.ceil((Date.parse(deadlineIso) - nowMs) / 1000));
}

// 한국 시각 HH:MM. 초가 있으면 다음 분으로 올린다 ("14:05:30부터" → "14:06부터": 그 분이 되면 확실히 된다).
// 한국은 서머타임이 없어 UTC+9 로 고정해 계산한다. 휴대폰 시간대 설정과 상관없다.
export function koreanClock(iso: string): string {
  const ms = Math.ceil(Date.parse(iso) / 60_000) * 60_000 + 9 * 3_600_000;
  const d = new Date(ms);
  return `${String(d.getUTCHours()).padStart(2, "0")}:${String(d.getUTCMinutes()).padStart(2, "0")}`;
}

// 오류 코드를 화면 문구로. 모르는 코드는 서버 문구를 그대로 쓴다.
const errorTexts: Record<string, string> = {
  BIKE_TAKEN: "다른 분이 먼저 예약했어요. 다른 자전거를 골라 주세요.",
  BIKE_UNAVAILABLE: "지금은 쓸 수 없는 자전거예요. 다른 자전거를 골라 주세요.",
  ALREADY_RENTING: "이미 진행 중인 예약이 있어요.",
  UNPAID_FARE: "내지 않은 추가 요금이 있어요. 추가 요금을 내면 바로 예약할 수 있어요.",
  RESERVATIONS_PAUSED: "연결 문제로 예약하지 못했어요. 돈은 나가지 않았어요. 잠시 뒤 다시 시도해 주세요.",
  CONSENT_REQUIRED: "이용약관과 개인정보 수집·이용에 동의하면 예약할 수 있어요.",
  OUTSIDE_HOURS: "예약은 공휴일을 뺀 평일 오전 8시부터 오후 10시 전까지 할 수 있어요. 반납은 언제나 돼요.",
  PAYMENT_DECLINED: "카드 결제가 승인되지 않았어요. 다시 시도해 주세요.",
  PAYMENT_DEADLINE_PASSED: "결제 시간 3분이 지났어요.",
  PAYMENT_IN_PROGRESS: "카드 결제를 확인하고 있어서 지금은 취소할 수 없어요. 잠시 뒤 다시 눌러 주세요.",
  RESERVATION_EXPIRED: "예약 시간이 지났어요.",
  WRONG_BIKE: "예약한 자전거의 QR이 아니에요.",
  UNAUTHENTICATED: "로그인이 필요해요.",
};

// retryAt: RESERVE_COOLDOWN 일 때 다시 예약할 수 있는 시각 (Error.retryAt)
export function errorText(code: string | undefined, fallback: string, retryAt?: string): string {
  if (code === "RESERVE_COOLDOWN") {
    const when = retryAt ? `${koreanClock(retryAt)}부터` : "5분 뒤에";
    return `방금 취소·만료한 자전거예요. ${when} 다시 예약할 수 있어요 (다른 자전거는 바로 돼요).`;
  }
  return (code && errorTexts[code]) || fallback;
}
