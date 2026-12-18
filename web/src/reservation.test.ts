import { describe, expect, it } from "vitest";
import type { Rental } from "./api/client";
import {
  cancelDoneText,
  cancelQuestion,
  cancelResultNotice,
  closedNotice,
  endNotice,
  extraParts,
  holdExpiredText,
  noticeNow,
  paidSoFar,
  prepayParts,
  refundNotice,
  refundText,
  reserveNotice,
} from "./reservation";

const feeRule = { version: 1, baseMinutes: 30, baseKrw: 1000, unitMinutes: 10, unitKrw: 300, maxKrw: 20000, holdMinutes: 5 };

// 시험용 이용 건. 30분 선결제 1,000원.
function rental(over: Partial<Rental>): Rental {
  return {
    id: "r1",
    bikeId: "B002",
    state: "payment_pending",
    createdAt: "2026-12-10T09:00:00+09:00",
    prepayKrw: 1000,
    paymentDeadline: "2026-12-10T09:03:00+09:00",
    feeRule,
    ...over,
  };
}

describe("noticeNow", () => {
  const todo = { kind: "ok", text: "자물쇠를 잠가 주세요", during: "in_use" } as const;
  it("drops what to do during a ride once the ride is over", () => {
    expect(noticeNow(todo, "in_use")).toBe(todo);
    expect(noticeNow(todo, "returning")).toBeNull();
    expect(noticeNow(todo, undefined)).toBeNull();
  });
  it("keeps any other notice", () => {
    const plain = { kind: "ok", text: "추가 요금을 냈어요" } as const;
    expect(noticeNow(plain, "settled")).toBe(plain);
    expect(noticeNow(null, "settled")).toBeNull();
  });
});

describe("prepayParts", () => {
  it("splits the prepayment into credit and card", () => {
    expect(prepayParts(rental({ creditUsedKrw: 400, cardKrw: 600 }))).toEqual({ credit: 400, card: 600 });
  });
  it("is all card when no credit was used (older server without the fields)", () => {
    expect(prepayParts(rental({}))).toEqual({ credit: 0, card: 1000 });
  });
  it("works the card part out from the prepayment when cardKrw is missing, never below zero", () => {
    expect(prepayParts(rental({ creditUsedKrw: 300 }))).toEqual({ credit: 300, card: 700 });
    expect(prepayParts(rental({ creditUsedKrw: 1200 }))).toEqual({ credit: 1200, card: 0 });
  });
});

describe("paidSoFar", () => {
  it("counts only the credit before the card is approved", () => {
    expect(paidSoFar(rental({ creditUsedKrw: 400, cardKrw: 600 }))).toBe(400);
    expect(paidSoFar(rental({}))).toBe(0);
  });
  it("counts the whole prepayment once reserved", () => {
    expect(paidSoFar(rental({ state: "reserved", creditUsedKrw: 400, cardKrw: 600 }))).toBe(1000);
  });
  it("is zero for states that cannot be cancelled", () => {
    expect(paidSoFar(rental({ state: "in_use" }))).toBe(0);
  });
});

describe("cancelQuestion", () => {
  it("says how much goes back as credit and that the bike is blocked for 5 minutes", () => {
    expect(cancelQuestion(rental({ state: "reserved" }))).toBe(
      "취소하면 낸 1,000원을 적립금으로 돌려드려요. 이 자전거는 5분 동안 다시 예약할 수 없어요.",
    );
  });
  it("says nothing comes back when nothing was paid yet", () => {
    expect(cancelQuestion(rental({}))).toBe("아직 낸 돈이 없어 돌려드릴 금액은 없어요. 이 자전거는 5분 동안 다시 예약할 수 없어요.");
  });
});

describe("reserveNotice", () => {
  it("tells that credit paid it all (no payment window)", () => {
    expect(reserveNotice(rental({ state: "reserved", creditUsedKrw: 1000, cardKrw: 0 }))).toEqual({
      kind: "ok",
      text: "적립금 1,000원으로 결제했어요",
    });
  });
  it("shows the split when credit paid part of it", () => {
    expect(reserveNotice(rental({ creditUsedKrw: 300, cardKrw: 700 }))).toEqual({ kind: "ok", text: "적립금 300원 사용 · 카드 700원" });
  });
  it("says nothing when no credit was used", () => {
    expect(reserveNotice(rental({ creditUsedKrw: 0, cardKrw: 1000 }))).toBeNull();
    expect(reserveNotice(rental({}))).toBeNull();
  });
});

