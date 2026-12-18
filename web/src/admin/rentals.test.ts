import { describe, expect, it } from "vitest";
import {
  EMPTY_SEARCH,
  STATE_GROUPS,
  endChoices,
  endRideBody,
  endRideError,
  endedNotice,
  ledgerAmount,
  ledgerLabel,
  moneyRows,
  moneyText,
  personRows,
  refundLines,
  rentalMarks,
  rentalTimes,
  retriedNotice,
  rideText,
  searchBody,
  stateLabel,
} from "./rentals";
import type { FaultReport, LedgerEntry, Rental, RentalState } from "./types";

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
const report = (over: Partial<FaultReport>): FaultReport => ({ id: 11, rentalId: "r1", bikeId: "B003", kind: "lock", reportedAt: "2026-12-17T04:42:00Z", ...over });

const STATES: RentalState[] = ["payment_pending", "reserved", "unlocking", "in_use", "returning", "due", "settled", "cancelled", "refunding", "refunded"];

describe("rental states", () => {
  it("names all ten states differently", () => {
    expect(STATES.map(stateLabel)).toEqual(["결제 확인 중", "예약됨", "해제 요청 중", "이용 중", "반납 처리 중", "미수금", "정산 완료", "취소·만료", "결제 취소 중", "결제 취소됨"]);
  });
  it("puts every state into exactly one search group", () => {
    const grouped = STATE_GROUPS.flatMap((g): RentalState[] => [...g.states]);
    expect([...grouped].sort()).toEqual([...STATES].sort());
  });
});

describe("searchBody", () => {
  it("sends no condition for an empty form", () => {
    expect(searchBody(EMPTY_SEARCH)).toEqual({});
    expect(searchBody({ loginId: "  ", bikeId: " ", group: "all" })).toEqual({});
  });
  it("sends trimmed conditions, the states of the group and the next page", () => {
    expect(searchBody({ loginId: " 20260001 ", bikeId: " B003", group: "over" }, "r9")).toEqual({
      loginId: "20260001",
      bikeId: "B003",
      states: ["settled", "cancelled", "refunded"],
      before: "r9",
    });
  });
});

describe("moneyText", () => {
  it.each<[Partial<Rental>, string]>([
    [{ state: "payment_pending" }, "결제 전 · 선결제 1,000원"],
    [{ state: "reserved" }, "선결제 1,000원"],
    [{ state: "in_use", currentFareKrw: 1900 }, "선결제 1,000원 · 지금 요금 1,900원"],
    [{ state: "due", fareKrw: 1600, extraKrw: 600 }, "요금 1,600원 · 내지 않은 추가 요금 600원"],
    [{ state: "settled", fareKrw: 1600 }, "요금 1,600원 · 모두 냄"],
    [{ state: "cancelled" }, "낸 돈 없음"],
    [{ state: "cancelled", creditedKrw: 1000 }, "적립금 1,000원 돌려줌"],
    [{ state: "refunding", creditedKrw: 300 }, "카드 결제 취소 중 · 적립금 300원 돌려줌"],
    [{ state: "refunded" }, "카드 결제 취소함"],
    [{ state: "refunded", cardKrw: 0, creditUsedKrw: 1000, creditedKrw: 1000 }, "적립금 1,000원 돌려줌"],
  ])("%o → %s", (over, text) => {
    expect(moneyText(rental(over))).toBe(text);
  });
  it("leaves out an amount the server did not send instead of calling it 0원", () => {
    expect(moneyText(rental({ state: "due", fareKrw: 1600 }))).toBe("요금 1,600원");
  });
});

describe("rentalMarks", () => {
  it("has nothing to say about an ordinary rental", () => {
    expect(rentalMarks(rental({ faultReports: [report({ resolvedAt: "2026-12-17T05:00:00Z" })] }))).toEqual([]);
  });
  it("warns about a stuck refund and open reports, and only tells the rest", () => {
    expect(rentalMarks(rental({ state: "refunding", refundFailedAt: "2026-12-17T05:00:00Z" }))).toEqual([{ text: "취소되지 않음", warn: true }]);
    const r = rental({ state: "due", extraApprovalPending: true, operatorEndedAt: "2026-12-17T05:00:00Z", faultReports: [report({}), report({ id: 12, kind: "tire" })] });
    expect(rentalMarks(r)).toEqual([
      { text: "카드 승인 기다리는 중", warn: false },
      { text: "고장 신고 2건", warn: true },
      { text: "운영자가 끝냄", warn: false },
    ]);
    expect(rentalMarks(r, false).map((m) => m.text)).toEqual(["카드 승인 기다리는 중", "운영자가 끝냄"]);
  });
  it("does not warn about a refund that went through in the end", () => {
    expect(rentalMarks(rental({ state: "refunded", refundFailedAt: "2026-12-17T05:00:00Z" }))).toEqual([]);
  });
});

