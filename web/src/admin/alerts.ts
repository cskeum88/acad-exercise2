import { bikeHref, rentalHref } from "./route";
import type { Alert } from "./types";

// 이상 상황(F27)의 문구. 상황은 서버가 찾아 적고, 끝나면 서버가 저절로 닫는다.

const KIND: Record<Alert["kind"], string> = {
  vendor_down: "자전거 제조사 연결 끊김",
  pg_down: "카드 결제(PG) 연결 끊김",
  long_ride: "오래 반납하지 않음",
  unlock_unknown: "잠금이 풀렸는지 모름",
  refund_failed: "카드 결제가 취소되지 않음",
  open_without_ride: "이용 건 없이 잠금이 열려 있음",
  low_battery: "배터리 부족",
};

export const alertLabel = (kind: Alert["kind"]) => KIND[kind];

// 이어서 볼 곳. 취소되지 않은 결제는 이용 건 화면에 다시 시도 버튼이 있다.
export function alertLinks(a: Pick<Alert, "kind" | "rentalId" | "bikeId" | "resolvedAt">): { text: string; href: string }[] {
  const retry = a.kind === "refund_failed" && !a.resolvedAt;
  return [
    ...(a.rentalId ? [{ text: retry ? "이용 건에서 취소 다시 시도" : "이용 건 보기", href: rentalHref(a.rentalId) }] : []),
    ...(a.bikeId ? [{ text: `자전거 ${a.bikeId}`, href: bikeHref(a.bikeId) }] : []),
  ];
}
