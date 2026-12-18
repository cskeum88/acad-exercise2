import { describe, expect, it } from "vitest";
import type { Rental } from "./api/client";
import {
  EXTRA_WAITING_TEXT,
  expectedFares,
  extraAmount,
  extraDueText,
  extraErrorText,
  extraPaidNotice,
  extraRuleText,
  extraView,
  fareAt,
  fareBreakdown,
  koreanDateTime,
  minutesText,
  nextFareText,
  operatorEndText,
} from "./fare";

const feeRule = { version: 1, baseMinutes: 30, baseKrw: 1000, unitMinutes: 10, unitKrw: 300, maxKrw: 20000, holdMinutes: 5 };

// 반납한 이용 건. 기본 규칙: 30분 1,000원, 넘으면 10분마다 300원, 최대 20,000원.
function returned(over: Partial<Rental>): Rental {
  return {
    id: "r1",
    bikeId: "B009",
    state: "due",
    createdAt: "2026-12-14T09:00:00+09:00",
    prepayKrw: 1000,
    paymentDeadline: "2026-12-14T09:03:00+09:00",
    feeRule,
    rideMinutes: 47,
    fareKrw: 1600,
    extraKrw: 600,
    ...over,
  };
}

describe("fareBreakdown", () => {
  it("explains 47 minutes as the base 30 minutes plus two 10-minute units (arch-story.md 요금 규칙 예시)", () => {
    expect(fareBreakdown(returned({}))).toEqual({ summary: "기본 30분 1,000원 + 추가 10분 × 2 = 600원", capped: null });
  });
  it("counts a started unit as a whole one: 31 minutes is one unit, 40 one, 41 two", () => {
    expect(fareBreakdown(returned({ rideMinutes: 31, fareKrw: 1300 }))?.summary).toBe("기본 30분 1,000원 + 추가 10분 × 1 = 300원");
    expect(fareBreakdown(returned({ rideMinutes: 40, fareKrw: 1300 }))?.summary).toBe("기본 30분 1,000원 + 추가 10분 × 1 = 300원");
    expect(fareBreakdown(returned({ rideMinutes: 41, fareKrw: 1600 }))?.summary).toBe("기본 30분 1,000원 + 추가 10분 × 2 = 600원");
  });
  it("shows only the base within 30 minutes", () => {
    expect(fareBreakdown(returned({ state: "settled", rideMinutes: 30, fareKrw: 1000, extraKrw: 0 }))).toEqual({
      summary: "기본 30분 1,000원",
      capped: null,
    });
    expect(fareBreakdown(returned({ rideMinutes: 0, fareKrw: 1000 }))?.summary).toBe("기본 30분 1,000원");
  });
  it("says when the maximum fare applies", () => {
    const r = returned({ rideMinutes: 700, fareKrw: 20000, extraKrw: 19000 });
    expect(fareBreakdown(r)).toEqual({
      summary: "기본 30분 1,000원 + 추가 10분 × 67 = 20,100원",
      capped: "최대 요금 20,000원까지만 받아요",
    });
  });
  it("uses the rule pinned on the rental, not the one shown when reserving", () => {
    const pinned = { version: 3, baseMinutes: 20, baseKrw: 800, unitMinutes: 5, unitKrw: 100, maxKrw: 5000, holdMinutes: 10 };
    expect(fareBreakdown(returned({ feeRule: pinned, rideMinutes: 47, fareKrw: 1400 }))?.summary).toBe("기본 20분 800원 + 추가 5분 × 6 = 600원");
  });
  it("explains nothing it cannot match to the server's fare, or before the return", () => {
    expect(fareBreakdown(returned({ fareKrw: 1700 }))).toBeNull();
    expect(fareBreakdown(returned({ rideMinutes: undefined }))).toBeNull();
    expect(fareBreakdown(returned({ fareKrw: undefined }))).toBeNull();
    expect(fareBreakdown(returned({ feeRule: { ...feeRule, unitMinutes: 0 } }))).toBeNull();
  });
});

