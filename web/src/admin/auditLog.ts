import { rentalHref } from "./route";
import type { AuditCategory, AuditEntry } from "./types";

// 감사 기록(F26)의 문구와 찾기 조건. 기록은 서버가 추가만 하고, 화면은 보이기만 한다.

// 고르는 순서. 운영자가 가장 자주 묻는 "누가 무엇을 바꿨나"가 처음이다. 전체에는 목록을 본 기록이 많이 섞인다.
export const CATEGORIES: readonly { id: AuditCategory; label: string }[] = [
  { id: "changes", label: "관리자가 바꾼 것" },
  { id: "personal", label: "개인정보를 본 기록" },
  { id: "rejected", label: "거부된 요청" },
  { id: "access", label: "로그인과 서버 시작" },
  { id: "all", label: "전체" },
];

// internal/shared/audit/audit.go 의 Action. 모르는 것은 적힌 그대로 보인다.
const ACTION: Record<string, string> = {
  "hook.signature_rejected": "외부 통보의 서명이 틀림",
  "login.rejected": "이용자 로그인 거부",
  "session.rejected": "로그인하지 않은 요청",
  "server.started": "서버 시작",
  "admin.viewed": "관리자 조회",
  "admin.person_viewed": "이용자 확인",
  "admin.ip_rejected": "허용되지 않은 곳에서 접속",
  "admin.request_rejected": "다른 사이트에서 온 요청",
  "admin.login_ok": "관리자 로그인",
  "admin.login_rejected": "관리자 로그인 실패",
  "admin.otp_setup_issued": "인증 앱 등록 안내",
  "admin.otp_enrolled": "인증 앱 등록",
  "admin.logout": "관리자 로그아웃",
  "admin.bike_suspended": "자전거 이용 중지",
  "admin.bike_resumed": "자전거 이용 재개",
  "admin.ride_ended": "이용 종료",
  "admin.fault_resolved": "고장 신고 처리",
  "admin.refund_retried": "결제 취소 다시 시도",
  "admin.mismatch_checked": "결제 불일치 확인",
  "admin.account_added": "관리자 추가",
  "admin.account_disabled": "관리자 막음",
  "admin.account_enabled": "관리자 다시 쓰게 함",
  "admin.password_reset": "관리자 비밀번호 바꿈",
  "admin.otp_reset": "관리자 인증 앱 등록 지움",
};

export const actionLabel = (action: string) => ACTION[action] ?? action;

// 사람이 아닌 행위자는 뜻을 함께 보인다. 괄호 안이 찾기의 "누가"에 넣는 값이다.
const ACTOR: Record<string, string> = {
  anonymous: "로그인 안 함",
  system: "서버",
  vendor: "자전거 제조사",
  pg: "PG",
  "server-cli": "서버 명령줄",
};

export const actorLabel = (actor: string) => (ACTOR[actor] ? `${ACTOR[actor]} (${actor})` : actor);

// 대상. 이용 건이면 자세히 보기로 이어 준다.
export function auditTarget(target: AuditEntry["target"]): { text: string; href?: string } {
  const rental = /^rental:(.+)$/.exec(target);
  return rental ? { text: target, href: rentalHref(rental[1]) } : { text: target };
}

export type AuditForm = { category: AuditCategory; actor: string; from: string; to: string }; // from, to: "2026-12-17" 또는 ""
export const EMPTY_AUDIT: AuditForm = { category: "changes", actor: "", from: "", to: "" };

export type AuditQuery = { category: AuditCategory; actor?: string; from?: string; to?: string; before?: number };

// 날짜는 한국 날짜다. 끝 날짜는 그날을 포함하므로, 서버에는 다음 날 0시 전까지로 보낸다.
const DAY = 24 * 3_600_000;
const koreanMidnight = (date: string, daysLater = 0) => new Date(Date.parse(`${date}T00:00:00+09:00`) + daysLater * DAY).toISOString();

export function auditQuery(form: AuditForm, before?: number): AuditQuery {
  const actor = form.actor.trim();
  return {
    category: form.category,
    ...(actor && { actor }),
    ...(form.from && { from: koreanMidnight(form.from) }),
    ...(form.to && { to: koreanMidnight(form.to, 1) }),
    ...(before !== undefined && { before }),
  };
}

export const auditFormError = (form: AuditForm) => (form.from && form.to && form.from > form.to ? "끝 날짜가 시작 날짜보다 빨라요. 날짜를 다시 골라 주세요." : null);
