import { describe, expect, it } from "vitest";
import type { Rental } from "../api/client";
import { cardCancelParts, cardCancelText, closedMoney, closedText, detailKind, detailRefreshMs, moneyText, rentalTimes } from "./history";

const feeRule = { version: 1, baseMinutes: 30, baseKrw: 1000, unitMinutes: 10, unitKrw: 300, maxKrw: 20000, holdMinutes: 5 };

// 카드로 1,000원을 낸 건. 적립금을 섞은 건은 over 로 나눈다.
function rental(state: Rental["state"], over: Partial<Rental> = {}): Rental {
  return {
    id: "r1",
    bikeId: "B002",
    state,
    createdAt: "2026-12-15T09:00:00+09:00",
    prepayKrw: 1000,
    creditUsedKrw: 0,
    cardKrw: 1000,
    paymentDeadline: "2026-12-15T09:03:00+09:00",
    feeRule,
    ...over,
  };
}
const mixed = { creditUsedKrw: 300, cardKrw: 700 };
const allCredit = { creditUsedKrw: 1000, cardKrw: 0, creditedKrw: 1000 };
// 47분을 타고 고장 신고가 인정돼 결제를 취소한 건: 요금 1,600원 = 선결제 1,000원 + 추가 요금 600원
const faulty = { refundReason: "fault_accepted", creditedKrw: 0, rideMinutes: 47, fareKrw: 1600, extraKrw: 600 } as const;
const extraPaidAt = "2026-12-15T09:52:00+09:00";

describe("moneyText", () => {
  it.each([
    [rental("payment_pending"), "결제 전"],
    [rental("payment_pending", mixed), "결제 전 · 적립금 300원 사용"],
    [rental("reserved"), "1,000원 결제"],
    [rental("in_use"), "1,000원 결제"],
    [rental("returning"), "1,000원 결제"],
    [rental("due", { fareKrw: 1600, extraKrw: 600 }), "1,000원 결제 · 추가 요금 600원 남음"],
    [rental("settled", { fareKrw: 1600, extraKrw: 600 }), "1,600원 결제"],
    [rental("settled"), "1,000원 결제"],
    [rental("cancelled", { creditedKrw: 1000 }), "1,000원 적립금으로 돌려받음"],
    [rental("cancelled", { creditedKrw: 0 }), "낸 돈 없음"],
    [rental("cancelled"), "낸 돈 없음"],
    [rental("refunding", { creditedKrw: 0 }), "카드 1,000원 취소하는 중"],
    [rental("refunded", { ...mixed, creditedKrw: 300 }), "카드 700원 취소됨 · 적립금 300원 돌려받음"],
    [rental("refunded", allCredit), "적립금 1,000원 돌려받음"],
    [rental("refunding", faulty), "카드 1,000원 취소하는 중"],
    [rental("refunded", { ...faulty, ...mixed, extraPaidAt, creditedKrw: 300 }), "카드 1,300원 취소됨 · 적립금 300원 돌려받음"],
    [rental("refunded", { ...faulty, ...allCredit }), "적립금 1,000원 돌려받음"],
  ])("$state: what left the card and the credit, or came back", (r, text) => {
    expect(moneyText(r)).toBe(text);
  });
});

describe("rentalTimes", () => {
  const labels = (r: Rental) => rentalTimes(r).map((t) => t.label);
  it("lists a ride from the reservation to the lock", () => {
    const r = rental("settled", { startedAt: "2026-12-15T09:02:00+09:00", lockedAt: "2026-12-15T09:49:00+09:00" });
    expect(rentalTimes(r)).toEqual([
      { label: "예약", at: r.createdAt },
      { label: "이용 시작", at: r.startedAt },
      { label: "반납", at: r.lockedAt },
    ]);
  });
  it("does not call it a return when the operator ended the ride", () => {
    const lockedAt = "2026-12-15T09:49:00+09:00";
    expect(rentalTimes(rental("settled", { lockedAt, endedByOperator: true }))[1]).toEqual({ label: "요금을 센 마지막 시각", at: lockedAt });
  });
  it("keeps the times of the ride when its payment was cancelled", () => {
    const ride = { startedAt: "2026-12-15T09:02:00+09:00", lockedAt: "2026-12-15T09:49:00+09:00", refundedAt: "2026-12-15T11:00:00+09:00" };
    expect(labels(rental("refunded", { ...faulty, ...ride }))).toEqual(["예약", "이용 시작", "반납", "결제 취소 확인"]);
  });
  it("names the end by its reason", () => {
    const endedAt = "2026-12-15T09:05:00+09:00";
    expect(labels(rental("cancelled", { endedAt, endReason: "cancelled_by_user" }))).toEqual(["예약", "취소"]);
    expect(labels(rental("cancelled", { endedAt, endReason: "hold_expired" }))).toEqual(["예약", "예약이 풀림"]);
  });
  it("shows when the cancelled payment was confirmed", () => {
    expect(labels(rental("refunding"))).toEqual(["예약"]);
    expect(labels(rental("refunded", { refundedAt: "2026-12-15T09:05:00+09:00" }))).toEqual(["예약", "결제 취소 확인"]);
  });
});

