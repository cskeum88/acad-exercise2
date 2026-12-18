import { describe, expect, it } from "vitest";
import type { FaultReport, Rental } from "../api/client";
import {
  FAULTS,
  awaitsOperator,
  canReportFault,
  faultAdvice,
  faultErrorText,
  faultLabel,
  faultProblem,
  lockReportedText,
  noteLength,
  reportedNotice,
  resolvedText,
  withReport,
} from "./fault";

const feeRule = { version: 1, baseMinutes: 30, baseKrw: 1000, unitMinutes: 10, unitKrw: 300, maxKrw: 20000, holdMinutes: 5 };
const NOON = "2026-12-15T12:00:00+09:00";

// 예약된 적이 있는 건
function rental(over: Partial<Rental>): Rental {
  return {
    id: "r1",
    bikeId: "B002",
    state: "in_use",
    createdAt: "2026-12-15T09:00:00+09:00",
    prepayKrw: 1000,
    paymentDeadline: "2026-12-15T09:03:00+09:00",
    reservedUntil: "2026-12-15T09:06:00+09:00",
    feeRule,
    ...over,
  };
}
const report = (kind: FaultReport["kind"], reportedAt = NOON): FaultReport => ({ kind, reportedAt });

describe("canReportFault", () => {
  const hoursAfterNoon = (h: number) => Date.parse(NOON) + h * 3_600_000;

  it("is open from the reservation on, as long as the rental goes on", () => {
    expect(canReportFault(rental({ state: "reserved" }), hoursAfterNoon(0))).toBe(true);
    expect(canReportFault(rental({}), hoursAfterNoon(100))).toBe(true);
    expect(canReportFault(rental({ state: "refunding" }), hoursAfterNoon(0))).toBe(true);
  });
  it("is closed for a rental that was never reserved", () => {
    expect(canReportFault(rental({ state: "payment_pending", reservedUntil: undefined }), hoursAfterNoon(0))).toBe(false);
    expect(canReportFault(rental({ state: "cancelled", reservedUntil: undefined, endedAt: NOON }), hoursAfterNoon(0))).toBe(false);
  });
  it.each([
    ["the return", { state: "settled", lockedAt: NOON }],
    ["the cancel", { state: "cancelled", endedAt: NOON }],
    ["the cancelled payment", { state: "refunded", refundedAt: NOON }],
  ] as const)("is open for 24 hours after %s", (_, over) => {
    expect(canReportFault(rental(over), hoursAfterNoon(24))).toBe(true);
    expect(canReportFault(rental(over), hoursAfterNoon(24) + 1)).toBe(false);
  });
  it("has nothing left to report once every kind was reported", () => {
    const all = FAULTS.map((f) => report(f.kind));
    expect(canReportFault(rental({ faultReports: all.slice(1) }), hoursAfterNoon(0))).toBe(true);
    expect(canReportFault(rental({ faultReports: all }), hoursAfterNoon(0))).toBe(false);
  });
});

describe("faultProblem", () => {
  it("asks for a kind first", () => {
    expect(faultProblem(null, "바퀴가 이상해요")).toBe("고장 종류를 골라 주세요.");
  });
  it("needs words only for the other kind", () => {
    expect(faultProblem("tire", "")).toBeNull();
    expect(faultProblem("other", "  ")).toBe("어디가 고장 났는지 설명을 적어 주세요.");
    expect(faultProblem("other", "바구니가 떨어졌어요")).toBeNull();
  });
  it("takes 200 characters and no more, counted like the server does", () => {
    expect(faultProblem("other", "가".repeat(200))).toBeNull();
    expect(faultProblem("other", "가".repeat(201))).toBe("설명은 200자까지 적을 수 있어요.");
    expect(faultProblem("tire", ` ${"🚲".repeat(200)} `)).toBeNull();
    expect(noteLength(" 🚲🚲 ")).toBe(2);
  });
});

describe("faultAdvice", () => {
  const stops = "신고하면 이 자전거는 바로 이용이 중지돼 다른 사람이 예약할 수 없어요.";
  it("tells a rider to stop with broken brakes or tires, how to give the bike back, and that nobody else gets it", () => {
    for (const kind of ["brake", "tire"] as const) {
      expect(faultAdvice("in_use", kind)).toBe(
        `브레이크나 타이어가 고장 났으면 타지 말고 안전한 곳에 세워 주세요. 거치대까지 끌고 가 자물쇠를 잠그면 반납돼요. ${stops}`,
      );
    }
  });
  it("tells a person whose lock is about to open to lock it again", () => {
    expect(faultAdvice("unlocking", "brake")).toBe(`잠금이 풀려도 타지 말고 자물쇠를 다시 잠가 주세요. ${stops}`);
  });
  it("tells a rider what happens with a lock that does not close", () => {
    const text = faultAdvice("in_use", "lock");
    expect(text).toContain("운영자가 확인하고 이용을 끝내 드려요");
    expect(text).toContain("요금은 신고한 시각까지만");
    expect(text).toContain("신고만으로 이용이 바로 끝나지는 않아요");
  });
  it("tells a person who has not unlocked yet to cancel instead", () => {
    expect(faultAdvice("reserved", null)).toBe("고장 난 자전거라면 잠금을 풀지 말고 예약을 취소해 주세요. 낸 돈은 적립금으로 돌려드려요.");
    expect(faultAdvice("reserved", "chain")).toBe(faultAdvice("reserved", null));
    expect(faultAdvice("reserved", "tire")).toBe(`${faultAdvice("reserved", null)} ${stops}`);
  });
  it("only tells what happens to the bike once the ride is over", () => {
    expect(faultAdvice("settled", "brake")).toBe(stops);
  });
  it("has no advice for the other kinds or after the ride", () => {
    expect(faultAdvice("in_use", "chain")).toBeNull();
    expect(faultAdvice("in_use", null)).toBeNull();
    expect(faultAdvice("settled", "lock")).toBeNull();
  });
});

