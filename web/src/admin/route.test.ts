import { describe, expect, it } from "vitest";
import { TABS, bikeHref, parseRoute, rentalHref, routeKey, tabBadge, tabHref, type Tab } from "./route";
import type { Attention } from "./types";

describe("parseRoute", () => {
  it("opens the bike list when there is no address or an unknown one", () => {
    for (const hash of ["", "#", "#/", "#nowhere", "#bikes"]) expect(parseRoute(hash)).toEqual({ tab: "bikes", bikeId: null });
  });
  it("opens every tab of the menu from its own link", () => {
    expect(TABS.map(({ tab }) => parseRoute(tabHref(tab)).tab)).toEqual(TABS.map(({ tab }) => tab));
    expect(TABS.map(({ label }) => label)).toEqual(["자전거", "고장 신고", "이용 이력", "결제", "이상 상황", "요금 규칙", "감사 기록"]);
  });
  it("finds the rental or the bike that a link names", () => {
    expect(parseRoute(rentalHref("3f2a-01"))).toEqual({ tab: "rentals", rentalId: "3f2a-01" });
    expect(parseRoute(bikeHref("B/1"))).toEqual({ tab: "bikes", bikeId: "B/1" });
  });
  it("shows the list for a rental id that cannot be read", () => {
    expect(parseRoute("#rentals/%E0")).toEqual({ tab: "rentals", rentalId: null });
  });
});

describe("routeKey", () => {
  it("tells a list and one record apart", () => {
    const keys = ["#bikes", "#bikes/B001", "#rentals", "#rentals/r1", "#rentals/r2", "#faults"].map((h) => routeKey(parseRoute(h)));
    expect(keys).toEqual(["bikes/", "bikes/B001", "rentals/", "rentals/r1", "rentals/r2", "faults"]);
  });
});

describe("tabBadge", () => {
  const attention = (over: Partial<Attention>): Attention => ({
    openFaults: 0,
    openAlerts: 0,
    uncheckedMismatches: 0,
    unpaidRentals: 0,
    feeRuleProblem: false,
    ...over,
  });
  it("counts what is waiting on each tab, unpaid and unchecked payments together", () => {
    const a = attention({ openFaults: 3, openAlerts: 1, uncheckedMismatches: 2, unpaidRentals: 5, feeRuleProblem: true });
    expect(tabBadge("faults", a)).toEqual({ text: "3", label: "처리할 것 3건" });
    expect(tabBadge("payments", a)?.text).toBe("7");
    expect(tabBadge("alerts", a)?.text).toBe("1");
    expect(tabBadge("fees", a)).toEqual({ text: "!", label: "파일에 오류가 있음" });
    for (const tab of ["bikes", "rentals", "audit"] satisfies Tab[]) expect(tabBadge(tab, a)).toBeNull();
  });
  it("shows nothing when nothing is waiting or the counts are not known yet", () => {
    for (const { tab } of TABS) {
      expect(tabBadge(tab, attention({}))).toBeNull();
      expect(tabBadge(tab, null)).toBeNull();
    }
  });
  it("keeps the badge short but reads out the full number", () => {
    expect(tabBadge("faults", attention({ openFaults: 99 }))?.text).toBe("99");
    expect(tabBadge("faults", attention({ openFaults: 120 }))).toEqual({ text: "99+", label: "처리할 것 120건" });
  });
});
