import { describe, expect, it } from "vitest";
import {
  UNLOCK_NO_ANSWER_MS,
  UNLOCK_SLOW_MS,
  elapsed,
  errorText,
  koreanClock,
  nextAction,
  pollInterval,
  progress,
  remaining,
  rentalLabel,
  secondsLeft,
  stateLabel,
  unlockSlowText,
  waitText,
  won,
} from "./rental";

describe("stateLabel", () => {
  it("names every state in Korean", () => {
    expect(stateLabel("payment_pending")).toBe("결제 확인 중");
    expect(stateLabel("in_use")).toBe("이용 중");
    expect(stateLabel("settled")).toBe("반납 완료");
    expect(stateLabel("refunding")).toBe("결제 취소 중");
    expect(stateLabel("refunded")).toBe("결제 취소됨");
  });
});

describe("rentalLabel", () => {
  it("does not call it a return when the operator ended the ride", () => {
    expect(rentalLabel({ state: "settled" })).toBe("반납 완료");
    expect(rentalLabel({ state: "settled", endedByOperator: true })).toBe("이용 종료");
  });
  it("keeps the name of every other state", () => {
    expect(rentalLabel({ state: "due", endedByOperator: true })).toBe("추가 요금 있음");
    expect(rentalLabel({ state: "refunded", endedByOperator: true })).toBe("결제 취소됨");
  });
});

describe("waitText", () => {
  it("says what the system is working on", () => {
    expect(waitText({ state: "payment_pending" })).toBe("결제 결과를 확인하고 있어요…");
    expect(waitText({ state: "unlocking" })).toBe("잠금을 푸는 중이에요…");
    expect(waitText({ state: "returning" })).toBe("반납을 확인하고 요금을 정하고 있어요…");
    expect(waitText({ state: "in_use" })).toBe("처리하고 있어요…");
  });
  it("does not speak of a return when the operator ended the ride", () => {
    expect(waitText({ state: "returning", endedByOperator: true })).toBe("운영자가 이용을 끝냈어요. 요금을 정하고 있어요…");
  });
});

describe("nextAction", () => {
  it("asks to pay until the approval was requested", () => {
    expect(nextAction("payment_pending")).toBe("pay");
    expect(nextAction("payment_pending", true)).toBe("wait");
  });
  it("follows the ride from reservation to return", () => {
    expect(nextAction("reserved")).toBe("unlock");
    expect(nextAction("unlocking")).toBe("wait");
    expect(nextAction("in_use")).toBe("ride");
    expect(nextAction("returning")).toBe("wait");
  });
  it("shows the receipt after the return and nothing for other ends", () => {
    expect(nextAction("settled")).toBe("receipt");
    expect(nextAction("due")).toBe("receipt");
    expect(nextAction("cancelled")).toBe("none");
  });
  it("never keeps the person waiting on a payment the server cancels by itself", () => {
    expect(nextAction("refunding")).toBe("none");
    expect(nextAction("refunding", true)).toBe("none");
    expect(nextAction("refunded")).toBe("none");
  });
});

describe("pollInterval", () => {
  it("polls every second while the system works", () => {
    expect(pollInterval("unlocking")).toBe(1000);
    expect(pollInterval("payment_pending")).toBe(1000);
    expect(pollInterval("returning")).toBe(1000);
  });
  it("polls every 3 seconds otherwise", () => {
    expect(pollInterval("in_use")).toBe(3000);
    expect(pollInterval(undefined)).toBe(3000);
    expect(pollInterval("due")).toBe(3000);
    expect(pollInterval("refunding")).toBe(3000);
    expect(pollInterval("refunded")).toBe(3000);
  });
  it("polls every second while an extra fare approval is awaited", () => {
    expect(pollInterval("due", true)).toBe(1000);
  });
});

describe("unlockSlowText", () => {
  it("adds one sentence once the lock has not opened for 15 seconds", () => {
    expect(unlockSlowText("unlocking", 0)).toBeNull();
    expect(unlockSlowText("unlocking", UNLOCK_SLOW_MS - 1)).toBeNull();
    expect(unlockSlowText("unlocking", 15_000)).toBe("1분 안에 잠금이 풀리지 않으면 결제는 자동으로 취소돼요.");
  });
  it("stays the same sentence while the wait goes on, so it is read out once", () => {
    expect(unlockSlowText("unlocking", 59_000)).toBe(unlockSlowText("unlocking", 15_000));
  });
  it("after 75 seconds no longer promises the minute: the manufacturer has not answered", () => {
    const noAnswer = "자전거 회사가 아직 답하지 않아 1분마다 다시 확인하고 있어요. 잠금이 풀리지 않았다면 답이 오는 대로 결제는 자동으로 취소돼요.";
    expect(unlockSlowText("unlocking", UNLOCK_NO_ANSWER_MS - 1)).toBe(unlockSlowText("unlocking", 15_000));
    expect(unlockSlowText("unlocking", 75_000)).toBe(noAnswer);
    expect(unlockSlowText("unlocking", 600_000)).toBe(noAnswer);
  });
  it("says nothing for the other waits", () => {
    expect(unlockSlowText("returning", 60_000)).toBeNull();
    expect(unlockSlowText("returning", 80_000)).toBeNull();
    expect(unlockSlowText("payment_pending", 60_000)).toBeNull();
  });
});

