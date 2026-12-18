// 관리자 화면이 함께 쓰는 순수 규칙: 자전거 상태 이름과 색, 개수, 캠퍼스 밖 표시, 오류 문구, 사유 확인, 금액과 시각 표기, 쓰지 않은 시간.
// 탭마다의 문구와 규칙은 rentals.ts, faults.ts, payments.ts, alerts.ts, feeRules.ts, auditLog.ts 에 있다.
// 화면(*.tsx)은 이 함수들만 불러 쓰고, 시험(*.test.ts)은 이 함수들을 바로 확인한다.
import type { AdminBike, BikeStatus } from "./api/client";

export const STATUSES: readonly BikeStatus[] = ["available", "reserved", "in_use", "suspended"];

const STATUS_LABEL: Record<BikeStatus, string> = {
  available: "이용 가능",
  reserved: "예약",
  in_use: "이용 중",
  suspended: "이용 중지",
};

// 지도 표시와 요약 칸의 색. 바탕(#F4F6F3)과 지도(#DCEBD9) 위에서 흰 아이콘이 읽히는 진한 색만 쓴다.
const STATUS_COLOR: Record<BikeStatus, string> = {
  available: "#17784A", // 강조색
  reserved: "#2F5F9E",
  in_use: "#17211C", // 글자색
  suspended: "#9A4A08", // 경고색
};

export const statusLabel = (s: BikeStatus) => STATUS_LABEL[s];
export const statusColor = (s: BikeStatus) => STATUS_COLOR[s];

// 이용 중지했지만 예약·이용 중인 건이 남아 있는 자전거. 그 건은 끝까지 가고 새 예약만 막힌다.
export const suspendedWhileBusy = (b: Pick<AdminBike, "status" | "suspended">) => b.suspended && (b.status === "reserved" || b.status === "in_use");

// 상태별 대수. 한 자전거는 status 하나에만 들어가므로 합은 전체 대수와 같다.
export function countByStatus(bikes: readonly Pick<AdminBike, "status">[]): Record<BikeStatus, number> {
  const counts: Record<BikeStatus, number> = { available: 0, reserved: 0, in_use: 0, suspended: 0 };
  for (const b of bikes) counts[b.status] += 1;
  return counts;
}

// 캠퍼스 밖에 있는 자전거 (F21). 반납도 예약도 막지 않고 보여 주기만 한다.
export const OUTSIDE_TEXT = "캠퍼스 밖";

// 요약의 "캠퍼스 밖 N대". 상태별 개수에 섞지 않고 따로 센다. 없으면 빈 문자열.
export function outsideText(bikes: readonly Pick<AdminBike, "outsideCampus">[]): string {
  const n = bikes.filter((b) => b.outsideCampus).length;
  return n > 0 ? `${OUTSIDE_TEXT} ${n}대` : "";
}

// 지도 표시를 읽어 줄 이름. 예: "이용 중, 이용 중지됨, 캠퍼스 밖, 고장 신고 있음"
export function markerLabel(b: Pick<AdminBike, "status" | "suspended" | "outsideCampus" | "openFaults">): string {
  return [statusLabel(b.status), suspendedWhileBusy(b) && "이용 중지됨", b.outsideCampus && OUTSIDE_TEXT, b.openFaults.length > 0 && "고장 신고 있음"]
    .filter(Boolean)
    .join(", ");
}

export const IDLE_LOGOUT_TEXT = "30분 동안 쓰지 않아 로그아웃됐어요. 다시 로그인해 주세요.";

// 서버 오류 code → 화면 문구 (api/admin.yaml Error.code).
export function errorText(code: string, fallback?: string): string {
  switch (code) {
    case "LOGIN_FAILED":
      // 어느 값이 틀렸는지는 알려 주지 않는다.
      return "관리자 ID, 비밀번호, 인증 앱 번호 중 맞지 않는 것이 있어요. 다시 확인해 주세요.";
    case "LOGIN_LOCKED":
      return "5번 연속 틀려서 15분 동안 로그인할 수 없어요. 15분 뒤에 다시 시도해 주세요.";
    case "FORBIDDEN":
      return "허용된 운영자 PC나 VPN에서만 관리자 화면을 쓸 수 있어요.";
    case "UNAUTHENTICATED":
      return IDLE_LOGOUT_TEXT;
    case "OTP_SETUP_FAILED":
      return "인증 앱 등록을 마치지 못했어요. 번호가 틀렸거나 등록 시간(10분)이 지났어요. 다시 로그인해서 새 QR로 등록해 주세요.";
    case "REASON_REQUIRED":
      return "사유를 1~200자로 적어 주세요.";
    case "BIKE_NOT_FOUND":
      return "그 자전거를 찾지 못했어요. 목록을 다시 받아 왔어요.";
    default:
      return fallback || "처리하지 못했어요. 잠시 뒤 다시 시도해 주세요.";
  }
}

export const REASON_MAX = 200;

// 글자 수는 화면에 보이는 글자(코드 포인트) 기준. 한글 한 글자도 1자.
export const charCount = (s: string) => Array.from(s).length;