describe("closedText", () => {
  it("says why the reservation ended", () => {
    expect(closedText(rental("cancelled", { endReason: "cancelled_by_user", creditedKrw: 1000 }))).toBe("직접 예약을 취소했어요.");
    expect(closedText(rental("cancelled", { endReason: "hold_expired", creditedKrw: 1000 }))).toBe("예약 시간 5분이 지나 1,000원을 적립했어요.");
    expect(closedText(rental("cancelled", { endReason: "payment_timeout", creditedKrw: 0 }))).toBe("3분 안에 결제하지 않아 예약이 풀렸어요.");
  });
  it("says why the payment was cancelled, without what to do next", () => {
    expect(closedText(rental("refunded", { refundReason: "unlock_failed", creditedKrw: 0 }))).toBe("잠금이 풀리지 않아 카드 결제 1,000원을 취소했어요.");
    expect(closedText(rental("refunding", { refundReason: "unlock_failed", refundDelayed: true }))).toBe(
      "잠금이 풀리지 않아 카드 결제 1,000원을 취소하고 있어요. 취소가 늦어져 운영자가 확인하고 있어요.",
    );
  });
});

describe("closedText after a fault report was accepted", () => {
  it("says what was cancelled, given back and no longer collected", () => {
    expect(closedText(rental("refunded", { ...faulty, ...mixed, creditedKrw: 300 }))).toBe(
      "고장 신고를 인정해 카드 결제 700원을 취소했어요. 쓴 적립금 300원은 돌려드렸어요. 내지 않은 추가 요금 600원은 받지 않아요.",
    );
  });
});

describe("closedMoney", () => {
  it("splits what was paid and given back on a cancel", () => {
    expect(closedMoney(rental("cancelled", { ...mixed, creditedKrw: 1000 }))).toEqual({ paid: 1000, credit: 300, card: 700, credited: 1000, cardCancelled: 0 });
  });
  it("does not count the card when the reservation ended before the payment", () => {
    expect(closedMoney(rental("cancelled", { ...mixed, creditedKrw: 300 }))).toEqual({ paid: 300, credit: 300, card: 0, credited: 300, cardCancelled: 0 });
    expect(closedMoney(rental("cancelled"))).toEqual({ paid: 0, credit: 0, card: 0, credited: 0, cardCancelled: 0 });
  });
  it("cancels the card part and gives the credit part back on a refund", () => {
    expect(closedMoney(rental("refunded", { ...mixed, creditedKrw: 300 }))).toEqual({ paid: 1000, credit: 300, card: 700, credited: 300, cardCancelled: 700 });
  });
  it("counts an extra fare as paid and cancelled only when it was paid", () => {
    expect(closedMoney(rental("refunded", { ...faulty, ...mixed, creditedKrw: 300, extraPaidAt }))).toEqual({
      paid: 1600,
      credit: 300,
      card: 1300,
      credited: 300,
      cardCancelled: 1300,
    });
    expect(closedMoney(rental("refunding", faulty))).toEqual({ paid: 1000, credit: 0, card: 1000, credited: 0, cardCancelled: 1000 });
    expect(closedMoney(rental("refunded", { ...faulty, ...allCredit }))).toEqual({ paid: 1000, credit: 1000, card: 0, credited: 1000, cardCancelled: 0 });
  });
  it("gives back all that was paid", () => {
    const { paid, credited, cardCancelled } = closedMoney(rental("refunded", { ...faulty, ...allCredit, extraPaidAt }));
    expect([paid, credited + cardCancelled]).toEqual([1600, 1600]);
  });
});

describe("cardCancelParts", () => {
  it("splits the card cancel when two card payments were cancelled", () => {
    expect(cardCancelParts(rental("refunded", { ...faulty, ...mixed, extraPaidAt }))).toEqual([
      { label: "선결제", krw: 700 },
      { label: "추가 요금", krw: 600 },
    ]);
  });
  it("does not split a single card payment, or none", () => {
    expect(cardCancelParts(rental("refunded", faulty))).toEqual([]);
    expect(cardCancelParts(rental("refunded", { ...faulty, ...allCredit, extraPaidAt }))).toEqual([]);
    expect(cardCancelParts(rental("refunded", { ...faulty, ...allCredit }))).toEqual([]);
  });
});

describe("cardCancelText", () => {
  it("says how far the card cancel got", () => {
    expect(cardCancelText({ state: "refunding" })).toBe("취소하는 중");
    expect(cardCancelText({ state: "refunding", refundDelayed: true })).toBe("운영자가 확인하는 중");
    expect(cardCancelText({ state: "refunded", refundDelayed: false })).toBe("취소됨");
  });
});

describe("detailKind and detailRefreshMs", () => {
  it("shows a receipt after a ride, the end of one that was cancelled or refunded, and the way back for one going on", () => {
    expect(detailKind({ state: "settled" })).toBe("receipt");
    expect(detailKind({ state: "due" })).toBe("receipt");
    expect(["cancelled", "refunding", "refunded"].map((state) => detailKind({ state: state as Rental["state"] }))).toEqual(["closed", "closed", "closed"]);
    expect(["payment_pending", "reserved", "unlocking", "in_use", "returning"].map((state) => detailKind({ state: state as Rental["state"] }))).toEqual(
      Array(5).fill("going"),
    );
  });
  it("asks again only while a payment is being cancelled", () => {
    expect(detailRefreshMs("refunding")).toBe(3000);
    expect(detailRefreshMs("refunded")).toBeNull();
    expect(detailRefreshMs(undefined)).toBeNull();
  });
});
