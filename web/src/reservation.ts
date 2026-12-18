import type { FeeRule, Rental } from "./api/client";
import { won } from "./rental";

// 2단계 예약 규칙의 화면 문구와 금액 계산 (api/openapi.yaml createRental·cancelRental).
// - 예약할 때 적립금을 먼저 쓰고 남은 금액(cardKrw)만 카드로 낸다. 적립금이 다 덮으면 결제창 없이 바로 예약됨.
// - 취소·만료되면 낸 금액(카드 + 적립금)을 모두 적립금으로 돌려준다. 현금으로 돌려주지 않는다.
// 금액은 원 단위 정수. 서버가 정한 값만 보여 주고 화면에서 요금을 새로 정하지 않는다.

// 화면 위쪽 알림. error 는 role="alert", 나머지는 role="status" 로 읽어 준다.
// during: 이용 건이 이 상태인 동안에만 맞는 말 (예: 타는 사람에게 "자물쇠를 잠가 주세요"). 없으면 다음 알림이 올 때까지 둔다.
export type Notice = { kind: "ok" | "warn" | "error"; text: string; during?: Rental["state"] };

// 지금 보일 알림. 그 상태가 지났으면 없다.
export function noticeNow(notice: Notice | null, state: Rental["state"] | undefined): Notice | null {
  return notice?.during && notice.during !== state ? null : notice;
}

// 선결제 중 적립금으로 낸 몫과 카드로 낼 몫.
export function prepayParts(r: Pick<Rental, "prepayKrw" | "creditUsedKrw" | "cardKrw">): { credit: number; card: number } {
  const credit = r.creditUsedKrw ?? 0;
  return { credit, card: r.cardKrw ?? Math.max(0, r.prepayKrw - credit) };
}

// 지금 취소하면 적립금으로 돌려받을 금액. 승인 전 결제 화면에서는 카드가 아직 결제되지 않아 적립금 몫만 돌려준다.
export function paidSoFar(r: Pick<Rental, "state" | "prepayKrw" | "creditUsedKrw" | "cardKrw">): number {
  switch (r.state) {
    case "payment_pending":
      return prepayParts(r).credit;
    case "reserved":
      return r.prepayKrw;
    default:
      return 0;
  }
}

// 취소 확인 문구. 5분은 재예약 제한(계정 모듈의 정해진 값)이다. 예약을 잡아 두는 시간(feeRule.holdMinutes)과는 다른 규칙이다.
export function cancelQuestion(r: Pick<Rental, "state" | "prepayKrw" | "creditUsedKrw" | "cardKrw">): string {
  const paid = paidSoFar(r);
  const money = paid > 0 ? `취소하면 낸 ${won(paid)}을 적립금으로 돌려드려요.` : "아직 낸 돈이 없어 돌려드릴 금액은 없어요.";
  return `${money} 이 자전거는 5분 동안 다시 예약할 수 없어요.`;
}

// 예약 직후 알림: 적립금으로 다 냈으면 결제창 없이 예약됨, 일부만 냈으면 나눈 금액.
export function reserveNotice(r: Pick<Rental, "state" | "prepayKrw" | "creditUsedKrw" | "cardKrw">): Notice | null {
  const { credit, card } = prepayParts(r);
  if (credit <= 0) return null;
  if (card === 0) return { kind: "ok", text: `적립금 ${won(credit)}으로 결제했어요` };
  return { kind: "ok", text: `적립금 ${won(credit)} 사용 · 카드 ${won(card)}` };
}

export function cancelDoneText(creditedKrw: number | undefined): string {
  return creditedKrw && creditedKrw > 0 ? `${won(creditedKrw)}을 적립했어요` : "예약을 취소했어요";
}

export function holdExpiredText(creditedKrw: number | undefined, rule: FeeRule): string {
  const passed = `예약 시간 ${rule.holdMinutes}분이 지나`;
  return creditedKrw && creditedKrw > 0 ? `${passed} ${won(creditedKrw)}을 적립했어요` : `${passed} 예약이 풀렸어요`;
}

