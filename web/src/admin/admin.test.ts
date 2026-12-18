import { describe, expect, it } from "vitest";
import {
  IDLE_LOGOUT_TEXT,
  REASON_MAX,
  STATUSES,
  charCount,
  clockTime,
  countByStatus,
  dateTime,
  errorText,
  exactTime,
  idleExpired,
  isOtp,
  markerLabel,
  minutesText,
  otpDigits,
  outsideText,
  pastTime,
  reasonError,
  statusColor,
  statusLabel,
  suspendedWhileBusy,
  suspensionText,
  won,
} from "./admin";
import type { AdminBike } from "./api/client";

const bike = (over: Partial<AdminBike>): AdminBike => ({
  id: "B001",
  name: "정문 1",
  mapX: 120,
  mapY: 420,
  outsideCampus: false,
  batteryPercent: 92,
  batteryLow: false,
  openFaults: [],
  status: "available",
  suspended: false,
  ...over,
});

describe("statusLabel and statusColor", () => {
  it("names every status the way the summary shows it", () => {
    expect(STATUSES.map(statusLabel)).toEqual(["이용 가능", "예약", "이용 중", "이용 중지"]);
  });
  it("gives every status its own colour from the screen palette", () => {
    const colours = STATUSES.map(statusColor);
    expect(new Set(colours).size).toBe(4);
    expect(statusColor("available")).toBe("#17784A");
    expect(statusColor("suspended")).toBe("#9A4A08");
  });
});

describe("countByStatus", () => {
  it("counts each bike once so the counts add up to all bikes", () => {
    const bikes = [
      bike({ status: "available" }),
      bike({ status: "available" }),
      bike({ status: "reserved" }),
      bike({ status: "in_use", suspended: true }), // 이용 중지했지만 타는 중: 이용 중으로 센다
      bike({ status: "suspended", suspended: true }),
    ];
    const counts = countByStatus(bikes);
    expect(counts).toEqual({ available: 2, reserved: 1, in_use: 1, suspended: 1 });
    expect(Object.values(counts).reduce((a, b) => a + b, 0)).toBe(bikes.length);
  });
  it("shows zeros for an empty list", () => {
    expect(countByStatus([])).toEqual({ available: 0, reserved: 0, in_use: 0, suspended: 0 });
  });
});

describe("suspendedWhileBusy", () => {
  it("is true only for a suspended bike whose reservation or ride is still going", () => {
    expect(suspendedWhileBusy({ status: "in_use", suspended: true })).toBe(true);
    expect(suspendedWhileBusy({ status: "reserved", suspended: true })).toBe(true);
    expect(suspendedWhileBusy({ status: "suspended", suspended: true })).toBe(false);
    expect(suspendedWhileBusy({ status: "in_use", suspended: false })).toBe(false);
  });
});

describe("outsideText", () => {
  it("counts the bikes outside the campus, whatever their status", () => {
    const bikes = [bike({}), bike({ outsideCampus: true }), bike({ outsideCampus: true, status: "in_use" })];
    expect(outsideText(bikes)).toBe("캠퍼스 밖 2대");
    // 상태별 개수에는 섞이지 않는다: 합은 그대로 전체 대수다.
    expect(Object.values(countByStatus(bikes)).reduce((a, b) => a + b, 0)).toBe(bikes.length);
  });
  it("shows nothing when every bike is on the campus", () => {
    expect(outsideText([bike({}), bike({})])).toBe("");
    expect(outsideText([])).toBe("");
  });
});

describe("markerLabel", () => {
  it("reads out the status, then a suspension during a ride, then outside the campus", () => {
    expect(markerLabel(bike({}))).toBe("이용 가능");
    expect(markerLabel(bike({ outsideCampus: true }))).toBe("이용 가능, 캠퍼스 밖");
    expect(markerLabel(bike({ status: "in_use", suspended: true }))).toBe("이용 중, 이용 중지됨");
    expect(markerLabel(bike({ status: "in_use", suspended: true, outsideCampus: true }))).toBe("이용 중, 이용 중지됨, 캠퍼스 밖");
    expect(markerLabel(bike({ status: "suspended", suspended: true, outsideCampus: true }))).toBe("이용 중지, 캠퍼스 밖");
  });
  it("ends with a fault report that is not handled yet", () => {
    expect(markerLabel(bike({ openFaults: ["lock"] }))).toBe("이용 가능, 고장 신고 있음");
    expect(markerLabel(bike({ outsideCampus: true, openFaults: ["tire", "brake"] }))).toBe("이용 가능, 캠퍼스 밖, 고장 신고 있음");
  });
});

describe("errorText", () => {
  it("does not say which of ID, password or code was wrong", () => {
    const text = errorText("LOGIN_FAILED");
    expect(text).toContain("관리자 ID, 비밀번호, 인증 앱 번호");
  });
  it("tells a locked admin to wait 15 minutes", () => {
    expect(errorText("LOGIN_LOCKED")).toContain("15분");
  });
  it("explains the allow list, idle logout, enrollment, reason and missing bike", () => {
    expect(errorText("FORBIDDEN")).toContain("허용된 운영자 PC나 VPN");
    expect(errorText("UNAUTHENTICATED")).toBe(IDLE_LOGOUT_TEXT);
    expect(IDLE_LOGOUT_TEXT).toContain("30분 동안 쓰지 않아 로그아웃됐어요");
    expect(errorText("OTP_SETUP_FAILED")).toContain("다시 로그인");
    expect(errorText("REASON_REQUIRED")).toContain("1~200자");
    expect(errorText("BIKE_NOT_FOUND")).toContain("찾지 못했어요");
  });
  it("falls back to the server message, then to a general one", () => {
    expect(errorText("SOMETHING_NEW", "서버 문구")).toBe("서버 문구");
    expect(errorText("SOMETHING_NEW")).toContain("잠시 뒤 다시 시도");
    expect(errorText("", "")).toContain("잠시 뒤 다시 시도");
  });
});