describe("cancelDoneText and holdExpiredText", () => {
  it("names the credited amount", () => {
    expect(cancelDoneText(1000)).toBe("1,000원을 적립했어요");
    expect(holdExpiredText(1000, feeRule)).toBe("예약 시간 5분이 지나 1,000원을 적립했어요");
    expect(holdExpiredText(1000, { ...feeRule, holdMinutes: 10 })).toBe("예약 시간 10분이 지나 1,000원을 적립했어요");
  });
  it("falls back when nothing was credited", () => {
    expect(cancelDoneText(0)).toBe("예약을 취소했어요");
    expect(cancelDoneText(undefined)).toBe("예약을 취소했어요");
    expect(holdExpiredText(0, feeRule)).toBe("예약 시간 5분이 지나 예약이 풀렸어요");
  });
});

describe("endNotice", () => {
  it("is a plain confirmation for the person's own cancel", () => {
    expect(endNotice({ feeRule, endReason: "cancelled_by_user", creditedKrw: 1000 })).toEqual({ kind: "ok", text: "1,000원을 적립했어요" });
  });
  it("warns that the 5-minute hold ran out", () => {
    expect(endNotice({ feeRule, endReason: "hold_expired", creditedKrw: 1000 })).toEqual({
      kind: "warn",
      text: "예약 시간 5분이 지나 1,000원을 적립했어요",
    });
  });
  it("warns that the 3-minute payment window ran out, and returns any credit used", () => {
    expect(endNotice({ feeRule, endReason: "payment_timeout", creditedKrw: 0 })).toEqual({ kind: "warn", text: "3분 안에 결제하지 않아 예약이 풀렸어요" });
    expect(endNotice({ feeRule, endReason: "payment_timeout", creditedKrw: 300 }).text).toBe(
      "3분 안에 결제하지 않아 예약이 풀렸어요. 쓴 적립금 300원은 돌려드렸어요",
    );
  });
  it("says an approval that went through after all is cancelled, when the approval result never came", () => {
    expect(endNotice({ feeRule, endReason: "payment_timeout", creditedKrw: 0 }, true)).toEqual({
      kind: "warn",
      text: "3분 안에 결제가 확인되지 않아 예약이 풀렸어요. 카드 결제가 승인됐다면 자동으로 취소돼요",
    });
    expect(endNotice({ feeRule, endReason: "payment_timeout", creditedKrw: 300 }, true).text).toBe(
      "3분 안에 결제가 확인되지 않아 예약이 풀렸어요. 쓴 적립금 300원은 돌려드렸어요. 카드 결제가 승인됐다면 자동으로 취소돼요",
    );
  });
  it("keeps the approval sentence to the payment timeout", () => {
    expect(endNotice({ feeRule, endReason: "hold_expired", creditedKrw: 1000 }, true).text).toBe("예약 시간 5분이 지나 1,000원을 적립했어요");
  });
  it("still says something for an unknown reason", () => {
    expect(endNotice({ feeRule })).toEqual({ kind: "warn", text: "예약이 끝났어요" });
    expect(endNotice({ feeRule, creditedKrw: 500 }).text).toBe("예약이 끝나 500원을 적립했어요");
  });
});

