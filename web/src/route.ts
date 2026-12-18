import type { LegalDocumentKind } from "./api/client";

// 화면 주소. 주소의 # 뒤만 바꾸므로 휴대폰의 뒤로 가기가 그대로 된다 (서버는 모르는 값이다).
//   #/ 자전거    #/history, #/history/<이용 건>    #/credits    #/legal, #/legal/<문서 종류>
// 모르는 주소는 자전거 화면으로 간다.
export type Route =
  | { screen: "home" }
  | { screen: "history"; rentalId: string | null }
  | { screen: "credits" }
  | { screen: "legal"; kind: LegalDocumentKind | null };

export type Screen = Route["screen"];

const HOME: Route = { screen: "home" };

const legalKinds: readonly string[] = ["terms", "privacy_consent", "privacy_policy", "business"] satisfies LegalDocumentKind[];
const isLegalKind = (s: string): s is LegalDocumentKind => legalKinds.includes(s);

export const HOME_HREF = "#/";
export const historyHref = (rentalId?: string) => (rentalId ? `#/history/${encodeURIComponent(rentalId)}` : "#/history");
export const CREDITS_HREF = "#/credits";
export const legalHref = (kind?: LegalDocumentKind) => (kind ? `#/legal/${kind}` : "#/legal");

export const MENU: readonly { screen: Screen; label: string; href: string }[] = [
  { screen: "home", label: "자전거", href: HOME_HREF },
  { screen: "history", label: "이용 내역", href: historyHref() },
  { screen: "credits", label: "적립금", href: CREDITS_HREF },
  { screen: "legal", label: "약관", href: legalHref() },
];

// hash: location.hash. 예: "#/history/r1"
export function parseRoute(hash: string): Route {
  const [screen, detail = "", ...more] = hash.replace(/^#?\/?/, "").split("/");
  if (more.length > 0) return HOME;
  switch (screen) {
    case "history": {
      const rentalId = decoded(detail);
      return rentalId === null ? HOME : { screen, rentalId: rentalId || null };
    }
    case "credits":
      return detail ? HOME : { screen };
    case "legal":
      if (!detail) return { screen, kind: null };
      return isLegalKind(detail) ? { screen, kind: detail } : HOME;
    default:
      return HOME;
  }
}

// 망가진 % 표기(예: "%E0")는 null.
function decoded(part: string): string | null {
  try {
    return decodeURIComponent(part);
  } catch {
    return null;
  }
}

// 화면이 바뀌었는지 견주는 값. 같은 화면의 목록과 자세히 보기도 서로 다른 화면으로 친다.
export function routeKey(route: Route): string {
  if (route.screen === "history") return `history/${route.rentalId ?? ""}`;
  if (route.screen === "legal") return `legal/${route.kind ?? ""}`;
  return route.screen;
}
