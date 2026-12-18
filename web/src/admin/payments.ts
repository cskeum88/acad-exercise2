import { won } from "./admin";
import type { Mismatch, UnpaidList } from "./types";

// 결제 탭(F24)의 문구: 미수금과 결제 불일치. 확인했다고 적어도 금액·상태·원장은 바뀌지 않는다.

export const unpaidSummary = (u: UnpaidList) => (u.total > 0 ? `${u.total}건, 받을 추가 요금 ${won(u.totalKrw)}` : "내지 않은 추가 요금이 없어요.");

// 서버는 오래된 것부터 100건까지만 준다. 다 보이면 빈 문자열.
export const unpaidCutText = (u: UnpaidList) => (u.total > u.rentals.length ? `오래된 것부터 ${u.rentals.length}건만 보여요.` : "");

const KIND: Record<Mismatch["kind"], string> = {
  pg_only: "PG에만 승인이 있음",
  ledger_only: "원장에만 결제가 있음",
  amount: "금액이 다름",
  approval_no: "승인번호가 다름",
  pg_cancelled: "PG에서만 취소됨",
  fare: "이용 건의 금액 식이 맞지 않음",
  pg_not_cancelled: "원장에는 취소인데 PG에는 승인",
};

export const mismatchLabel = (kind: Mismatch["kind"]) => KIND[kind];

// PG와 원장의 금액. 금액 식(fare)은 원장만 보고 견준 것이라 PG 금액이 없다.
export function mismatchAmounts(m: Pick<Mismatch, "kind" | "pgKrw" | "ledgerKrw">): { label: string; text: string }[] {
  const ledger = { label: "원장", text: krwOrNone(m.ledgerKrw) };
  return m.kind === "fare" ? [ledger] : [{ label: "PG", text: krwOrNone(m.pgKrw) }, ledger];
}

const krwOrNone = (krw: number | undefined) => (krw === undefined ? "없음" : won(krw));

export const CHECK_HINT = "적어도 금액과 원장은 바뀌지 않아요. 3분마다 다시 맞춰 보고, PG와 원장이 맞으면 저절로 풀려요.";
