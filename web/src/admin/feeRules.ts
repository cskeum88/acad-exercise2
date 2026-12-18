import { minutesText, won } from "./admin";
import type { FeeRuleVersion } from "./types";

// 요금 규칙(F25)의 문구. 규칙은 서버의 파일에서만 바꾼다. 화면은 지금 규칙과 파일의 오류를 보이기만 한다.

// 규칙을 말로 푼 문장들.
export function ruleLines(r: FeeRuleVersion): string[] {
  const grows = r.unitKrw > 0 && r.maxKrw > r.baseKrw;
  return [
    grows ? `${minutesText(r.baseMinutes)}까지 ${won(r.baseKrw)}이에요.` : `타는 시간과 상관없이 ${won(r.baseKrw)}이에요.`,
    ...(grows ? [`${minutesText(r.baseMinutes)}이 넘으면 ${minutesText(r.unitMinutes)}마다 ${won(r.unitKrw)}이 붙고, 최대 ${won(r.maxKrw)}까지만 받아요.`] : []),
    `결제한 뒤 ${minutesText(r.holdMinutes)} 동안 예약을 유지해요.`,
  ];
}

// 지난 규칙 표의 "추가 요금" 칸.
export const unitText = (r: Pick<FeeRuleVersion, "unitMinutes" | "unitKrw">) => (r.unitKrw > 0 ? `${minutesText(r.unitMinutes)}마다 ${won(r.unitKrw)}` : "없음");

export const FILE_HINT = "요금 규칙은 서버의 요금 규칙 파일을 고쳐서 바꿔요. 저장하면 몇 초 안에 반영되고, 이미 예약한 이용 건은 예약할 때의 규칙을 그대로 써요.";

export const problemText = (version: number) => `요금 규칙 파일에 오류가 있어 반영하지 않았어요. 지금은 ${version}번 규칙을 계속 쓰고 있어요. 파일을 고쳐 주세요.`;
