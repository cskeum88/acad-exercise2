import { dateTime, minutesText, reasonError, won } from "./admin";
import { faultLabel } from "./faults";
import type { EndRideRequest, FaultReport, LedgerEntry, Person, Rental, RentalSearch, RentalState } from "./types";

// 이용 이력(F23), 이용 종료(F28), 결제 취소 다시 시도의 문구와 규칙.
// 금액과 시각은 모두 서버가 준 값이다. 화면은 더하거나 빼지 않고 어느 값을 보일지만 고른다.

const STATE: Record<RentalState, string> = {
  payment_pending: "결제 확인 중",
  reserved: "예약됨",
  unlocking: "해제 요청 중",
  in_use: "이용 중",
  returning: "반납 처리 중",
  due: "미수금",
  settled: "정산 완료",
  cancelled: "취소·만료",
  refunding: "결제 취소 중",
  refunded: "결제 취소됨",
};

export const stateLabel = (s: RentalState) => STATE[s];

// 찾기의 "상태" 고르기. 상태 10개를 운영자가 묻는 말로 묶는다. 전체는 조건을 보내지 않는다.
export const STATE_GROUPS = [
  { id: "all", label: "전체", states: [] },
  { id: "going", label: "진행 중", states: ["payment_pending", "reserved", "unlocking", "in_use", "returning"] },
  { id: "due", label: "미수금", states: ["due"] },
  { id: "refunding", label: "결제 취소 중", states: ["refunding"] },
  { id: "over", label: "끝남", states: ["settled", "cancelled", "refunded"] },
] as const satisfies readonly { id: string; label: string; states: readonly RentalState[] }[];

export type StateGroup = (typeof STATE_GROUPS)[number]["id"];

export type SearchForm = { loginId: string; bikeId: string; group: StateGroup };
export const EMPTY_SEARCH: SearchForm = { loginId: "", bikeId: "", group: "all" };

// 찾기의 본문. 빈 칸은 보내지 않는다. 학번·교번은 이 본문에만 들어가고 주소나 브라우저 저장소에 남기지 않는다.
export function searchBody(form: SearchForm, before?: string): RentalSearch {
  const loginId = form.loginId.trim();
  const bikeId = form.bikeId.trim();
  const states = STATE_GROUPS.flatMap((g) => (g.id === form.group ? [...g.states] : []));
  return {
    ...(loginId && { loginId }),
    ...(bikeId && { bikeId }),
    ...(states.length > 0 && { states }),
    ...(before && { before }),
  };
}

// 이용 건 한 줄의 돈: 지금 상태에서 운영자가 먼저 알아야 할 금액.
export function moneyText(r: Rental): string {
  const back = r.creditedKrw ? `적립금 ${won(r.creditedKrw)} 돌려줌` : "";
  switch (r.state) {
    case "payment_pending":
      return `결제 전 · 선결제 ${won(r.prepayKrw)}`;
    case "due":
      return join(amount("요금", r.fareKrw), amount("내지 않은 추가 요금", r.extraKrw));
    case "settled":
      return join(amount("요금", r.fareKrw), "모두 냄");
    case "cancelled":
      return back || "낸 돈 없음";
    case "refunding":
      return join("카드 결제 취소 중", back);
    case "refunded":
      return join(r.cardKrw > 0 ? "카드 결제 취소함" : "", back);
    default: // 예약됨부터 반납 처리 중까지
      return join(`선결제 ${won(r.prepayKrw)}`, amount("지금 요금", r.currentFareKrw));
  }
}

const join = (...parts: string[]) => parts.filter(Boolean).join(" · ");
// 서버가 주지 않은 금액은 0원이라고 하지 않고 뺀다.
const amount = (label: string, krw: number | undefined) => (krw === undefined ? "" : `${label} ${won(krw)}`);

// 상태 옆에 붙는 표시. warn 은 운영자가 봐야 하는 것.
export type Mark = { text: string; warn: boolean };

export function rentalMarks(r: Rental, withFaults = true): Mark[] {
  const open = r.faultReports.filter((f) => !f.resolvedAt).length;
  return [
    r.state === "refunding" && r.refundFailedAt && { text: "취소되지 않음", warn: true },
    r.extraApprovalPending && { text: "카드 승인 기다리는 중", warn: false },
    withFaults && open > 0 && { text: `고장 신고 ${open}건`, warn: true },
    r.operatorEndedAt && { text: "운영자가 끝냄", warn: false },
  ].filter((m) => typeof m === "object");
}

