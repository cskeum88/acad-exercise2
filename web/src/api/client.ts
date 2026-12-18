import createClient from "openapi-fetch";
import type { components, paths } from "./schema";

export type Bike = components["schemas"]["Bike"];
export type Rental = components["schemas"]["Rental"];
export type RentalState = components["schemas"]["RentalState"];
export type Me = components["schemas"]["Me"];
export type ApiError = components["schemas"]["Error"];
export type FeeRule = components["schemas"]["FeeRule"];
export type FaultKind = components["schemas"]["FaultKind"];
export type FaultReport = components["schemas"]["FaultReport"];
export type CreditEntry = components["schemas"]["CreditEntry"];
export type LegalDocument = components["schemas"]["LegalDocument"];
export type LegalDocumentKind = components["schemas"]["LegalDocumentKind"];

// 로그인 세션은 HttpOnly 쿠키로 오간다. 같은 사이트 요청이라 fetch가 알아서 붙인다.
export function makeClient() {
  return createClient<paths>({ baseUrl: window.location.origin, credentials: "same-origin" });
}

export type Client = ReturnType<typeof makeClient>;

// 모의 연동에서만 있는 경로: 이용자가 손으로 자물쇠를 잠그는 것을 대신한다.
export async function mockLockBike(bikeId: string): Promise<boolean> {
  const res = await fetch(`/dev/vendor/bikes/${encodeURIComponent(bikeId)}/lock`, { method: "POST" });
  return res.ok;
}

// 모의 연동에서만 있는 경로: 자물쇠가 걸린 고장을 만든다. 다음 잠금 해제 요청 한 번은 받아도 자물쇠가 열리지 않는다.
export async function mockJamBike(bikeId: string): Promise<boolean> {
  const res = await fetch(`/dev/vendor/bikes/${encodeURIComponent(bikeId)}/jam`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ jammed: true }),
  });
  return res.ok;
}

// 모의 연동에서만 있는 경로: 자전거 제조사(vendor)나 카드 결제(pg)가 응답하지 않게 하거나 되돌린다.
export type OutageTarget = "vendor" | "pg";

export async function mockOutage(target: OutageTarget, down: boolean): Promise<boolean> {
  const res = await fetch(`/dev/${target}/outage`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ down }),
  });
  return res.ok;
}
