import type { Rental } from "../api/client";
import { nextAction, won } from "../rental";
import { endNotice, extraParts, prepayParts, refundText } from "../reservation";

// 이용 내역과 영수증(F12)의 문구. 금액은 모두 서버가 준 값이고, 상태에 따라 어느 값을 보일지만 고른다.

// 목록 한 줄의 금액: 카드와 적립금에서 실제로 나간 돈, 취소됐으면 돌려받은 돈.
export function moneyText(r: Rental): string {
  const { credit } = prepayParts(r);
  const credited = r.creditedKrw ?? 0;
  switch (r.state) {
    case "payment_pending":
      return credit > 0 ? `결제 전 · 적립금 ${won(credit)} 사용` : "결제 전";
    case "due":
      return `${won(r.prepayKrw)} 결제 · 추가 요금 ${won(r.extraKrw)} 남음`;
    case "settled":
      return `${won(r.fareKrw ?? r.prepayKrw)} 결제`;
    case "cancelled":
      return credited > 0 ? `${won(credited)} 적립금으로 돌려받음` : "낸 돈 없음";
    case "refunding":
    case "refunded": {
      const { cardCancelled } = closedMoney(r);
      return [
        cardCancelled > 0 && `카드 ${won(cardCancelled)} ${r.state === "refunded" ? "취소됨" : "취소하는 중"}`,
        credited > 0 && `적립금 ${won(credited)} 돌려받음`,
      ]
        .filter(Boolean)
        .join(" · ");
    }
    default: // 예약됨부터 반납 처리 중까지: 선결제만 냈다
      return `${won(r.prepayKrw)} 결제`;
  }
}

// 자세히 보기에 나오는 시각들 (있는 것만, 일어난 순서로).
// 운영자가 이용을 끝냈으면 lockedAt 은 이용자가 잠근 시각이 아니라 요금을 센 마지막 시각이다 (fare.ts operatorEndText).
export function rentalTimes(r: Rental): { label: string; at: string }[] {
  const closed = r.endReason === "cancelled_by_user" ? "취소" : "예약이 풀림";
  return [
    { label: "예약", at: r.createdAt },
    { label: "이용 시작", at: r.startedAt },
    { label: r.endedByOperator ? "요금을 센 마지막 시각" : "반납", at: r.lockedAt },
    { label: closed, at: r.endedAt },
    { label: "결제 취소 확인", at: r.refundedAt },
  ].flatMap(({ label, at }) => (at ? [{ label, at }] : []));
}

// 취소·만료되거나 결제가 취소된 건의 설명: 왜 끝났고 돈이 어떻게 됐는지.
export function closedText(r: Rental): string {
  if (r.state !== "cancelled") return `${refundText(r)}.`;
  return r.endReason === "cancelled_by_user" ? "직접 예약을 취소했어요." : `${endNotice(r).text}.`;
}

// 취소·만료, 결제 취소된 건의 돈. 취소·만료에서 낸 돈은 돌려준 돈(creditedKrw)과 같다: 카드로 결제하기 전에 끝났으면 카드 몫은 나가지 않았다.
// 결제 취소에서 card 와 cardCancelled 는 카드로 낸 것 전부다: 선결제의 카드 몫과, 낸 추가 요금.
export type ClosedMoney = { paid: number; credit: number; card: number; credited: number; cardCancelled: number };

export function closedMoney(r: Rental): ClosedMoney {
  const { credit, card } = prepayParts(r);
  const credited = r.creditedKrw ?? 0;
  if (r.state !== "cancelled") {
    const { paid: extra } = extraParts(r);
    return { paid: r.prepayKrw + extra, credit, card: card + extra, credited, cardCancelled: card + extra };
  }
  return { paid: credited, credit: Math.min(credit, credited), card: Math.max(0, credited - credit), credited, cardCancelled: 0 };
}

// 카드 결제를 두 번(선결제, 추가 요금) 취소했으면 나눈 금액. 카드사 내역에도 두 건으로 나온다. 하나뿐이면 나누지 않는다.
export function cardCancelParts(r: Rental): { label: string; krw: number }[] {
  const parts = [
    { label: "선결제", krw: prepayParts(r).card },
    { label: "추가 요금", krw: extraParts(r).paid },
  ].filter(({ krw }) => krw > 0);
  return parts.length > 1 ? parts : [];
}

// 카드 결제 취소가 어디까지 갔는지. 끝난 시각(refundedAt)은 시각 줄에 따로 나온다.
export function cardCancelText(r: Pick<Rental, "state" | "refundDelayed">): string {
  if (r.state === "refunded") return "취소됨";
  return r.refundDelayed ? "운영자가 확인하는 중" : "취소하는 중";
}

// 자세히 보기를 어떤 모양으로 그릴지. going: 아직 진행 중이라 자전거 화면에서 이어 간다.
export function detailKind(r: Pick<Rental, "state">): "going" | "receipt" | "closed" {
  const next = nextAction(r.state);
  return next === "receipt" ? "receipt" : next === "none" ? "closed" : "going";
}

// 열어 둔 자세히 보기를 다시 물을 간격. 결제 취소 중이면 끝나는 것이 보이도록 몇 초마다, 그 밖에는 묻지 않는다 (null).
export function detailRefreshMs(state: Rental["state"] | undefined): number | null {
  return state === "refunding" ? 3000 : null;
}