// 낱말 뒤의 조사. 받침이 있으면 withEnd, 없으면 without. 한글로 끝나는 낱말에만 쓴다. 예: "내용" → 을, "사유" → 를
const particle = (word: string, withEnd: string, without: string) => ((word.charCodeAt(word.length - 1) - 0xac00) % 28 > 0 ? withEnd : without);

// 운영자가 적는 글 확인: 앞뒤 공백을 뺀 1~200자. 맞으면 null, 아니면 문구. what: 무엇을 적는지 (사유, 처리 내용, …).
export function reasonError(raw: string, what = "사유"): string | null {
  const n = charCount(raw.trim());
  if (n === 0) return `${what}${particle(what, "을", "를")} 적어 주세요.`;
  if (n > REASON_MAX) return `${what}${particle(what, "은", "는")} ${REASON_MAX}자까지 적을 수 있어요. 지금 ${n}자예요.`;
  return null;
}

// 인증 앱 번호 칸: 숫자만, 6자리까지. 붙여 넣은 "123 456" 도 받는다.
export const otpDigits = (raw: string) => raw.replace(/\D/g, "").slice(0, 6);
export const isOtp = (s: string) => /^\d{6}$/.test(s);

// 금액은 서버가 준 원 단위 정수를 그대로 보인다. 예: "1,600원"
export const won = (krw: number) => `${krw.toLocaleString("ko-KR")}원`;

// 47 → "47분", 60 → "1시간", 125 → "2시간 5분"
export function minutesText(minutes: number): string {
  const h = Math.floor(minutes / 60);
  const m = minutes % 60;
  return [h > 0 && `${h}시간`, (m > 0 || h === 0) && `${m}분`].filter(Boolean).join(" ");
}

// 시각은 캠퍼스(서울) 시각으로 보인다.
const TIME = new Intl.DateTimeFormat("ko-KR", { timeZone: "Asia/Seoul", hour: "2-digit", minute: "2-digit", second: "2-digit", hourCycle: "h23" });
const DATE_TIME = new Intl.DateTimeFormat("ko-KR", {
  timeZone: "Asia/Seoul",
  month: "numeric",
  day: "numeric",
  hour: "2-digit",
  minute: "2-digit",
  hourCycle: "h23",
});

// "14:05:09"
export function clockTime(iso: string): string {
  const d = new Date(iso);
  return Number.isNaN(d.getTime()) ? "" : TIME.format(d);
}

// "12. 10. 14:05" → "12월 10일 14:05"
export function dateTime(iso: string | undefined): string {
  if (!iso) return "";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return "";
  const parts = Object.fromEntries(DATE_TIME.formatToParts(d).map((p) => [p.type, p.value]));
  return `${parts.month}월 ${parts.day}일 ${parts.hour}:${parts.minute}`;
}

const YEAR = new Intl.DateTimeFormat("en-US", { timeZone: "Asia/Seoul", year: "numeric" });

// 지난 기록의 시각. 올해가 아니면 앞에 해를 붙인다: "2025년 12월 10일 14:05"
export function pastTime(iso: string | undefined, nowMs: number): string {
  const text = dateTime(iso);
  if (!iso || !text) return "";
  const year = YEAR.format(new Date(iso));
  return year === YEAR.format(nowMs) ? text : `${year}년 ${text}`;
}

// 감사 기록의 시각은 초까지, 숫자로만: "2026-12-10 14:04:03"
const EXACT = new Intl.DateTimeFormat("sv-SE", { timeZone: "Asia/Seoul", dateStyle: "short", timeStyle: "medium" });

export function exactTime(iso: string): string {
  const d = new Date(iso);
  return Number.isNaN(d.getTime()) ? "" : EXACT.format(d);
}

// 이용 중지 사유·관리자·시각 한 줄. 이용 중지가 아니면 빈 문자열.
// 서버가 스스로 중지한 자전거(잠금이 풀리지 않음, 브레이크·타이어 고장 신고)는 suspendedBy 가 "system" 이다: 관리자 ID 대신 "자동"으로 보인다.
// 서버가 만든 사유에 이미 자동이라고 적혀 있으면 되풀이하지 않는다.
export function suspensionText(b: Pick<AdminBike, "suspended" | "suspendedReason" | "suspendedBy" | "suspendedAt">): string {
  if (!b.suspended) return "";
  const by = b.suspendedBy !== "system" ? b.suspendedBy : b.suspendedReason?.includes("자동") ? "" : "자동";
  return [b.suspendedReason, by, dateTime(b.suspendedAt)].filter(Boolean).join(" · ");
}

// 자전거 탭은 5초마다 목록을, 메뉴는 30초마다 처리할 일의 개수를 다시 받는다. 이 요청도 서버의 30분 타이머를 늘리므로,
// 사람이 30분 동안 아무것도 누르지 않았으면 화면이 스스로 로그아웃한다.
// 나머지 탭은 볼 때마다 감사 기록에 남으므로 저절로 다시 받지 않는다.
export const REFRESH_MS = 5000;
export const ATTENTION_MS = 30_000;

export function idleExpired(lastActivityMs: number, nowMs: number, idleTimeoutSeconds: number): boolean {
  return nowMs - lastActivityMs >= idleTimeoutSeconds * 1000;
}
