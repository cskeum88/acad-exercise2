import { describe, expect, it } from "vitest";
import { bikeIdFromQr, cameraErrorText } from "./qr";

describe("bikeIdFromQr", () => {
  it("reads the bike number, ignoring whitespace around it", () => {
    expect(bikeIdFromQr("B001")).toBe("B001");
    expect(bikeIdFromQr("  B010\n")).toBe("B010");
    expect(bikeIdFromQr("campus-07")).toBe("campus-07");
  });
  it("takes 1 to 20 characters", () => {
    expect(bikeIdFromQr("7")).toBe("7");
    expect(bikeIdFromQr("A".repeat(20))).toBe("A".repeat(20));
    expect(bikeIdFromQr("A".repeat(21))).toBeNull();
    expect(bikeIdFromQr("")).toBeNull();
    expect(bikeIdFromQr("   ")).toBeNull();
  });
  it("refuses anything that is not a bike number", () => {
    expect(bikeIdFromQr("https://example.com/B001")).toBeNull();
    expect(bikeIdFromQr("B001 B002")).toBeNull();
    expect(bikeIdFromQr("B001\nB002")).toBeNull();
    expect(bikeIdFromQr("정문1")).toBeNull();
  });
});

describe("cameraErrorText", () => {
  it("tells what to do for each reason", () => {
    expect(cameraErrorText("")).toContain("https");
    expect(cameraErrorText("NotAllowedError")).toContain("허용");
    expect(cameraErrorText("NotFoundError")).toContain("찾지 못했어요");
    expect(cameraErrorText("NotReadableError")).toContain("다른 앱");
    expect(cameraErrorText("AbortError")).toBe(cameraErrorText("NotReadableError"));
  });
});
