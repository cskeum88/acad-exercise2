import { describe, expect, it } from "vitest";
import { CATEGORIES, EMPTY_AUDIT, actionLabel, actorLabel, auditFormError, auditQuery, auditTarget } from "./auditLog";

describe("categories", () => {
  it("offers all five and starts with what administrators changed", () => {
    expect(CATEGORIES.map((c) => c.id).sort()).toEqual(["access", "all", "changes", "personal", "rejected"]);
    expect(EMPTY_AUDIT.category).toBe(CATEGORIES[0].id);
    expect(CATEGORIES[0]).toEqual({ id: "changes", label: "관리자가 바꾼 것" });
  });
});

describe("actionLabel", () => {
  it("names what the operators do in Korean", () => {
    expect(["admin.person_viewed", "admin.ride_ended", "admin.fault_resolved", "admin.refund_retried", "admin.mismatch_checked"].map(actionLabel)).toEqual([
      "이용자 확인",
      "이용 종료",
      "고장 신고 처리",
      "결제 취소 다시 시도",
      "결제 불일치 확인",
    ]);
  });
  it("names what the commands on the server do to administrators", () => {
    expect(["admin.account_added", "admin.account_disabled", "admin.account_enabled", "admin.password_reset", "admin.otp_reset"].map(actionLabel)).toEqual([
      "관리자 추가",
      "관리자 막음",
      "관리자 다시 쓰게 함",
      "관리자 비밀번호 바꿈",
      "관리자 인증 앱 등록 지움",
    ]);
  });
  it("shows an action it does not know as it is", () => {
    expect(actionLabel("admin.something_new")).toBe("admin.something_new");
  });
});

describe("actorLabel", () => {
  it("explains actors that are not a person and keeps the value to search for", () => {
    expect(actorLabel("system")).toBe("서버 (system)");
    expect(actorLabel("anonymous")).toBe("로그인 안 함 (anonymous)");
    expect(actorLabel("server-cli")).toBe("서버 명령줄 (server-cli)");
    expect(actorLabel("admin")).toBe("admin");
  });
});

describe("auditTarget", () => {
  it("links a rental and leaves the rest as text", () => {
    expect(auditTarget("rental:3f2a-01")).toEqual({ text: "rental:3f2a-01", href: "#rentals/3f2a-01" });
    expect(auditTarget("person:p_1234")).toEqual({ text: "person:p_1234" });
    expect(auditTarget("/admin/api/v1/login")).toEqual({ text: "/admin/api/v1/login" });
  });
});

describe("auditQuery", () => {
  it("sends only the category when nothing else is filled in", () => {
    expect(auditQuery(EMPTY_AUDIT)).toEqual({ category: "changes" });
  });
  it("turns Korean dates into times, with the last day included", () => {
    expect(auditQuery({ category: "all", actor: " admin ", from: "2026-12-17", to: "2026-12-17" }, 990)).toEqual({
      category: "all",
      actor: "admin",
      from: "2026-12-16T15:00:00.000Z", // 한국 12월 17일 0시
      to: "2026-12-17T15:00:00.000Z", // 한국 12월 18일 0시 전까지
      before: 990,
    });
    expect(auditQuery({ ...EMPTY_AUDIT, to: "2026-12-31" }).to).toBe("2026-12-31T15:00:00.000Z");
  });
  it("refuses a range that ends before it starts", () => {
    expect(auditFormError({ ...EMPTY_AUDIT, from: "2026-12-17", to: "2026-12-16" })).toContain("끝 날짜가 시작 날짜보다 빨라요");
    expect(auditFormError({ ...EMPTY_AUDIT, from: "2026-12-17", to: "2026-12-17" })).toBeNull();
    expect(auditFormError({ ...EMPTY_AUDIT, from: "2026-12-17" })).toBeNull();
    expect(auditFormError({ ...EMPTY_AUDIT, to: "2026-12-17" })).toBeNull();
  });
});
