import { afterEach, describe, expect, it, vi } from "vitest";
import { mockJamBike, mockOutage } from "./client";

describe("mockJamBike", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("asks the mock manufacturer to jam that bike", async () => {
    const fetch = vi.fn(() => Promise.resolve(new Response(null, { status: 204 })));
    vi.stubGlobal("fetch", fetch);
    expect(await mockJamBike("B001")).toBe(true);
    expect(fetch).toHaveBeenCalledExactlyOnceWith("/dev/vendor/bikes/B001/jam", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: '{"jammed":true}',
    });
  });
  it("is false when the server has no such route (real manufacturer)", async () => {
    vi.stubGlobal("fetch", () => Promise.resolve(new Response(null, { status: 404 })));
    expect(await mockJamBike("B001")).toBe(false);
  });
});

describe("mockOutage", () => {
  afterEach(() => vi.unstubAllGlobals());

  it.each([
    ["vendor", true, "/dev/vendor/outage", '{"down":true}'],
    ["pg", true, "/dev/pg/outage", '{"down":true}'],
    ["pg", false, "/dev/pg/outage", '{"down":false}'],
  ] as const)("cuts or restores %s (down: %s)", async (target, down, url, body) => {
    const fetch = vi.fn(() => Promise.resolve(new Response(null, { status: 204 })));
    vi.stubGlobal("fetch", fetch);
    expect(await mockOutage(target, down)).toBe(true);
    expect(fetch).toHaveBeenCalledExactlyOnceWith(url, { method: "POST", headers: { "Content-Type": "application/json" }, body });
  });
  it("is false when the server has no such route (real adapter)", async () => {
    vi.stubGlobal("fetch", () => Promise.resolve(new Response(null, { status: 404 })));
    expect(await mockOutage("pg", true)).toBe(false);
  });
});