// 취소·만료된 건을 알리는 문구 (endReason: 이용자 취소, 3분 안에 결제하지 못함, 예약 시간 지남).
// approvalUnknown: 카드 승인을 요청했지만 결과를 받지 못한 건(202). 나중에 승인된 것으로 밝혀지면 서버가 그 결제를 취소한다.
export function endNotice(r: Pick<Rental, "endReason" | "creditedKrw" | "feeRule">, approvalUnknown = false): Notice {
  const credited = r.creditedKrw ?? 0;
  switch (r.endReason) {
    case "cancelled_by_user":
      return { kind: "ok", text: cancelDoneText(credited) };
    case "hold_expired":
      return { kind: "warn", text: holdExpiredText(credited, r.feeRule) };
    case "payment_timeout": {
      const parts = [approvalUnknown ? "3분 안에 결제가 확인되지 않아 예약이 풀렸어요" : "3분 안에 결제하지 않아 예약이 풀렸어요"];
      if (credited > 0) parts.push(creditBackText(credited));
      if (approvalUnknown) parts.push("카드 결제가 승인됐다면 자동으로 취소돼요");
      return { kind: "warn", text: parts.join(". ") };
    }
    default:
      return { kind: "warn", text: credited > 0 ? `예약이 끝나 ${won(credited)}을 적립했어요` : "예약이 끝났어요" };
  }
}

function creditBackText(creditedKrw: number): string {
  return `쓴 적립금 ${won(creditedKrw)}은 돌려드렸어요`;
}

// 결제를 취소한 건의 추가 요금. 탄 뒤에 취소한 건(fault_accepted)에만 있다:
// 냈으면(extraPaidAt) 그 카드 결제도 취소하고(paid), 내지 않았으면 받지 않는다(waived).
export function extraParts(r: Pick<Rental, "extraKrw" | "extraPaidAt">): { paid: number; waived: number } {
  const extra = r.extraKrw ?? 0;
  return r.extraPaidAt ? { paid: extra, waived: 0 } : { paid: 0, waived: extra };
}

type Refund = Pick<
  Rental,
  "state" | "prepayKrw" | "creditUsedKrw" | "cardKrw" | "creditedKrw" | "extraKrw" | "extraPaidAt" | "refundReason" | "refundDelayed"
>;

const refundWhy: Record<NonNullable<Rental["refundReason"]>, string> = {
  unlock_failed: "잠금이 풀리지 않아 ",
  late_approval: "예약이 끝난 뒤에 카드가 승인돼 ",
  fault_accepted: "고장 신고를 인정해 ",
};

// 결제를 취소한 건을 알리는 문구 (refundReason: 잠금이 풀리지 않음, 예약이 끝난 뒤에 카드가 승인됨, 운영자가 고장 신고를 인정함).
// 카드로 낸 몫은 카드 결제를 취소하고, 적립금으로 낸 몫은 이미 돌려준 뒤다. refunding 동안에는 카드 취소가 끝났다고 하지 않는다.
export function refundText(r: Refund): string {
  const extra = extraParts(r);
  const card = prepayParts(r).card + extra.paid;
  const credited = r.creditedKrw ?? 0;
  const why = (r.refundReason && refundWhy[r.refundReason]) ?? "";
  const what = card > 0 ? `카드 결제 ${won(card)}을` : "결제를";
  const parts = [`${why}${what} ${r.state === "refunded" ? "취소했어요" : "취소하고 있어요"}`];
  if (r.state === "refunding" && r.refundDelayed) parts.push("취소가 늦어져 운영자가 확인하고 있어요");
  if (credited > 0) parts.push(creditBackText(credited));
  if (extra.waived > 0) parts.push(`내지 않은 추가 요금 ${won(extra.waived)}은 받지 않아요`);
  return parts.join(". ");
}

// 막 끝난 건의 알림. 잠금이 풀리지 않은 사람에게는 다음에 할 일도, 고장 신고가 인정된 사람에게는 보던 영수증을 다시 볼 곳도 알린다.
export function refundNotice(r: Refund): Notice {
  if (r.refundReason === "fault_accepted") return { kind: "ok", text: `${refundText(r)}. 자세한 내용은 이용 내역에서 볼 수 있어요` };
  const next = r.refundReason === "unlock_failed" ? ". 다른 자전거를 바로 예약할 수 있어요" : "";
  return { kind: "warn", text: refundText(r) + next };
}

// 취소·만료되거나 결제가 취소된 건의 알림. rental.ts nextAction 이 "none" 인 상태에 쓴다.
export function closedNotice(r: Rental, approvalUnknown = false): Notice {
  return r.state === "refunding" || r.state === "refunded" ? refundNotice(r) : endNotice(r, approvalUnknown);
}

// 취소 응답으로 보일 알림. 이미 만료된 건을 취소하면 서버는 그 만료 결과를 그대로 돌려준다.
export function cancelResultNotice(r: Pick<Rental, "endReason" | "creditedKrw" | "feeRule">): Notice {
  return r.endReason ? endNotice(r) : { kind: "ok", text: cancelDoneText(r.creditedKrw) };
}