const MIN = 60_000;

describe("fareAt", () => {
  // 서버의 요금 계산(internal/shared/feerule Rule.Fare)과 같은 경계
  it.each([
    [0, 1000],
    [30 * MIN, 1000], // 딱 30분은 기본 요금
    [30 * MIN + 1, 1300], // 넘는 순간 한 단위
    [40 * MIN, 1300],
    [40 * MIN + 1, 1600],
    [47 * MIN, 1600],
    [60 * MIN, 1900],
    [120 * MIN, 3700],
    [24 * 60 * MIN, 20000], // 최대 요금
  ])("is the server's fare after %d ms", (ms, krw) => {
    expect(fareAt(feeRule, ms)).toBe(krw);
  });
});

describe("expectedFares", () => {
  it("shows the base time, one hour, two hours and the maximum", () => {
    expect(expectedFares(feeRule)).toEqual([
      { label: "30분까지", krw: 1000 },
      { label: "1시간", krw: 1900 },
      { label: "2시간", krw: 3700 },
      { label: "최대", krw: 20000 },
    ]);
  });
  it("leaves out a time inside the base time, and one that already costs the maximum", () => {
    expect(expectedFares({ ...feeRule, baseMinutes: 60 }).map((f) => f.label)).toEqual(["1시간까지", "2시간", "최대"]);
    expect(expectedFares({ ...feeRule, maxKrw: 1900 })).toEqual([
      { label: "30분까지", krw: 1000 },
      { label: "최대", krw: 1900 },
    ]);
  });
});

describe("minutesText and extraRuleText", () => {
  it("says minutes the way people do", () => {
    expect([30, 60, 90, 120, 0].map(minutesText)).toEqual(["30분", "1시간", "1시간 30분", "2시간", "0분"]);
  });
  it("states the rule with its own numbers", () => {
    expect(extraRuleText(feeRule)).toBe("30분이 넘으면 10분마다 300원이 붙어요.");
    expect(extraRuleText({ ...feeRule, baseMinutes: 20, unitMinutes: 5, unitKrw: 100 })).toBe("20분이 넘으면 5분마다 100원이 붙어요.");
  });
});

describe("nextFareText", () => {
  const startedAt = "2026-12-14T09:00:00+09:00";
  const at = (ms: number, currentFareKrw: number | undefined, over: Partial<Rental> = {}) =>
    nextFareText(returned({ state: "in_use", startedAt, currentFareKrw, ...over }), Date.parse(startedAt) + ms);

  it("counts the base time down to the last second", () => {
    expect(at(0, 1000)).toBe("기본 30분이 30:00 남았어요.");
    expect(at(754_000, 1000)).toBe("기본 30분이 17:26 남았어요.");
    expect(at(30 * MIN, 1000)).toBe("기본 30분이 0:00 남았어요.");
  });
  it("then says when the next amount is added and how much", () => {
    expect(at(30 * MIN + 1000, 1300)).toBe("9:59 뒤에 300원이 더 붙어요.");
    expect(at(47 * MIN, 1600)).toBe("3:00 뒤에 300원이 더 붙어요.");
  });
  it("names only what is left up to the maximum", () => {
    // 1,000 + 63 × 300 = 19,900원: 다음에는 100원만 더 붙는다
    expect(at(660 * MIN, 19900)).toBe("0:00 뒤에 100원이 더 붙어요.");
  });
  it("says the maximum is reached from the server's fare alone, whatever the phone clock says", () => {
    expect(at(0, 20000)).toBe("최대 요금이에요. 더 타도 20,000원까지만 받아요.");
  });
  it("counts nothing down while the phone clock and the server disagree", () => {
    expect(at(1000, 1600)).toBeNull(); // 서버 시계가 앞서 있다
    expect(at(47 * MIN, 1000)).toBeNull(); // 휴대폰 시계가 앞서 있다
  });
  it("never shows more than the base time when the phone clock is a little behind", () => {
    expect(at(-5000, 1000)).toBe("기본 30분이 30:00 남았어요.");
  });
  it("says nothing before the ride starts or without the server's fare", () => {
    expect(at(0, undefined)).toBeNull();
    expect(at(0, 1000, { startedAt: undefined })).toBeNull();
  });
});