describe("lockReportedText", () => {
  it("keeps telling a rider whose lock report waits for the operator", () => {
    expect(lockReportedText(rental({ faultReports: [report("lock")] }))).toContain("자물쇠 고장을 신고한 시각까지만");
  });
  it("says nothing without that report or after the ride", () => {
    expect(lockReportedText(rental({}))).toBeNull();
    expect(lockReportedText(rental({ faultReports: [report("tire")] }))).toBeNull();
    expect(lockReportedText(rental({ state: "settled", faultReports: [report("lock")] }))).toBeNull();
  });
});

describe("reportedNotice", () => {
  it("confirms a new report that the operator decides on", () => {
    for (const state of ["in_use", "settled"] as const) {
      expect(reportedNotice(report("chain"), true, state)).toEqual({ kind: "ok", text: "고장을 신고했어요 (체인·페달). 운영자가 확인할게요." });
    }
  });
  it.each([
    ["reserved", "잠금을 풀지 말고 예약을 취소한 뒤 다른 자전거를 예약해 주세요."],
    ["unlocking", "잠금이 풀려도 타지 말고 자물쇠를 다시 잠가 주세요."],
    ["in_use", "타지 말고 거치대까지 끌고 가 자물쇠를 잠가 주세요."],
    ["settled", "운영자가 확인할게요."],
  ] as const)("says that the bike was taken out of service and what to do now (%s)", (state, next) => {
    const stopped = "이 자전거는 이용이 중지돼 다른 사람이 예약할 수 없어요.";
    expect(reportedNotice(report("brake"), true, state)).toMatchObject({ kind: "ok", text: `고장을 신고했어요 (브레이크). ${stopped} ${next}` });
    expect(reportedNotice(report("tire"), true, state).text).toBe(`고장을 신고했어요 (타이어). ${stopped} ${next}`);
  });
  it("asks for something only as long as the rental stays as it is", () => {
    expect(reportedNotice(report("brake"), true, "in_use").during).toBe("in_use");
    expect(reportedNotice(report("brake"), true, "settled").during).toBeUndefined();
    expect(reportedNotice(report("chain"), true, "in_use").during).toBeUndefined();
  });
  it("shows the time of an earlier report, and claims nothing about the bike now", () => {
    expect(reportedNotice(report("tire"), false, "in_use").text).toBe("이미 신고한 고장이에요 (타이어). 처음 신고한 시각은 12월 15일 12:00이에요.");
  });
});

describe("resolvedText and awaitsOperator", () => {
  it("says when the operator checked the report", () => {
    expect(resolvedText("2026-12-15T13:20:40+09:00")).toBe("운영자가 12월 15일 13:20에 확인했어요");
  });
  it("waits for the operator until every report was checked", () => {
    const checked = { ...report("tire"), resolvedAt: "2026-12-15T13:20:00+09:00" };
    expect(awaitsOperator(rental({}))).toBe(false);
    expect(awaitsOperator(rental({ faultReports: [report("tire")] }))).toBe(true);
    expect(awaitsOperator(rental({ faultReports: [checked, report("lock")] }))).toBe(true);
    expect(awaitsOperator(rental({ faultReports: [checked] }))).toBe(false);
  });
});

describe("withReport", () => {
  it("adds a report and keeps each kind once", () => {
    const once = withReport(rental({}), report("tire"));
    expect(once.faultReports).toEqual([report("tire")]);
    expect(withReport(once, report("lock")).faultReports?.map((f) => f.kind)).toEqual(["tire", "lock"]);
    expect(withReport(once, report("tire")).faultReports).toHaveLength(1);
  });
  it("changes neither the state nor the fare", () => {
    const r = rental({ currentFareKrw: 1300 });
    expect(withReport(r, report("lock"))).toEqual({ ...r, faultReports: [report("lock")] });
  });
});

describe("faultLabel and faultErrorText", () => {
  it("names the kinds, and one it does not know by its code", () => {
    expect(FAULTS.map((f) => faultLabel(f.kind))).toEqual(["타이어", "브레이크", "체인·페달", "자물쇠가 잠기지 않음", "그 밖"]);
    expect(faultLabel("bell" as FaultReport["kind"])).toBe("bell");
  });
  it("puts the server's refusals into words", () => {
    expect(faultErrorText("INVALID_STATE", "x")).toBe("결제하지 않아 예약된 적이 없는 건은 신고할 수 없어요.");
    expect(faultErrorText("FAULT_REPORT_CLOSED", "x")).toBe("끝난 지 24시간이 지나 신고할 수 없어요.");
    expect(faultErrorText("UNAUTHENTICATED", "x")).toBe("로그인이 필요해요.");
    expect(faultErrorText(undefined, "서버 문구")).toBe("서버 문구");
  });
});
