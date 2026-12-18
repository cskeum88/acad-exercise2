import { describe, expect, it } from "vitest";
import { problemText, ruleLines, unitText } from "./feeRules";
import type { FeeRuleVersion } from "./types";

const rule = (over: Partial<FeeRuleVersion>): FeeRuleVersion => ({
  version: 3,
  appliedAt: "2026-12-15T00:00:00Z",
  baseMinutes: 30,
  baseKrw: 1000,
  unitMinutes: 10,
  unitKrw: 300,
  maxKrw: 20000,
  holdMinutes: 5,
  ...over,
});

describe("ruleLines", () => {
  it("says the rule in plain words", () => {
    expect(ruleLines(rule({}))).toEqual([
      "30분까지 1,000원이에요.",
      "30분이 넘으면 10분마다 300원이 붙고, 최대 20,000원까지만 받아요.",
      "결제한 뒤 5분 동안 예약을 유지해요.",
    ]);
  });
  it("promises no extra fare when the fare can never grow", () => {
    const flat = ["타는 시간과 상관없이 1,000원이에요.", "결제한 뒤 5분 동안 예약을 유지해요."];
    expect(ruleLines(rule({ unitKrw: 0 }))).toEqual(flat);
    expect(ruleLines(rule({ maxKrw: 1000 }))).toEqual(flat);
  });
});

describe("the list of rules", () => {
  it("shows the extra fare of each version", () => {
    expect(unitText({ unitMinutes: 10, unitKrw: 300 })).toBe("10분마다 300원");
    expect(unitText({ unitMinutes: 10, unitKrw: 0 })).toBe("없음");
  });
  it("says that a broken file changes nothing and which rule goes on", () => {
    expect(problemText(3)).toBe("요금 규칙 파일에 오류가 있어 반영하지 않았어요. 지금은 3번 규칙을 계속 쓰고 있어요. 파일을 고쳐 주세요.");
  });
});