describe("refundNotice", () => {
  const failed = (over: Partial<Rental>) => rental({ state: "refunding", refundReason: "unlock_failed", creditUsedKrw: 0, cardKrw: 1000, creditedKrw: 0, ...over });

  it("says the lock did not open and the card payment is being cancelled, not that it is done", () => {
    expect(refundNotice(failed({}))).toEqual({
      kind: "warn",
      text: "잠금이 풀리지 않아 카드 결제 1,000원을 취소하고 있어요. 다른 자전거를 바로 예약할 수 있어요",
    });
  });
  it("says the card payment was cancelled only once it is refunded", () => {
    expect(refundNotice(failed({ state: "refunded" }))).toEqual({
      kind: "warn",
      text: "잠금이 풀리지 않아 카드 결제 1,000원을 취소했어요. 다른 자전거를 바로 예약할 수 있어요",
    });
  });
  it("names the card part and the credit given back when both paid", () => {
    expect(refundNotice(failed({ creditUsedKrw: 300, cardKrw: 700, creditedKrw: 300 })).text).toBe(
      "잠금이 풀리지 않아 카드 결제 700원을 취소하고 있어요. 쓴 적립금 300원은 돌려드렸어요. 다른 자전거를 바로 예약할 수 있어요",
    );
  });
  it("does not mention the card when credit paid it all", () => {
    expect(refundNotice(failed({ state: "refunded", creditUsedKrw: 1000, cardKrw: 0, creditedKrw: 1000 })).text).toBe(
      "잠금이 풀리지 않아 결제를 취소했어요. 쓴 적립금 1,000원은 돌려드렸어요. 다른 자전거를 바로 예약할 수 있어요",
    );
  });
  it("says an operator is checking when the cancel is delayed, until it is refunded", () => {
    expect(refundNotice(failed({ refundDelayed: true })).text).toBe(
      "잠금이 풀리지 않아 카드 결제 1,000원을 취소하고 있어요. 취소가 늦어져 운영자가 확인하고 있어요. 다른 자전거를 바로 예약할 수 있어요",
    );
    expect(refundNotice(failed({ state: "refunded", refundDelayed: true })).text).not.toContain("운영자");
  });
  it("explains a card approved after the reservation ended", () => {
    const late = { refundReason: "late_approval", creditUsedKrw: 300, cardKrw: 700, creditedKrw: 300 } as const;
    expect(refundNotice(rental({ state: "refunding", ...late })).text).toBe(
      "예약이 끝난 뒤에 카드가 승인돼 카드 결제 700원을 취소하고 있어요. 쓴 적립금 300원은 돌려드렸어요",
    );
    expect(refundNotice(rental({ state: "refunded", ...late })).text).toBe(
      "예약이 끝난 뒤에 카드가 승인돼 카드 결제 700원을 취소했어요. 쓴 적립금 300원은 돌려드렸어요",
    );
  });
  it("still says something when the server leaves the reason out", () => {
    expect(refundNotice(rental({ state: "refunding" })).text).toBe("카드 결제 1,000원을 취소하고 있어요");
  });
});

describe("extraParts", () => {
  it("cancels an extra fare that was paid, and no longer asks for one that was not", () => {
    expect(extraParts({ extraKrw: 600, extraPaidAt: "2026-12-10T09:50:00+09:00" })).toEqual({ paid: 600, waived: 0 });
    expect(extraParts({ extraKrw: 600 })).toEqual({ paid: 0, waived: 600 });
    expect(extraParts({ extraKrw: 0 })).toEqual({ paid: 0, waived: 0 });
    expect(extraParts({})).toEqual({ paid: 0, waived: 0 });
  });
});

