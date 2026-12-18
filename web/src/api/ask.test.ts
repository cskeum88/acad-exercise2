import { describe, expect, it } from "vitest";
import { ask } from "./ask";
import type { ApiError } from "./client";

const answer = <T>(status: number, body: { data?: T; error?: unknown }) =>
  Promise.resolve({ ...(body as { data?: T; error?: ApiError }), response: new Response(null, { status }) });

describe("ask", () => {
  it("gives the data and the status", async () => {
    expect(await ask(answer(201, { data: { kind: "tire" } }))).toEqual({ status: 201, data: { kind: "tire" } });
  });
  it("gives the server's code and message", async () => {
    const error = { code: "FAULT_REPORT_CLOSED", message: "서버 문구" };
    expect(await ask(answer(409, { error }))).toEqual({ status: 409, error });
  });
  it("has words for an error that is not ours, like a gateway page or an empty answer", async () => {
    const broken = { code: undefined, message: "지금은 처리하지 못했어요. 잠시 뒤 다시 시도해 주세요." };
    expect(await ask(answer(502, { error: "<html>" }))).toEqual({ status: 502, error: broken });
    expect(await ask(answer(500, {}))).toEqual({ status: 500, error: broken });
  });
  it("turns a lost connection into an error instead of failing", async () => {
    expect(await ask(Promise.reject(new TypeError("Failed to fetch")))).toEqual({
      status: 0,
      error: { message: "서버에 연결하지 못했어요. 잠시 뒤 다시 시도해 주세요." },
    });
  });
});