describe("remaining and elapsed", () => {
  const base = Date.parse("2026-12-10T09:00:00+09:00");
  it("formats minutes and seconds", () => {
    expect(remaining("2026-12-10T09:03:00+09:00", base + 19_000)).toBe("2:41");
    expect(elapsed("2026-12-10T09:00:00+09:00", base + 754_000)).toBe("12:34");
  });
  it("adds hours from one hour", () => {
    expect(elapsed("2026-12-10T09:00:00+09:00", base + 3_725_000)).toBe("1:02:05");
  });
  it("never goes below zero", () => {
    expect(remaining("2026-12-10T08:59:00+09:00", base)).toBe("0:00");
    expect(elapsed("2026-12-10T09:01:00+09:00", base)).toBe("0:00");
  });
});

describe("won", () => {
  it("formats whole won", () => {
    expect(won(1600)).toBe("1,600원");
    expect(won(undefined)).toBe("0원");
  });
});

describe("progress", () => {
  it("marks the current step", () => {
    expect(progress("payment_pending")).toEqual(["now", "todo", "todo", "todo", "todo"]);
    expect(progress("in_use")).toEqual(["done", "done", "now", "todo", "todo"]);
    expect(progress("due")).toEqual(["done", "done", "done", "done", "now"]);
  });
  it("is all done once settled", () => {
    expect(progress("settled")).toEqual(["done", "done", "done", "done", "done"]);
  });
  it("starts at the beginning for other states", () => {
    expect(progress("cancelled")[0]).toBe("now");
  });
  it("has no current step once the payment is being cancelled", () => {
    expect(progress("refunding")).toEqual(["todo", "todo", "todo", "todo", "todo"]);
    expect(progress("refunded")).toEqual(["todo", "todo", "todo", "todo", "todo"]);
  });
});

describe("secondsLeft", () => {
  const base = Date.parse("2026-12-10T09:00:00+09:00");
  it("rounds part seconds up so the hold ends only at the deadline", () => {
    expect(secondsLeft("2026-12-10T09:05:00+09:00", base)).toBe(300);
    expect(secondsLeft("2026-12-10T09:05:00+09:00", base + 299_500)).toBe(1);
  });
  it("is zero at and after the deadline", () => {
    expect(secondsLeft("2026-12-10T09:05:00+09:00", base + 300_000)).toBe(0);
    expect(secondsLeft("2026-12-10T09:05:00+09:00", base + 400_000)).toBe(0);
  });
});

describe("koreanClock", () => {
  it("shows Korean time whatever offset the server used", () => {
    expect(koreanClock("2026-12-10T05:05:00Z")).toBe("14:05");
    expect(koreanClock("2026-12-10T14:05:00+09:00")).toBe("14:05");
  });
  it("rounds up to the next minute so the time shown is sure to work", () => {
    expect(koreanClock("2026-12-10T14:05:01+09:00")).toBe("14:06");
  });
  it("wraps past midnight with two-digit hours", () => {
    expect(koreanClock("2026-12-10T15:59:30Z")).toBe("01:00");
  });
});

describe("errorText", () => {
  it("uses the screen text for known codes", () => {
    expect(errorText("BIKE_TAKEN", "x")).toContain("먼저 예약");
  });
  it("sends a person with an unpaid extra fare to pay it first", () => {
    expect(errorText("UNPAID_FARE", "x")).toBe("내지 않은 추가 요금이 있어요. 추가 요금을 내면 바로 예약할 수 있어요.");
  });
  it("asks for the consent before a reservation", () => {
    expect(errorText("CONSENT_REQUIRED", "x")).toBe("이용약관과 개인정보 수집·이용에 동의하면 예약할 수 있어요.");
  });
  it("explains the reservation hours and that returns always work", () => {
    expect(errorText("OUTSIDE_HOURS", "x")).toBe("예약은 공휴일을 뺀 평일 오전 8시부터 오후 10시 전까지 할 수 있어요. 반납은 언제나 돼요.");
  });
  it("says that nothing was paid when new reservations are paused", () => {
    expect(errorText("RESERVATIONS_PAUSED", "x")).toBe("연결 문제로 예약하지 못했어요. 돈은 나가지 않았어요. 잠시 뒤 다시 시도해 주세요.");
  });
  it("tells when the same bike can be reserved again, in Korean time", () => {
    expect(errorText("RESERVE_COOLDOWN", "x", "2026-12-10T05:12:00Z")).toBe(
      "방금 취소·만료한 자전거예요. 14:12부터 다시 예약할 수 있어요 (다른 자전거는 바로 돼요).",
    );
    expect(errorText("RESERVE_COOLDOWN", "x")).toBe("방금 취소·만료한 자전거예요. 5분 뒤에 다시 예약할 수 있어요 (다른 자전거는 바로 돼요).");
  });
  it("asks to retry a cancel while the card approval is pending", () => {
    expect(errorText("PAYMENT_IN_PROGRESS", "x")).toContain("잠시 뒤 다시");
    expect(errorText("RESERVATION_EXPIRED", "x")).toBe("예약 시간이 지났어요.");
  });
  it("falls back to the server message", () => {
    expect(errorText("SOMETHING_NEW", "서버 문구")).toBe("서버 문구");
    expect(errorText(undefined, "서버 문구")).toBe("서버 문구");
  });
});
