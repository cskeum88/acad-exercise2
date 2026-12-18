import { describe, expect, it } from "vitest";
import {
  bikeFaultText,
  decisionText,
  faultLabel,
  initialRefund,
  refundBlockedText,
  refundEffects,
  resolveError,
  resolvedNotice,
  resumeHint,
  waitText,
} from "./faults";
import type { Fault, FaultReport, Rental } from "./types";

const rental = (over: Partial<Rental>): Rental => ({
  id: "r1",
  bikeId: "B003",
  state: "settled",
  createdAt: "2026-12-17T04:00:00Z",
  paymentDeadline: "2026-12-17T04:03:00Z",
  prepayKrw: 1000,
  creditUsedKrw: 0,
  cardKrw: 1000,
  extraApprovalPending: false,
  refundAttempts: 0,
  feeRuleVersion: 1,
  faultReports: [],
  ...over,
});
const report = (over: Partial<FaultReport>): FaultReport => ({ id: 1, rentalId: "r1", bikeId: "B003", kind: "brake", reportedAt: "2026-12-17T04:42:00Z", ...over });
const fault = (over: Partial<Fault>): Fault => ({ report: report({}), rental: rental({}), bikeSuspended: false, canResolve: true, canRefund: true, ...over });

describe("fault kinds", () => {
  it("uses the same names as the rider's report form", () => {
    expect((["tire", "brake", "chain", "lock", "other"] as const).map(faultLabel)).toEqual(["타이어", "브레이크", "체인·페달", "자물쇠가 잠기지 않음", "그 밖"]);
  });
  it("marks a bike with its open reports and nothing else", () => {
    expect(bikeFaultText(["brake", "tire"])).toBe("고장: 브레이크, 타이어");
    expect(bikeFaultText([])).toBe("");
  });
  it("warns before resuming a bike that still has open reports", () => {
    expect(resumeHint(["brake"])).toContain("처리하지 않은 고장 신고가 있어요 (브레이크)");
    expect(resumeHint([])).toBe("");
  });
});

describe("waitText", () => {
  const waiting = (state: Rental["state"]) => waitText(fault({ rental: rental({ state }), canResolve: false, canRefund: false }));
  it("says the ride has to end first", () => {
    expect(waiting("in_use")).toBe("이용이 끝나야 결제를 취소할지 정할 수 있어요.");
    expect(waiting("returning")).toContain("반납을 확인하는 중");
    for (const state of ["payment_pending", "reserved", "unlocking"] as const) expect(waiting(state)).toContain("아직 타기 전");
  });
  it("is silent when the report can be handled or already was", () => {
    expect(waitText(fault({}))).toBe("");
    expect(waitText(fault({ canResolve: false, report: report({ resolvedAt: "2026-12-17T05:00:00Z" }) }))).toBe("");
  });
});

describe("what a refund does", () => {
  it("lists each card payment and the credit on its own line, with the server's amounts", () => {
    const r = rental({ creditUsedKrw: 300, cardKrw: 700, fareKrw: 1600, extraKrw: 600, extraPaidAt: "2026-12-17T05:00:00Z" });
    expect(refundEffects(r)).toEqual(["선결제 카드 결제 700원을 취소해요.", "추가 요금 카드 결제 600원을 취소해요.", "적립금으로 낸 300원은 적립금으로 돌려줘요."]);
  });
  it("says that an unpaid extra fare is not collected", () => {
    expect(refundEffects(rental({ state: "due", extraKrw: 600 }))).toEqual(["선결제 카드 결제 1,000원을 취소해요.", "아직 내지 않은 추가 요금 600원은 받지 않아요."]);
  });
  it("mentions no card when only credit was used", () => {
    expect(refundEffects(rental({ creditUsedKrw: 1000, cardKrw: 0 }))).toEqual(["적립금으로 낸 1,000원은 적립금으로 돌려줘요."]);
  });
  it("explains why the payment cannot be cancelled", () => {
    expect(refundBlockedText(rental({ state: "due", extraApprovalPending: true }))).toContain("카드 승인 결과를 기다리고");
    expect(refundBlockedText(rental({ state: "refunding" }))).toBe("이미 결제를 취소하고 있어요.");
    expect(refundBlockedText(rental({ state: "refunded" }))).toBe("이미 결제를 취소했어요.");
    expect(refundBlockedText(rental({ state: "cancelled", creditedKrw: 1000 }))).toBe("낸 1,000원을 이미 적립금으로 돌려줬어요.");
    expect(refundBlockedText(rental({ state: "cancelled" }))).toBe("취소할 결제가 없어요.");
  });
});

describe("the decision", () => {
  it("is never picked for the operator while a refund is or may become possible", () => {
    expect(initialRefund(fault({ canRefund: true }))).toBeNull();
    expect(initialRefund(fault({ canRefund: false, rental: rental({ state: "due", extraApprovalPending: true }) }))).toBeNull();
    expect(initialRefund(fault({ canRefund: false, rental: rental({ state: "cancelled" }) }))).toBe(false);
  });
  it("needs a choice and then a note", () => {
    expect(resolveError(null, "확인함")).toBe("결제를 취소할지 골라 주세요.");
    expect(resolveError(true, " ")).toBe("처리 내용을 적어 주세요.");
    expect(resolveError(false, "확인함")).toBeNull();
  });
  it("is named in the list of handled reports", () => {
    expect(decisionText({ refunded: true })).toBe("결제 취소");
    expect(decisionText({ refunded: false })).toBe("결제 그대로");
  });
});

describe("resolvedNotice", () => {
  it("says what happened to the payment", () => {
    expect(resolvedNotice(fault({ report: report({ refunded: false }) }))).toBe("B003 브레이크 신고를 처리했어요. 결제는 그대로 뒀어요.");
    expect(resolvedNotice(fault({ report: report({ refunded: true }), rental: rental({ state: "refunded" }) }))).toContain("결제를 모두 취소했어요.");
    expect(resolvedNotice(fault({ report: report({ refunded: true }), rental: rental({ state: "refunding" }) }))).toContain("카드 결제를 취소하고 있어요.");
  });
  it("reminds the operator that the bike is still out of service", () => {
    expect(resolvedNotice(fault({ report: report({ refunded: false }), bikeSuspended: true }))).toContain("아직 이용 중지예요. 고쳤으면 자전거 탭에서 이용을 재개하세요.");
  });
});