export const rideText = (r: Pick<Rental, "rideMinutes">) => (r.rideMinutes === undefined ? "" : minutesText(r.rideMinutes));

const END: Record<NonNullable<Rental["endReason"]>, string> = {
  cancelled_by_user: "이용자가 예약을 취소함",
  payment_timeout: "결제 시간이 지나 취소됨",
  hold_expired: "예약 시간이 지나 만료됨",
};

// 자세히 보기의 시각들: 있는 것만, 일어난 순서로. 마감 시각은 그 마감을 기다리는 동안만 보인다.
export function rentalTimes(r: Rental): { label: string; at: string }[] {
  const waitingToRide = r.state === "reserved" || r.state === "unlocking";
  const times: { label: string; at: string | false | undefined }[] = [
    { label: "예약함", at: r.createdAt },
    { label: "결제 마감", at: r.state === "payment_pending" && r.paymentDeadline },
    { label: "결제가 끝나 예약됨", at: r.reservedAt },
    { label: "예약 유지 마감", at: waitingToRide && r.reservedUntil },
    { label: "잠금 해제 요청", at: r.unlockRequestedAt },
    { label: "이용 시작", at: r.startedAt },
    { label: r.operatorEndedAt ? "요금을 센 마지막 시각" : "자전거를 잠가 반납함", at: r.lockedAt },
    { label: "운영자가 이용을 끝냄", at: r.operatorEndedAt },
    { label: r.endReason ? END[r.endReason] : "취소·만료됨", at: r.endedAt },
    { label: "추가 요금을 카드로 냄", at: r.extraPaidAt },
    { label: "결제 취소 시작", at: r.refundRequestedAt },
    { label: "결제 취소가 확인됨", at: r.refundedAt },
  ];
  return times.flatMap(({ label, at }) => (at ? [{ label, at }] : [])).sort((a, b) => Date.parse(a.at) - Date.parse(b.at));
}

// 자세히 보기의 금액들. part: 바로 위 금액의 일부.
export type MoneyRow = { label: string; krw: number; part?: boolean; note?: string };

export function moneyRows(r: Rental): MoneyRow[] {
  const rows: (MoneyRow | false | 0 | undefined)[] = [
    { label: "선결제", krw: r.prepayKrw },
    r.creditUsedKrw > 0 && { label: "적립금으로", krw: r.creditUsedKrw, part: true },
    r.cardKrw > 0 && { label: "카드로", krw: r.cardKrw, part: true },
    r.currentFareKrw !== undefined && { label: "지금까지의 요금", krw: r.currentFareKrw },
    r.fareKrw !== undefined && { label: "확정 요금", krw: r.fareKrw },
    r.extraKrw && { label: "추가 요금", krw: r.extraKrw, part: true, note: extraNote(r) },
    r.creditedKrw && { label: "적립금으로 돌려준 금액", krw: r.creditedKrw },
  ];
  return rows.filter((row) => typeof row === "object");
}

function extraNote(r: Rental): string {
  if (r.extraPaidAt) return "카드로 냄";
  if (r.extraApprovalPending) return "카드 승인 기다리는 중";
  return r.state === "refunding" || r.state === "refunded" ? "받지 않기로 함" : "내지 않음";
}

const REFUND_REASON: Record<NonNullable<Rental["refundReason"]>, string> = {
  unlock_failed: "잠금이 풀리지 않아 결제를 취소했어요.",
  late_approval: "예약이 끝난 뒤에 카드가 승인돼 결제를 취소했어요.",
  fault_accepted: "운영자가 고장 신고를 인정해 결제를 취소하기로 했어요.",
};

// 결제 취소가 왜 시작됐고 어디까지 갔는지 한 줄씩. 결제를 취소한 건이 아니면 빈 목록.
export function refundLines(r: Rental): string[] {
  if (r.state !== "refunding" && r.state !== "refunded") return [];
  const tried = r.refundAttempts > 0 ? `PG에 ${r.refundAttempts}번 시도했어요. ` : "";
  const now =
    r.state === "refunded"
      ? "취소가 확인됐어요."
      : r.refundFailedAt
        ? `${tried}아직 취소되지 않았고 자동으로는 더 시도하지 않아요.`
        : `취소를 확인하는 중이에요. ${tried}1분마다 최대 10번 다시 시도해요.`;
  return r.refundReason ? [REFUND_REASON[r.refundReason], now] : [now];
}

export const RETRY_HINT = "PG에 먼저 묻고, 아직 승인이면 취소해요. PG 관리 화면에서 직접 취소했을 때도 눌러 주세요. 취소된 것을 확인하고 끝내요.";

