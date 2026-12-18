import { mockOutage, type OutageTarget } from "./api/client";
import type { Notice } from "./reservation";

// 8-2 연동 장애의 화면 문구 (api/openapi.yaml BikeList.reservationsPaused).
// - 제조사나 PG가 응답하지 않으면 서버가 새 예약만 막는다. 이미 예약했거나 타는 중인 건은 그대로 이어진다.
// - 둘 중 어느 쪽이 끊겼는지는 화면이 알지 못한다. 어느 쪽이든 맞는 말만 쓴다.

// 새 예약을 받지 않는 동안 지도 화면에 보일 것. notice 는 지도 위의 알림, reason 은 예약 버튼 옆의 까닭.
export function reservePause(paused: boolean): { notice: string; reason: string } | null {
  if (!paused) return null;
  return {
    notice: "자전거 회사나 카드 결제와 연결이 되지 않아 새 예약을 잠시 받지 않아요. 연결되면 저절로 다시 예약할 수 있어요.",
    reason: "연결이 돌아올 때까지 예약할 수 없어요.",
  };
}

// 타는 동안 덧붙이는 한 문장. 요금은 확인이 늦어도 제조사가 기록한 잠근 시각으로 정해진다.
export function ridePauseHint(paused: boolean): string | null {
  return paused ? "지금 연결이 좋지 않아 반납 확인이 늦어질 수 있지만, 요금은 자물쇠를 잠근 시각으로 정해져요." : null;
}

// 모의 장애 시험 (모의 연동에서만). 지금 끊겨 있는지 알 길이 없어, 끊기와 되돌리기를 따로 두고 되돌리기는 둘 다 부른다.
export type OutageTest = "cutVendor" | "cutPg" | "restore";

const outageTests: Record<OutageTest, { targets: OutageTarget[]; down: boolean; done: string }> = {
  cutVendor: { targets: ["vendor"], down: true, done: "모의로 자전거 회사 연결을 끊었어요. 1분 안에 새 예약이 막혀요." },
  cutPg: { targets: ["pg"], down: true, done: "모의로 카드 결제 연결을 끊었어요. 1분 안에 새 예약이 막혀요." },
  restore: { targets: ["vendor", "pg"], down: false, done: "모의로 끊은 연결을 모두 되돌렸어요. 1분 안에 다시 예약할 수 있어요." },
};

const targetNames: Record<OutageTarget, string> = { vendor: "자전거 회사", pg: "카드 결제" };

// 부른 결과를 알림으로 돌려준다. 하나라도 안 되면 어느 쪽인지 알린다.
export async function runOutageTest(test: OutageTest): Promise<Notice> {
  const { targets, down, done } = outageTests[test];
  const ok = await Promise.all(targets.map((t) => mockOutage(t, down).catch(() => false)));
  const failed = targets.filter((_, i) => !ok[i]).map((t) => targetNames[t]);
  if (failed.length === 0) return { kind: "ok", text: done };
  return { kind: "error", text: `${failed.join("와 ")} 연결을 바꾸지 못했어요. 모의 연동에서만 쓸 수 있어요.` };
}