describe("extraView", () => {
  it("shows the payment window while due, and waiting once the approval was asked", () => {
    expect(extraView(returned({}), false)).toBe("pay");
    expect(extraView(returned({}), true)).toBe("waiting");
  });
  it("shows the paid time once the extra fare was paid", () => {
    expect(extraView(returned({ state: "settled", extraPaidAt: "2026-12-14T09:48:10+09:00" }), true)).toBe("paid");
  });
  it("shows nothing for a rental without an extra fare", () => {
    expect(extraView(returned({ state: "settled", extraKrw: 0 }), false)).toBe("none");
    expect(extraView(returned({ state: "in_use" }), false)).toBe("none");
  });
});

describe("extraAmount and texts", () => {
  it("takes the amount of the payment window, else the extra fare", () => {
    expect(extraAmount(returned({ extraCheckout: { orderId: "r1-x", amountKrw: 600, token: "t" }, extraKrw: 0 }))).toBe(600);
    expect(extraAmount(returned({}))).toBe(600);
    expect(extraAmount(returned({ extraKrw: undefined }))).toBe(0);
  });
  it("asks for the extra fare and confirms it", () => {
    expect(extraDueText(returned({}))).toBe("30분을 넘겨 탄 추가 요금 600원을 내 주세요.");
    expect(extraDueText(returned({ feeRule: { ...feeRule, baseMinutes: 20 } }))).toBe("20분을 넘겨 탄 추가 요금 600원을 내 주세요.");
    expect(extraPaidNotice(returned({}))).toEqual({ kind: "ok", text: "추가 요금 600원을 냈어요" });
    expect(EXTRA_WAITING_TEXT).toContain("확인하고 있어요");
  });
});

describe("operatorEndText", () => {
  const lockedAt = "2026-12-14T09:48:10+09:00";
  it("says up to when the fare was counted, whether that is the report or the moment the ride was ended", () => {
    expect(operatorEndText({ endedByOperator: true, lockedAt })).toBe("운영자가 이용을 끝냈어요. 요금은 12월 14일 09:48까지만 계산했어요.");
  });
  it("says nothing for a ride the person ended by locking the bike, or before the time is known", () => {
    expect(operatorEndText({ lockedAt })).toBeNull();
    expect(operatorEndText({ endedByOperator: true })).toBeNull();
  });
});

describe("koreanDateTime", () => {
  it("shows Korean month, day and time, dropping the seconds", () => {
    expect(koreanDateTime("2026-12-14T09:48:59+09:00")).toBe("12월 14일 09:48");
  });
  it("uses Korean time whatever zone the server wrote", () => {
    expect(koreanDateTime("2026-12-31T15:30:00Z")).toBe("1월 1일 00:30");
  });
});

describe("extraErrorText", () => {
  it("has its own words for the extra payment", () => {
    expect(extraErrorText("NO_EXTRA_FARE", "x")).toBe("낼 추가 요금이 없어요.");
    expect(extraErrorText("PAYMENT_IN_PROGRESS", "x")).toBe("앞서 낸 추가 요금 결제를 확인하고 있어요. 잠시만 기다려 주세요.");
    expect(extraErrorText("PAYMENT_UNAVAILABLE", "x")).toBe("지금은 결제를 받을 수 없어요. 잠시 뒤 다시 시도해 주세요.");
  });
  it("falls back to the shared words, then to the server's", () => {
    expect(extraErrorText("PAYMENT_DECLINED", "x")).toBe("카드 결제가 승인되지 않았어요. 다시 시도해 주세요.");
    expect(extraErrorText("SOMETHING_NEW", "서버 문구")).toBe("서버 문구");
    expect(extraErrorText(undefined, "서버 문구")).toBe("서버 문구");
  });
});