describe("refundText after a fault report was accepted", () => {
  // 47분을 탄 건: 요금 1,600원 = 선결제 1,000원 + 추가 요금 600원
  const ridden = (over: Partial<Rental>) =>
    rental({ state: "refunding", refundReason: "fault_accepted", creditUsedKrw: 0, cardKrw: 1000, creditedKrw: 0, rideMinutes: 47, fareKrw: 1600, extraKrw: 600, ...over });
  const extraPaidAt = "2026-12-10T09:50:00+09:00";

  it("cancels the card payment of a ride without an extra fare", () => {
    const r = ridden({ rideMinutes: 20, fareKrw: 1000, extraKrw: 0 });
    expect(refundText(r)).toBe("고장 신고를 인정해 카드 결제 1,000원을 취소하고 있어요");
    expect(refundText({ ...r, state: "refunded" })).toBe("고장 신고를 인정해 카드 결제 1,000원을 취소했어요");
  });
  it("adds up both card payments when the extra fare was paid too", () => {
    expect(refundText(ridden({ extraPaidAt }))).toBe("고장 신고를 인정해 카드 결제 1,600원을 취소하고 있어요");
    expect(refundText(ridden({ state: "refunded", extraPaidAt, creditUsedKrw: 300, cardKrw: 700, creditedKrw: 300 }))).toBe(
      "고장 신고를 인정해 카드 결제 1,300원을 취소했어요. 쓴 적립금 300원은 돌려드렸어요",
    );
  });
  it("names the card when only the extra fare was paid with it", () => {
    expect(refundText(ridden({ extraPaidAt, creditUsedKrw: 1000, cardKrw: 0, creditedKrw: 1000 }))).toBe(
      "고장 신고를 인정해 카드 결제 600원을 취소하고 있어요. 쓴 적립금 1,000원은 돌려드렸어요",
    );
  });
  it("no longer asks for an extra fare that was not paid, and never calls it cancelled", () => {
    expect(refundText(ridden({}))).toBe("고장 신고를 인정해 카드 결제 1,000원을 취소하고 있어요. 내지 않은 추가 요금 600원은 받지 않아요");
  });
  it("does not mention the card when credit paid it all", () => {
    expect(refundText(ridden({ state: "refunded", creditUsedKrw: 1000, cardKrw: 0, creditedKrw: 1000 }))).toBe(
      "고장 신고를 인정해 결제를 취소했어요. 쓴 적립금 1,000원은 돌려드렸어요. 내지 않은 추가 요금 600원은 받지 않아요",
    );
  });
  it("says an operator is checking when the cancel is delayed", () => {
    expect(refundText(ridden({ refundDelayed: true, extraKrw: 0 }))).toBe(
      "고장 신고를 인정해 카드 결제 1,000원을 취소하고 있어요. 취소가 늦어져 운영자가 확인하고 있어요",
    );
  });
  it("is good news, and tells where to read it again once the receipt is closed", () => {
    const r = ridden({ extraKrw: 0 });
    expect(refundNotice(r)).toEqual({ kind: "ok", text: `${refundText(r)}. 자세한 내용은 이용 내역에서 볼 수 있어요` });
    expect(closedNotice(r)).toEqual(refundNotice(r));
  });
});

describe("refundText", () => {
  it("is the same explanation without what to do next, for the history", () => {
    const r = rental({ state: "refunded", refundReason: "unlock_failed", creditUsedKrw: 300, cardKrw: 700, creditedKrw: 300 });
    expect(refundText(r)).toBe("잠금이 풀리지 않아 카드 결제 700원을 취소했어요. 쓴 적립금 300원은 돌려드렸어요");
    expect(refundNotice(r).text).toBe(`${refundText(r)}. 다른 자전거를 바로 예약할 수 있어요`);
  });
});

describe("closedNotice", () => {
  it("picks the cancel-payment text for refunding and refunded", () => {
    const r = rental({ state: "refunding", refundReason: "unlock_failed" });
    expect(closedNotice(r)).toEqual(refundNotice(r));
    expect(closedNotice({ ...r, state: "refunded" })).toEqual(refundNotice({ ...r, state: "refunded" }));
  });
  it("picks the end text for a cancelled or expired rental, with the unknown approval", () => {
    const r = rental({ state: "cancelled", endReason: "payment_timeout", creditedKrw: 0 });
    expect(closedNotice(r).text).toBe("3분 안에 결제하지 않아 예약이 풀렸어요");
    expect(closedNotice(r, true)).toEqual(endNotice(r, true));
  });
});

describe("cancelResultNotice", () => {
  it("uses the end reason the server returns", () => {
    expect(cancelResultNotice({ feeRule, endReason: "cancelled_by_user", creditedKrw: 0 })).toEqual({ kind: "ok", text: "예약을 취소했어요" });
    // 취소를 누르는 사이 만료됐으면 서버는 만료 결과를 돌려준다.
    expect(cancelResultNotice({ feeRule, endReason: "hold_expired", creditedKrw: 1000 }).kind).toBe("warn");
  });
  it("treats a missing reason as the person's own cancel", () => {
    expect(cancelResultNotice({ feeRule, creditedKrw: 1000 })).toEqual({ kind: "ok", text: "1,000원을 적립했어요" });
  });
});