describe("reasonError", () => {
  it("needs at least one character after trimming", () => {
    expect(reasonError("")).toBe("사유를 적어 주세요.");
    expect(reasonError("   \n ")).toBe("사유를 적어 주세요.");
    expect(reasonError(" 펑크 ")).toBeNull();
  });
  it("allows up to 200 characters, counting each Korean letter as one", () => {
    expect(reasonError("가".repeat(REASON_MAX))).toBeNull();
    expect(reasonError("가".repeat(REASON_MAX + 1))).toBe("사유는 200자까지 적을 수 있어요. 지금 201자예요.");
    expect(reasonError(`  ${"a".repeat(REASON_MAX)}  `)).toBeNull();
  });
  it("names what is missing with the right particle", () => {
    expect(reasonError("", "처리 내용")).toBe("처리 내용을 적어 주세요.");
    expect(reasonError("가".repeat(201), "처리 내용")).toBe("처리 내용은 200자까지 적을 수 있어요. 지금 201자예요.");
  });
  it("counts an emoji as one character", () => {
    expect(charCount("🚲")).toBe(1);
    expect(charCount("바퀴 🚲")).toBe(4);
  });
});

describe("otp input", () => {
  it("keeps only digits, at most six", () => {
    expect(otpDigits("123 456")).toBe("123456");
    expect(otpDigits("12a34-5678")).toBe("123456");
    expect(otpDigits("")).toBe("");
  });
  it("accepts exactly six digits", () => {
    expect(isOtp("012345")).toBe(true);
    expect(isOtp("12345")).toBe(false);
    expect(isOtp("1234567")).toBe(false);
    expect(isOtp("12345a")).toBe(false);
  });
});

describe("time on screen", () => {
  it("shows the list time on the campus (Seoul) clock", () => {
    expect(clockTime("2026-12-10T05:04:03Z")).toBe("14:04:03");
    expect(clockTime("not a time")).toBe("");
  });
  it("shows the suspension time as month, day and Seoul time", () => {
    expect(dateTime("2026-12-10T15:30:00Z")).toBe("12월 11일 00:30");
    expect(dateTime(undefined)).toBe("");
    expect(dateTime("bad")).toBe("");
  });
  it("adds the year to a past time only when it is not this year, on the Seoul calendar", () => {
    const now = Date.parse("2027-01-05T00:00:00Z");
    expect(pastTime("2026-12-10T05:04:00Z", now)).toBe("2026년 12월 10일 14:04");
    expect(pastTime("2026-12-31T15:30:00Z", now)).toBe("1월 1일 00:30"); // 서울은 벌써 2027년
    expect(pastTime(undefined, now)).toBe("");
    expect(pastTime("bad", now)).toBe("");
  });
  it("shows audit times to the second, in digits", () => {
    expect(exactTime("2026-12-10T05:04:03Z")).toBe("2026-12-10 14:04:03");
    expect(exactTime("2026-12-10T15:00:00Z")).toBe("2026-12-11 00:00:00");
    expect(exactTime("bad")).toBe("");
  });
});

describe("money and minutes", () => {
  it("shows whole won with separators", () => {
    expect(won(0)).toBe("0원");
    expect(won(20000)).toBe("20,000원");
  });
  it("shows minutes as hours and minutes", () => {
    expect([0, 47, 60, 125].map(minutesText)).toEqual(["0분", "47분", "1시간", "2시간 5분"]);
  });
});

describe("suspensionText", () => {
  it("joins reason, admin and time for a suspended bike", () => {
    const b = bike({ suspended: true, status: "suspended", suspendedReason: "앞바퀴 펑크", suspendedBy: "admin", suspendedAt: "2026-12-10T05:04:00Z" });
    expect(suspensionText(b)).toBe("앞바퀴 펑크 · admin · 12월 10일 14:04");
  });
  it("shows a bike the server suspended by itself as 자동, not as an admin ID", () => {
    const b = bike({ suspended: true, status: "suspended", suspendedReason: "잠금이 풀리지 않음", suspendedBy: "system", suspendedAt: "2026-12-10T05:04:00Z" });
    expect(suspensionText(b)).toBe("잠금이 풀리지 않음 · 자동 · 12월 10일 14:04");
  });
  it("does not say 자동 twice when the server's reason already says it", () => {
    const b = bike({ suspended: true, status: "suspended", suspendedReason: "브레이크 고장 신고 (자동 중지)", suspendedBy: "system", suspendedAt: "2026-12-10T05:04:00Z" });
    expect(suspensionText(b)).toBe("브레이크 고장 신고 (자동 중지) · 12월 10일 14:04");
    expect(suspensionText({ ...b, suspendedReason: undefined })).toBe("자동 · 12월 10일 14:04");
  });
  it("leaves out what the server did not send", () => {
    expect(suspensionText(bike({ suspended: true, suspendedReason: "점검" }))).toBe("점검");
  });
  it("is empty for a bike in service", () => {
    expect(suspensionText(bike({ suspended: false, suspendedReason: "지난 사유" }))).toBe("");
  });
});

describe("idleExpired", () => {
  const t0 = Date.parse("2026-12-10T05:00:00Z");
  it("logs out after the idle time with no clicks or typing", () => {
    expect(idleExpired(t0, t0 + 1800_000 - 1, 1800)).toBe(false);
    expect(idleExpired(t0, t0 + 1800_000, 1800)).toBe(true);
  });
});