describe("rideText", () => {
  it("shows the ride time once it is known", () => {
    expect(rideText({ rideMinutes: 87 })).toBe("1시간 27분");
    expect(rideText({})).toBe("");
  });
});

describe("rentalTimes", () => {
  const labels = (over: Partial<Rental>) => rentalTimes(rental(over)).map((t) => t.label);
  it("lists a whole ride in the order it happened", () => {
    expect(
      labels({
        reservedAt: "2026-12-17T04:01:00Z",
        reservedUntil: "2026-12-17T04:06:00Z",
        unlockRequestedAt: "2026-12-17T04:04:00Z",
        startedAt: "2026-12-17T04:04:10Z",
        lockedAt: "2026-12-17T04:50:00Z",
        extraPaidAt: "2026-12-17T04:55:00Z",
      }),
    ).toEqual(["예약함", "결제가 끝나 예약됨", "잠금 해제 요청", "이용 시작", "자전거를 잠가 반납함", "추가 요금을 카드로 냄"]);
  });
  it("puts the end of the fare before the moment the operator ended the ride", () => {
    expect(labels({ state: "due", operatorEndedAt: "2026-12-17T06:00:00Z", lockedAt: "2026-12-17T04:42:00Z" })).toEqual(["예약함", "요금을 센 마지막 시각", "운영자가 이용을 끝냄"]);
  });
  it("shows a deadline only while it is waited for", () => {
    expect(labels({ state: "payment_pending" })).toEqual(["예약함", "결제 마감"]);
    const until = { reservedAt: "2026-12-17T04:01:00Z", reservedUntil: "2026-12-17T04:06:00Z" };
    expect(labels({ state: "reserved", ...until })).toContain("예약 유지 마감");
    expect(labels({ state: "unlocking", ...until })).toContain("예약 유지 마감");
    expect(labels({ state: "in_use", ...until })).not.toContain("예약 유지 마감");
  });
  it("says why a reservation ended", () => {
    const ended = (endReason?: Rental["endReason"]) => labels({ state: "cancelled", endedAt: "2026-12-17T04:06:00Z", endReason }).at(-1);
    expect(ended("cancelled_by_user")).toBe("이용자가 예약을 취소함");
    expect(ended("payment_timeout")).toBe("결제 시간이 지나 취소됨");
    expect(ended("hold_expired")).toBe("예약 시간이 지나 만료됨");
    expect(ended()).toBe("취소·만료됨");
  });
  it("ends with the refund", () => {
    expect(labels({ state: "refunded", refundRequestedAt: "2026-12-17T05:00:00Z", refundedAt: "2026-12-17T05:01:00Z" }).slice(-2)).toEqual(["결제 취소 시작", "결제 취소가 확인됨"]);
  });
});

describe("moneyRows", () => {
  it("shows only the prepayment before the ride", () => {
    expect(moneyRows(rental({ state: "reserved" }))).toEqual([
      { label: "선결제", krw: 1000 },
      { label: "카드로", krw: 1000, part: true },
    ]);
  });
  it("shows the running fare of a ride, also when it is 0원", () => {
    expect(moneyRows(rental({ state: "in_use", cardKrw: 0, creditUsedKrw: 1000, currentFareKrw: 0 }))).toEqual([
      { label: "선결제", krw: 1000 },
      { label: "적립금으로", krw: 1000, part: true },
      { label: "지금까지의 요금", krw: 0 },
    ]);
  });
  it("shows no extra fare when there is none", () => {
    expect(moneyRows(rental({ fareKrw: 1000, extraKrw: 0 })).map((r) => r.label)).toEqual(["선결제", "카드로", "확정 요금"]);
  });
  it.each<[Partial<Rental>, string]>([
    [{ state: "settled", extraPaidAt: "2026-12-17T05:00:00Z" }, "카드로 냄"],
    [{ state: "due", extraApprovalPending: true }, "카드 승인 기다리는 중"],
    [{ state: "due" }, "내지 않음"],
    [{ state: "refunding" }, "받지 않기로 함"],
    [{ state: "refunded" }, "받지 않기로 함"],
  ])("says what became of the extra fare: %o → %s", (over, text) => {
    const extra = moneyRows(rental({ fareKrw: 1600, extraKrw: 600, creditedKrw: 300, ...over })).find((r) => r.label === "추가 요금");
    expect(extra).toEqual({ label: "추가 요금", krw: 600, part: true, note: text });
  });
  it("shows what went back as credit", () => {
    expect(moneyRows(rental({ state: "cancelled", creditedKrw: 1000 })).at(-1)).toEqual({ label: "적립금으로 돌려준 금액", krw: 1000 });
  });
});

