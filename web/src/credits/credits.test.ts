import { describe, expect, it } from "vitest";
import { CREDIT_HINT, creditReason, signedWon } from "./credits";

describe("creditReason", () => {
  it("says why the credit came", () => {
    const reasons = (["cancelled_by_user", "payment_timeout", "hold_expired", "unlock_failed", "fault_accepted"] as const).map((reason) => creditReason({ kind: "earned", reason }));
    expect(reasons).toEqual([
      "예약을 취소해서 돌려받음",
      "3분 안에 결제하지 않아 돌려받음",
      "예약 시간이 지나 돌려받음",
      "잠금이 풀리지 않아 돌려받음",
      "고장 신고가 인정돼 돌려받음",
    ]);
    expect(creditReason({ kind: "earned" })).toBe("돌려받음");
  });
  it("says what it was used for", () => {
    expect(creditReason({ kind: "used" })).toBe("예약할 때 사용");
  });
});

describe("signedWon", () => {
  it("adds what was earned and takes away what was used", () => {
    expect(signedWon({ kind: "earned", amountKrw: 1000 })).toBe("+1,000원");
    expect(signedWon({ kind: "used", amountKrw: 300 })).toBe("−300원");
  });
});

it("tells that credit goes first and is not paid out", () => {
  expect(CREDIT_HINT).toBe("적립금은 다음에 결제할 때 먼저 쓰이고, 현금으로 돌려드리지 않아요.");
});
