import { afterEach, describe, expect, it, vi } from "vitest";
import { reservePause, ridePauseHint, runOutageTest } from "./outage";

describe("reservePause", () => {
  it("tells why new reservations wait and that they come back by themselves", () => {
    expect(reservePause(true)).toEqual({
      notice: "자전거 회사나 카드 결제와 연결이 되지 않아 새 예약을 잠시 받지 않아요. 연결되면 저절로 다시 예약할 수 있어요.",
      reason: "연결이 돌아올 때까지 예약할 수 없어요.",
    });
  });
  it("says nothing while reservations are taken", () => {
    expect(reservePause(false)).toBeNull();
  });
});

describe("ridePauseHint", () => {
  it("tells a rider that a late return check does not change the fare", () => {
    expect(ridePauseHint(true)).toBe("지금 연결이 좋지 않아 반납 확인이 늦어질 수 있지만, 요금은 자물쇠를 잠근 시각으로 정해져요.");
    expect(ridePauseHint(false)).toBeNull();
  });
});

describe("runOutageTest", () => {
  afterEach(() => vi.unstubAllGlobals());

  // 모의 장애 경로를 흉내 낸다. refused 에 든 경로는 실제 연동이라 없는 것처럼 404 로 답한다.
  function server(refused: string[] = []) {
    const calls: string[] = [];
    vi.stubGlobal("fetch", (url: string, init: RequestInit) => {
      calls.push(`${url} ${init.body as string}`);
      return Promise.resolve(new Response(null, { status: refused.includes(url) ? 404 : 204 }));
    });
    return calls;
  }

  it("cuts only the bike company", async () => {
    const calls = server();
    expect(await runOutageTest("cutVendor")).toEqual({ kind: "ok", text: "모의로 자전거 회사 연결을 끊었어요. 1분 안에 새 예약이 막혀요." });
    expect(calls).toEqual(['/dev/vendor/outage {"down":true}']);
  });
  it("cuts only the card payment", async () => {
    const calls = server();
    expect(await runOutageTest("cutPg")).toEqual({ kind: "ok", text: "모의로 카드 결제 연결을 끊었어요. 1분 안에 새 예약이 막혀요." });
    expect(calls).toEqual(['/dev/pg/outage {"down":true}']);
  });
  it("restores both, because nobody knows which one is cut", async () => {
    const calls = server();
    expect(await runOutageTest("restore")).toEqual({
      kind: "ok",
      text: "모의로 끊은 연결을 모두 되돌렸어요. 1분 안에 다시 예약할 수 있어요.",
    });
    expect(calls).toEqual(['/dev/vendor/outage {"down":false}', '/dev/pg/outage {"down":false}']);
  });
  it("names the side that could not be changed", async () => {
    const calls = server(["/dev/pg/outage"]);
    expect(await runOutageTest("restore")).toEqual({ kind: "error", text: "카드 결제 연결을 바꾸지 못했어요. 모의 연동에서만 쓸 수 있어요." });
    expect(calls).toHaveLength(2); // 하나가 안 돼도 나머지는 되돌린다
  });
  it("reports an unreachable server instead of failing", async () => {
    vi.stubGlobal("fetch", () => Promise.reject(new TypeError("Failed to fetch")));
    expect(await runOutageTest("restore")).toEqual({
      kind: "error",
      text: "자전거 회사와 카드 결제 연결을 바꾸지 못했어요. 모의 연동에서만 쓸 수 있어요.",
    });
  });
});
