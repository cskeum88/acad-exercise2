import { reasonError, won } from "./admin";
import type { Fault, FaultKind, FaultReport, Rental } from "./types";

// 고장 신고(F28)와 자전거 표의 고장 표시(F21)의 문구와 규칙. 무엇을 할 수 있는지(canResolve, canRefund)는 서버가 정한다.

const LABEL: Record<FaultKind, string> = {
  tire: "타이어",
  brake: "브레이크",
  chain: "체인·페달",
  lock: "자물쇠가 잠기지 않음",
  other: "그 밖",
};

export const faultLabel = (kind: FaultKind) => LABEL[kind];

const kindsText = (kinds: readonly FaultKind[]) => kinds.map(faultLabel).join(", ");

// 자전거 표의 고장 표시. 처리하지 않은 신고가 없으면 빈 문자열.
export const bikeFaultText = (kinds: readonly FaultKind[]) => (kinds.length > 0 ? `고장: ${kindsText(kinds)}` : "");

// 이용을 재개하려는 자전거에 처리하지 않은 신고가 남아 있을 때의 안내. 없으면 빈 문자열.
export const resumeHint = (kinds: readonly FaultKind[]) =>
  kinds.length > 0 ? `처리하지 않은 고장 신고가 있어요 (${kindsText(kinds)}). 고쳤는지 확인하고 재개하세요. 신고는 고장 신고 탭에 남아 있어요.` : "";

// 아직 처리할 수 없는 신고에 보일 까닭. 처리할 수 있거나 이미 처리했으면 빈 문자열.
export function waitText(f: Pick<Fault, "canResolve" | "report" | "rental">): string {
  if (f.canResolve || f.report.resolvedAt) return "";
  switch (f.rental.state) {
    case "in_use":
      return "이용이 끝나야 결제를 취소할지 정할 수 있어요.";
    case "returning":
      return "반납을 확인하는 중이에요. 끝나면 결제를 취소할지 정할 수 있어요.";
    default: // 결제 확인 중, 예약됨, 해제 요청 중
      return "아직 타기 전이에요. 예약이나 이용이 끝나야 결제를 취소할지 정할 수 있어요.";
  }
}

// 결제를 취소하면 이 이용 건에 무슨 일이 생기는지, 있는 것만 한 줄씩.
export function refundEffects(r: Rental): string[] {
  const extra = r.extraKrw ?? 0;
  return [
    r.cardKrw > 0 && `선결제 카드 결제 ${won(r.cardKrw)}을 취소해요.`,
    extra > 0 && r.extraPaidAt && `추가 요금 카드 결제 ${won(extra)}을 취소해요.`,
    r.creditUsedKrw > 0 && `적립금으로 낸 ${won(r.creditUsedKrw)}은 적립금으로 돌려줘요.`,
    extra > 0 && !r.extraPaidAt && `아직 내지 않은 추가 요금 ${won(extra)}은 받지 않아요.`,
  ].filter((line) => typeof line === "string");
}

// 처리는 할 수 있지만 결제를 취소할 수 없는 까닭.
export function refundBlockedText(r: Pick<Rental, "state" | "creditedKrw" | "extraApprovalPending">): string {
  if (r.extraApprovalPending) return "추가 요금의 카드 승인 결과를 기다리고 있어 지금은 취소할 수 없어요. 잠시 뒤 새로 고침 해 주세요.";
  if (r.state === "refunding") return "이미 결제를 취소하고 있어요.";
  if (r.state === "refunded") return "이미 결제를 취소했어요.";
  return r.creditedKrw ? `낸 ${won(r.creditedKrw)}을 이미 적립금으로 돌려줬어요.` : "취소할 결제가 없어요.";
}

// 처음에 골라 둘 것. 취소할 결제가 아예 없을 때만 "그대로 두기"를 골라 두고, 나머지는 비워 둔다(null): 돈이 걸린 결정이라 운영자가 직접 고른다.
// 카드 승인을 기다리는 중이면 곧 취소할 수 있게 되므로 역시 비워 둔다.
export const initialRefund = (f: Fault): false | null => (f.canRefund || f.rental.extraApprovalPending ? null : false);

// 보내기 전 확인. 보내도 되면 null.
export function resolveError(refund: boolean | null, note: string): string | null {
  return refund === null ? "결제를 취소할지 골라 주세요." : reasonError(note, "처리 내용");
}

// 처리한 뒤의 알림: 결제가 어떻게 됐는지, 자전거가 아직 이용 중지면 어디서 재개하는지.
export function resolvedNotice(f: Fault): string {
  const { report, rental, bikeSuspended } = f;
  const money = !report.refunded
    ? "결제는 그대로 뒀어요."
    : rental.state === "refunded"
      ? "결제를 모두 취소했어요."
      : "카드 결제를 취소하고 있어요. 확인될 때까지 1분마다 최대 10번 다시 시도해요.";
  const bike = bikeSuspended ? " 자전거는 아직 이용 중지예요. 고쳤으면 자전거 탭에서 이용을 재개하세요." : "";
  return `${report.bikeId} ${faultLabel(report.kind)} 신고를 처리했어요. ${money}${bike}`;
}

// 처리한 신고의 결정.
export const decisionText = (r: Pick<FaultReport, "refunded">) => (r.refunded ? "결제 취소" : "결제 그대로");
