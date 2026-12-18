import type { CreditEntry } from "../api/client";
import { won } from "../rental";

// 적립금 내역(F13)의 문구. 금액과 잔액은 서버(원장)의 값 그대로다.

export const CREDIT_HINT = "적립금은 다음에 결제할 때 먼저 쓰이고, 현금으로 돌려드리지 않아요.";

const reasons: Record<NonNullable<CreditEntry["reason"]>, string> = {
  cancelled_by_user: "예약을 취소해서 돌려받음",
  payment_timeout: "3분 안에 결제하지 않아 돌려받음",
  hold_expired: "예약 시간이 지나 돌려받음",
  unlock_failed: "잠금이 풀리지 않아 돌려받음",
  fault_accepted: "고장 신고가 인정돼 돌려받음",
};

export function creditReason(e: Pick<CreditEntry, "kind" | "reason">): string {
  if (e.kind === "used") return "예약할 때 사용";
  return (e.reason && reasons[e.reason]) || "돌려받음";
}

// 부호를 붙인 금액. 적립 "+1,000원", 사용 "−1,000원"
export function signedWon(e: Pick<CreditEntry, "kind" | "amountKrw">): string {
  return `${e.kind === "used" ? "−" : "+"}${won(e.amountKrw)}`;
}
