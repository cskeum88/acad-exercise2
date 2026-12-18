import type { FaultKind, FaultReport, Rental } from "../api/client";
import { koreanDateTime } from "../fare";
import { errorText } from "../rental";
import type { Notice } from "../reservation";

// 고장 신고(F15)의 문구와 규칙 (api/openapi.yaml reportFault). 받을지는 서버가 정한다.
// 신고해도 이용 건의 상태와 요금은 바뀌지 않는다. 브레이크와 타이어는 신고하는 순간 그 자전거가 이용 중지돼 새 예약을 받지 않는다.

export const FAULTS: readonly { kind: FaultKind; label: string }[] = [
  { kind: "tire", label: "타이어" },
  { kind: "brake", label: "브레이크" },
  { kind: "chain", label: "체인·페달" },
  { kind: "lock", label: "자물쇠가 잠기지 않음" },
  { kind: "other", label: "그 밖" },
];

export const faultLabel = (kind: FaultKind) => FAULTS.find((f) => f.kind === kind)?.label ?? kind;

export const NOTE_MAX = 200;
// 서버처럼 글자 수로 센다 (그림 문자 하나도 한 글자). 앞뒤 빈칸은 서버가 떼고 저장한다.
export const noteLength = (note: string) => [...note.trim()].length;

const REPORT_WINDOW_MS = 24 * 3_600_000;

// 신고 버튼을 보일지: 예약된 적이 있고(reservedUntil), 끝난 지 24시간이 지나지 않은 건.
// 결제 취소를 시작한 시각은 화면이 모르므로 확인된 시각으로 본다. 애매하면 보이고 서버의 답을 따른다.
export function canReportFault(r: Rental, nowMs: number): boolean {
  if (!r.reservedUntil || reportedKinds(r).size === FAULTS.length) return false;
  const ended = r.lockedAt ?? r.endedAt ?? r.refundedAt;
  return !ended || nowMs <= Date.parse(ended) + REPORT_WINDOW_MS;
}

export const reportedKinds = (r: Pick<Rental, "faultReports">): ReadonlySet<FaultKind> => new Set(r.faultReports?.map((f) => f.kind));

// 보내기 전에 화면이 알려 줄 것. 보내도 되면 null.
export function faultProblem(kind: FaultKind | null, note: string): string | null {
  if (!kind) return "고장 종류를 골라 주세요.";
  if (noteLength(note) > NOTE_MAX) return `설명은 ${NOTE_MAX}자까지 적을 수 있어요.`;
  if (kind === "other" && noteLength(note) === 0) return "어디가 고장 났는지 설명을 적어 주세요.";
  return null;
}

// 타면 위험한 고장: 신고하면 서버가 그 자전거를 바로 이용 중지한다. 나머지는 운영자가 보고 정한다.
const stopsBike = (kind: FaultKind | null) => kind === "brake" || kind === "tire";

const CANCEL_INSTEAD = "고장 난 자전거라면 잠금을 풀지 말고 예약을 취소해 주세요. 낸 돈은 적립금으로 돌려드려요.";
const LOCK_AGAIN = "잠금이 풀려도 타지 말고 자물쇠를 다시 잠가 주세요.";

type ByState = Partial<Record<Rental["state"], string>>;

// 그런 고장일 때 지금 할 일: 신고하기 전의 안내와, 신고한 뒤의 알림.
const beforeStop: ByState = {
  reserved: CANCEL_INSTEAD,
  unlocking: LOCK_AGAIN,
  in_use: "브레이크나 타이어가 고장 났으면 타지 말고 안전한 곳에 세워 주세요. 거치대까지 끌고 가 자물쇠를 잠그면 반납돼요.",
};
const afterStop: ByState = {
  reserved: "잠금을 풀지 말고 예약을 취소한 뒤 다른 자전거를 예약해 주세요.",
  unlocking: LOCK_AGAIN,
  in_use: "타지 말고 거치대까지 끌고 가 자물쇠를 잠가 주세요.",
};

// 고른 종류와 지금 상태에 맞는 안내. 없으면 null.
export function faultAdvice(state: Rental["state"], kind: FaultKind | null): string | null {
  if (stopsBike(kind)) {
    const stops = "신고하면 이 자전거는 바로 이용이 중지돼 다른 사람이 예약할 수 없어요.";
    const now = beforeStop[state];
    return now ? `${now} ${stops}` : stops;
  }
  if (state === "reserved") return CANCEL_INSTEAD;
  if (state === "in_use" && kind === "lock") {
    return "신고하면 운영자가 확인하고 이용을 끝내 드려요. 요금은 신고한 시각까지만 계산해요. 신고만으로 이용이 바로 끝나지는 않아요.";
  }
  return null;
}

// 타는 동안 자물쇠 고장을 신고해 둔 사람에게 계속 보이는 안내. 운영자가 끝내기 전까지 화면의 이용 시간과 지금 요금은 계속 오른다.
export function lockReportedText(r: Pick<Rental, "state" | "faultReports">): string | null {
  if (r.state !== "in_use" || !reportedKinds(r).has("lock")) return null;
  return "운영자가 이용을 끝내면 요금은 자물쇠 고장을 신고한 시각까지만 계산해요.";
}

// 신고 결과의 알림. 자전거가 이용 중지됐으면 그 사실과 지금 할 일을 알린다 (state: 신고한 이용 건의 상태).
// 이미 신고한 종류(200)면 서버가 처음 신고를 돌려준다.
export function reportedNotice(f: FaultReport, isNew: boolean, state: Rental["state"]): Notice {
  if (isNew) {
    const done = `고장을 신고했어요 (${faultLabel(f.kind)}).`;
    const wait = "운영자가 확인할게요.";
    if (!stopsBike(f.kind)) return { kind: "ok", text: `${done} ${wait}` };
    const stopped = `${done} 이 자전거는 이용이 중지돼 다른 사람이 예약할 수 없어요.`;
    const todo = afterStop[state];
    return todo ? { kind: "ok", text: `${stopped} ${todo}`, during: state } : { kind: "ok", text: `${stopped} ${wait}` };
  }
  return { kind: "ok", text: `이미 신고한 고장이에요 (${faultLabel(f.kind)}). 처음 신고한 시각은 ${koreanDateTime(f.reportedAt)}이에요.` };
}

// 운영자가 확인하고 처리한 신고(resolvedAt)에 붙는 줄.
export function resolvedText(resolvedAt: string): string {
  return `운영자가 ${koreanDateTime(resolvedAt)}에 확인했어요`;
}

// 운영자가 아직 처리하지 않은 신고가 있는가. 있으면 끝난 건의 결제도 나중에 취소될 수 있다 (refundReason fault_accepted).
export function awaitsOperator(r: Pick<Rental, "faultReports">): boolean {
  return r.faultReports?.some((f) => !f.resolvedAt) ?? false;
}

// 신고한 것을 이용 건에 더한다. 같은 종류는 한 번만 있다.
export function withReport(r: Rental, f: FaultReport): Rental {
  return { ...r, faultReports: [...(r.faultReports ?? []).filter((x) => x.kind !== f.kind), f] };
}

const faultErrors: Record<string, string> = {
  INVALID_STATE: "결제하지 않아 예약된 적이 없는 건은 신고할 수 없어요.",
  FAULT_REPORT_CLOSED: "끝난 지 24시간이 지나 신고할 수 없어요.",
  BAD_REQUEST: "신고 내용을 다시 확인해 주세요.",
};

export function faultErrorText(code: string | undefined, fallback: string): string {
  return (code && faultErrors[code]) || errorText(code, fallback);
}
