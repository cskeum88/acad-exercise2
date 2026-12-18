import { describe, expect, it } from "vitest";
import { alertLabel, alertLinks } from "./alerts";
import type { Alert } from "./types";

describe("alertLabel", () => {
  it("names every kind", () => {
    const kinds: Alert["kind"][] = ["vendor_down", "pg_down", "long_ride", "unlock_unknown", "refund_failed", "open_without_ride", "low_battery"];
    expect(kinds.map(alertLabel)).toEqual([
      "자전거 제조사 연결 끊김",
      "카드 결제(PG) 연결 끊김",
      "오래 반납하지 않음",
      "잠금이 풀렸는지 모름",
      "카드 결제가 취소되지 않음",
      "이용 건 없이 잠금이 열려 있음",
      "배터리 부족",
    ]);
  });
});

describe("alertLinks", () => {
  it("points a stuck refund to the rental, where the retry button is", () => {
    expect(alertLinks({ kind: "refund_failed", rentalId: "r1", bikeId: "B003" })).toEqual([
      { text: "이용 건에서 취소 다시 시도", href: "#rentals/r1" },
      { text: "자전거 B003", href: "#bikes/B003" },
    ]);
  });
  it("does not ask for a retry once it is over, nor for other alerts", () => {
    expect(alertLinks({ kind: "refund_failed", rentalId: "r1", resolvedAt: "2026-12-17T05:00:00Z" })).toEqual([{ text: "이용 건 보기", href: "#rentals/r1" }]);
    expect(alertLinks({ kind: "long_ride", rentalId: "r1" })[0].text).toBe("이용 건 보기");
  });
  it("has nowhere to go for an outage", () => {
    expect(alertLinks({ kind: "pg_down" })).toEqual([]);
  });
});
