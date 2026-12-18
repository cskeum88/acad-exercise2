import { describe, expect, it } from "vitest";
import { mismatchAmounts, mismatchLabel, unpaidCutText, unpaidSummary } from "./payments";
import type { Mismatch, Rental } from "./types";

const rentals = (n: number) => Array.from({ length: n }, () => ({}) as Rental);

describe("unpaid", () => {
  it("shows the server's totals, not the length of the list", () => {
    expect(unpaidSummary({ rentals: rentals(100), total: 130, totalKrw: 78000 })).toBe("130건, 받을 추가 요금 78,000원");
    expect(unpaidCutText({ rentals: rentals(100), total: 130, totalKrw: 78000 })).toBe("오래된 것부터 100건만 보여요.");
  });
  it("says nothing about a cut when the whole list is shown", () => {
    expect(unpaidCutText({ rentals: rentals(2), total: 2, totalKrw: 1200 })).toBe("");
    expect(unpaidSummary({ rentals: [], total: 0, totalKrw: 0 })).toBe("내지 않은 추가 요금이 없어요.");
  });
});

describe("mismatches", () => {
  it("names every kind", () => {
    const kinds: Mismatch["kind"][] = ["pg_only", "ledger_only", "amount", "approval_no", "pg_cancelled", "fare", "pg_not_cancelled"];
    expect(kinds.map(mismatchLabel)).toEqual([
      "PG에만 승인이 있음",
      "원장에만 결제가 있음",
      "금액이 다름",
      "승인번호가 다름",
      "PG에서만 취소됨",
      "이용 건의 금액 식이 맞지 않음",
      "원장에는 취소인데 PG에는 승인",
    ]);
  });
  it("puts the PG next to the ledger and says when one side has nothing", () => {
    expect(mismatchAmounts({ kind: "amount", pgKrw: 600, ledgerKrw: 300 })).toEqual([
      { label: "PG", text: "600원" },
      { label: "원장", text: "300원" },
    ]);
    expect(mismatchAmounts({ kind: "pg_only", pgKrw: 1000 })[1]).toEqual({ label: "원장", text: "없음" });
  });
  it("does not talk about the PG when only the ledger's own sums are wrong", () => {
    expect(mismatchAmounts({ kind: "fare", ledgerKrw: 900 })).toEqual([{ label: "원장", text: "900원" }]);
  });
});