describe("refundLines", () => {
  it("is empty for a rental whose payment stands", () => {
    expect(refundLines(rental({}))).toEqual([]);
  });
  it("gives the reason and how far the refund has come", () => {
    expect(refundLines(rental({ state: "refunded", refundReason: "unlock_failed" }))).toEqual(["잠금이 풀리지 않아 결제를 취소했어요.", "취소가 확인됐어요."]);
    expect(refundLines(rental({ state: "refunding", refundReason: "late_approval" }))).toEqual([
      "예약이 끝난 뒤에 카드가 승인돼 결제를 취소했어요.",
      "취소를 확인하는 중이에요. 1분마다 최대 10번 다시 시도해요.",
    ]);
    expect(refundLines(rental({ state: "refunding", refundAttempts: 3 }))).toEqual(["취소를 확인하는 중이에요. PG에 3번 시도했어요. 1분마다 최대 10번 다시 시도해요."]);
  });
  it("says that nothing more happens by itself once the retries are used up", () => {
    const r = rental({ state: "refunding", refundReason: "fault_accepted", refundAttempts: 11, refundFailedAt: "2026-12-17T05:10:00Z" });
    expect(refundLines(r)[1]).toBe("PG에 11번 시도했어요. 아직 취소되지 않았고 자동으로는 더 시도하지 않아요.");
  });
  it("tells whether a retry worked at once", () => {
    expect(retriedNotice({ state: "refunded" })).toBe("결제를 모두 취소했어요.");
    expect(retriedNotice({ state: "refunding" })).toContain("다시 시도하고 있어요");
  });
});

describe("ledger", () => {
  it("marks money that came in, money that went back, and what is only owed", () => {
    const line = (kind: LedgerEntry["kind"]) => `${ledgerLabel(kind)} ${ledgerAmount({ kind, amountKrw: 1000 })}`;
    expect((["prepay_approved", "credit_used", "extra_paid"] as const).map(line)).toEqual(["선결제 카드 승인 +1,000원", "적립금 사용 +1,000원", "추가 요금 카드 승인 +1,000원"]);
    expect((["credit_earned", "prepay_refunded", "extra_refunded"] as const).map(line)).toEqual([
      "적립금으로 돌려줌 −1,000원",
      "선결제 카드 취소 −1,000원",
      "추가 요금 카드 취소 −1,000원",
    ]);
    expect((["extra_due", "extra_waived"] as const).map(line)).toEqual(["받을 추가 요금 생김 (미수금) 1,000원", "추가 요금을 받지 않기로 함 1,000원"]);
  });
});

describe("ending a ride", () => {
  it("offers the time of each open report, then now", () => {
    const reports = [report({}), report({ id: 12, kind: "tire", resolvedAt: "2026-12-17T05:00:00Z" })];
    expect(endChoices(reports)).toEqual([
      { value: 11, label: "자물쇠가 잠기지 않음 신고 시각까지 (12월 17일 13:42)" },
      { value: "now", label: "지금까지" },
    ]);
    expect(endChoices([])).toEqual([{ value: "now", label: "지금까지" }]);
  });
  it("needs the end of the fare and a reason", () => {
    expect(endRideError(null, "회수함")).toBe("요금을 언제까지 셀지 골라 주세요.");
    expect(endRideError("now", "")).toBe("사유를 적어 주세요.");
    expect(endRideError(11, "회수함")).toBeNull();
  });
  it("names the report only when its time was chosen", () => {
    expect(endRideBody(11, " 회수함 ")).toEqual({ reason: "회수함", faultId: 11 });
    expect(endRideBody("now", "회수함")).toEqual({ reason: "회수함" });
  });
  it("tells the fare and what is still owed", () => {
    expect(endedNotice({ bikeId: "B003", state: "due", fareKrw: 1600, extraKrw: 600 })).toBe(
      "B003 이용을 끝냈어요. 요금 1,600원 가운데 600원은 미수금이에요. 자전거는 이용 중지 상태예요.",
    );
    expect(endedNotice({ bikeId: "B003", state: "settled", fareKrw: 1000, extraKrw: 0 })).toContain("요금은 1,000원이에요.");
    expect(endedNotice({ bikeId: "B003", state: "returning" })).toContain("요금을 계산하는 중이에요.");
  });
});

describe("personRows", () => {
  it("calls the number 학번 for a student and 교번 for staff", () => {
    expect(personRows({ kind: "student", loginId: "20260001", name: "학생 A", erased: false })).toEqual([
      { label: "구분", text: "학생" },
      { label: "학번", text: "20260001" },
      { label: "이름", text: "학생 A" },
    ]);
    expect(personRows({ kind: "staff", erased: false })).toEqual([
      { label: "구분", text: "교직원" },
      { label: "교번", text: "없음" },
      { label: "이름", text: "없음" },
    ]);
  });
  it("has no rows once the personal data is erased", () => {
    expect(personRows({ kind: "student", erased: true })).toBeNull();
  });
});
