import type { Attention } from "./types";

// 관리자 화면의 주소. 주소의 # 뒤만 바꾸므로 뒤로 가기가 그대로 되고 서버는 모르는 값이다.
//   #bikes, #bikes/<자전거>   #faults   #rentals, #rentals/<이용 건>   #payments   #alerts   #fees   #audit
// 모르는 주소는 자전거 화면으로 간다. 학번·교번 같은 개인정보는 주소에 넣지 않는다.
export type Route =
  | { tab: "bikes"; bikeId: string | null }
  | { tab: "rentals"; rentalId: string | null }
  | { tab: "faults" | "payments" | "alerts" | "fees" | "audit" };

export type Tab = Route["tab"];

export const TABS: readonly { tab: Tab; label: string }[] = [
  { tab: "bikes", label: "자전거" },
  { tab: "faults", label: "고장 신고" },
  { tab: "rentals", label: "이용 이력" },
  { tab: "payments", label: "결제" },
  { tab: "alerts", label: "이상 상황" },
  { tab: "fees", label: "요금 규칙" },
  { tab: "audit", label: "감사 기록" },
];

export const tabHref = (tab: Tab) => `#${tab}`;
export const bikeHref = (bikeId: string) => `#bikes/${encodeURIComponent(bikeId)}`;
export const rentalHref = (rentalId: string) => `#rentals/${encodeURIComponent(rentalId)}`;

// hash: location.hash. 예: "#rentals/3f2a…"
export function parseRoute(hash: string): Route {
  const [tab, detail = ""] = hash.replace(/^#?\/?/, "").split("/");
  switch (tab) {
    case "rentals":
      return { tab, rentalId: decoded(detail) };
    case "faults":
    case "payments":
    case "alerts":
    case "fees":
    case "audit":
      return { tab };
    case "bikes":
      return { tab, bikeId: decoded(detail) };
    default:
      return { tab: "bikes", bikeId: null };
  }
}

// 없거나 망가진 값(예: "%E0")은 null: 목록을 연다.
function decoded(part: string): string | null {
  try {
    return decodeURIComponent(part) || null;
  } catch {
    return null;
  }
}

// 화면이 바뀌었는지 견주는 값. 목록과 자세히 보기는 서로 다른 화면이다.
export function routeKey(route: Route): string {
  if (route.tab === "bikes") return `bikes/${route.bikeId ?? ""}`;
  if (route.tab === "rentals") return `rentals/${route.rentalId ?? ""}`;
  return route.tab;
}

// 메뉴 옆의 처리할 일 표시. text 는 눈에 보이는 글자, label 은 읽어 주는 말.
export type Badge = { text: string; label: string };

const count = (n: number): Badge | null => (n > 0 ? { text: n > 99 ? "99+" : String(n), label: `처리할 것 ${n}건` } : null);

export function tabBadge(tab: Tab, a: Attention | null): Badge | null {
  if (!a) return null;
  switch (tab) {
    case "faults":
      return count(a.openFaults);
    case "payments":
      return count(a.unpaidRentals + a.uncheckedMismatches);
    case "alerts":
      return count(a.openAlerts);
    case "fees":
      return a.feeRuleProblem ? { text: "!", label: "파일에 오류가 있음" } : null;
    default:
      return null;
  }
}
