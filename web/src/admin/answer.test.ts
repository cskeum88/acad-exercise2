import { describe, expect, it } from "vitest";
import { answerOf } from "./answer";

const response = (status: number) => new Response(null, { status });
const error = (code: string, message: string) => ({ code, message });

describe("answerOf", () => {
  it("hands over what the server sent", () => {
    expect(answerOf({ data: { openFaults: 2 }, response: response(200) })).toEqual({ kind: "ok", data: { openFaults: 2 } });
  });
  it("sends the operator back to login on 401, whatever the code", () => {
    expect(answerOf({ error: error("UNAUTHENTICATED", "로그인이 필요합니다"), response: response(401) })).toEqual({ kind: "expired" });
  });
  it("treats 409 and 404 as a list that is out of date, with the server's message", () => {
    expect(answerOf({ error: error("FAULT_RESOLVED", "이미 처리한 신고입니다"), response: response(409) })).toEqual({ kind: "stale", text: "이미 처리한 신고입니다" });
    expect(answerOf({ error: error("PERSON_NOT_FOUND", "그 학번·교번의 이용자가 없습니다"), response: response(404) })).toEqual({
      kind: "stale",
      text: "그 학번·교번의 이용자가 없습니다",
    });
  });
  it("shows any other error where it happened", () => {
    expect(answerOf({ error: error("REASON_REQUIRED", "x"), response: response(400) })).toEqual({ kind: "failed", text: "사유를 1~200자로 적어 주세요." });
    expect(answerOf({ response: response(502) })).toEqual({ kind: "failed", text: "처리하지 못했어요. 잠시 뒤 다시 시도해 주세요." });
  });
});
