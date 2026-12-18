import { describe, expect, it } from "vitest";
import { CREDITS_HREF, HOME_HREF, MENU, historyHref, legalHref, parseRoute, routeKey } from "./route";

describe("parseRoute", () => {
  it("opens every menu item at its own address", () => {
    expect(MENU.map((m) => [m.label, parseRoute(m.href).screen])).toEqual([
      ["자전거", "home"],
      ["이용 내역", "history"],
      ["적립금", "credits"],
      ["약관", "legal"],
    ]);
    expect(MENU.map((m) => parseRoute(m.href).screen)).toEqual(MENU.map((m) => m.screen));
  });
  it("opens one rental and one document", () => {
    expect(parseRoute(historyHref("r-1"))).toEqual({ screen: "history", rentalId: "r-1" });
    expect(parseRoute(historyHref("a/b 한글"))).toEqual({ screen: "history", rentalId: "a/b 한글" });
    expect(parseRoute(legalHref("privacy_consent"))).toEqual({ screen: "legal", kind: "privacy_consent" });
  });
  it("opens the list without a detail", () => {
    expect(parseRoute("#/history/")).toEqual({ screen: "history", rentalId: null });
    expect(parseRoute("#/legal")).toEqual({ screen: "legal", kind: null });
  });
  it.each(["", "#", "#/", "#/nowhere", "#/legal/secrets", "#/credits/1", "#/history/r1/more", "#/history/%E0%A4%A", "#//history"])(
    "goes to the bikes for %j",
    (hash) => {
      expect(parseRoute(hash)).toEqual({ screen: "home" });
    },
  );
});

describe("routeKey", () => {
  it("tells a list from its details, so the focus moves between them", () => {
    const keys = [HOME_HREF, historyHref(), historyHref("r1"), historyHref("r2"), CREDITS_HREF, legalHref(), legalHref("terms")].map((h) => routeKey(parseRoute(h)));
    expect(new Set(keys).size).toBe(7);
  });
  it("is the same for the same screen", () => {
    expect(routeKey(parseRoute("#/"))).toBe(routeKey(parseRoute("#/nowhere")));
  });
});