export const retriedNotice = (r: Pick<Rental, "state">) =>
  r.state === "refunded" ? "결제를 모두 취소했어요." : "결제 취소를 다시 시도하고 있어요. 1분마다 최대 10번 시도해요. 잠시 뒤 새로 고침 해 주세요.";

// 원장 한 줄. + 는 받은 돈, − 는 돌려준 돈. 부호가 없으면 받을 돈이 생기거나 없어진 기록이다.
const LEDGER: Record<LedgerEntry["kind"], { label: string; sign: "+" | "−" | "" }> = {
  prepay_approved: { label: "선결제 카드 승인", sign: "+" },
  credit_used: { label: "적립금 사용", sign: "+" },
  extra_paid: { label: "추가 요금 카드 승인", sign: "+" },
  credit_earned: { label: "적립금으로 돌려줌", sign: "−" },
  prepay_refunded: { label: "선결제 카드 취소", sign: "−" },
  extra_refunded: { label: "추가 요금 카드 취소", sign: "−" },
  extra_due: { label: "받을 추가 요금 생김 (미수금)", sign: "" },
  extra_waived: { label: "추가 요금을 받지 않기로 함", sign: "" },
};

export const LEDGER_HINT = "+ 는 받은 돈, − 는 돌려준 돈이에요. 부호가 없는 줄은 받을 돈이 생기거나 없어진 기록이에요.";
export const ledgerLabel = (kind: LedgerEntry["kind"]) => LEDGER[kind].label;
export const ledgerAmount = (e: Pick<LedgerEntry, "kind" | "amountKrw">) => `${LEDGER[e.kind].sign}${won(e.amountKrw)}`;

// 이용 종료 (F28): 요금을 언제까지 셀지. 고장 신고의 번호(그 신고의 시각까지), now(지금까지), null(아직 고르지 않음).
export type EndAt = number | "now" | null;

// 이용 종료를 자물쇠보다 먼저 해야 하는 까닭. 이용 종료 버튼 옆에 늘 보인다.
export const END_FIRST_TEXT =
  "자전거를 잠그거나 자물쇠를 고치기 전에 이용 종료부터 하세요. 제조사가 잠겼다고 알리면 이용이 저절로 끝나고 그때까지의 요금이 나와요.";

export const END_EFFECT_TEXT = "제조사가 더 일찍 잠겼다고 답하면 그때까지만 세요. 자전거는 이용 중지돼요. 남은 요금은 미수금이 되고 이용자가 자기 화면에서 내요.";

export function endChoices(reports: readonly FaultReport[]): { value: number | "now"; label: string }[] {
  return [
    ...reports.filter((f) => !f.resolvedAt).map((f) => ({ value: f.id, label: `${faultLabel(f.kind)} 신고 시각까지 (${dateTime(f.reportedAt)})` })),
    { value: "now" as const, label: "지금까지" },
  ];
}

export function endRideError(until: EndAt, reason: string): string | null {
  return until === null ? "요금을 언제까지 셀지 골라 주세요." : reasonError(reason);
}

export function endRideBody(until: EndAt, reason: string): EndRideRequest {
  return { reason: reason.trim(), ...(typeof until === "number" && { faultId: until }) };
}

// 이용을 끝낸 뒤의 알림.
export function endedNotice(r: Pick<Rental, "bikeId" | "state" | "fareKrw" | "extraKrw">): string {
  const fare =
    r.fareKrw === undefined
      ? "요금을 계산하는 중이에요."
      : r.state === "due" && r.extraKrw
        ? `요금 ${won(r.fareKrw)} 가운데 ${won(r.extraKrw)}은 미수금이에요.`
        : `요금은 ${won(r.fareKrw)}이에요.`;
  return `${r.bikeId} 이용을 끝냈어요. ${fare} 자전거는 이용 중지 상태예요.`;
}

// 이용자 확인의 답. 파기했으면 null (PERSON_ERASED_TEXT 를 보인다).
export const PERSON_ERASED_TEXT = "개인정보를 파기했어요. 보관 기간이 지나 누구인지 알 수 없어요.";

export function personRows(p: Person): { label: string; text: string }[] | null {
  if (p.erased) return null;
  const student = p.kind === "student";
  return [
    { label: "구분", text: student ? "학생" : "교직원" },
    { label: student ? "학번" : "교번", text: p.loginId ?? "없음" },
    { label: "이름", text: p.name ?? "없음" },
  ];
}
