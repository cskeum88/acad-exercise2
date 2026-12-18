import { describe, expect, it } from "vitest";
import type { LegalDocument } from "../api/client";
import { allTicked, consentBody, docsToAgree, tick, tickAll, type Ticks } from "./legal";

const doc = (kind: LegalDocument["kind"], consentRequired: boolean): LegalDocument => ({
  kind,
  version: `${kind}-1`,
  title: kind,
  body: ["문단"],
  consentRequired,
  draft: true,
});
const terms = doc("terms", true);
const consent = doc("privacy_consent", true);
const policy = doc("privacy_policy", false);
const none: Ticks = new Set();

describe("docsToAgree", () => {
  it("asks only for what this person has not agreed to, in the published order", () => {
    expect(docsToAgree([terms, policy, consent], ["privacy_consent", "terms"])).toEqual([terms, consent]);
    expect(docsToAgree([terms, policy, consent], ["privacy_consent"])).toEqual([consent]);
  });
  it("never asks for a document that needs no consent", () => {
    expect(docsToAgree([terms, policy], ["privacy_policy"])).toEqual([]);
  });
});

describe("ticks", () => {
  const asked = [terms, consent];
  it("is ready only when every document is ticked", () => {
    const one = tick(none, "terms", true);
    expect(allTicked(asked, one)).toBe(false);
    expect(allTicked(asked, tick(one, "privacy_consent", true))).toBe(true);
    expect(allTicked([], none)).toBe(false);
  });
  it("can be taken back, without changing the ticks before it", () => {
    const all = tickAll(asked, true);
    expect(allTicked(asked, all)).toBe(true);
    expect(allTicked(asked, tick(all, "terms", false))).toBe(false);
    expect(allTicked(asked, all)).toBe(true);
    expect(tickAll(asked, false).size).toBe(0);
  });
});

describe("consentBody", () => {
  it("sends the version that was on the screen", () => {
    expect(consentBody([terms, consent])).toEqual({
      documents: [
        { kind: "terms", version: "terms-1" },
        { kind: "privacy_consent", version: "privacy_consent-1" },
      ],
    });
  });
});
