import { create } from "qrcode";

// 인증 앱 등록용 QR 코드를 SVG 경로 하나로 만든다 (그림 파일이나 innerHTML 없이 React 가 그린다).
// 둘레에 4칸의 빈 테두리를 두어야 휴대폰 카메라가 잘 읽는다.
export const QUIET_ZONE = 4;

export type QrShape = { size: number; d: string };

export function qrShape(text: string): QrShape {
  const { modules } = create(text, { errorCorrectionLevel: "M" });
  const n = modules.size;
  let d = "";
  for (let row = 0; row < n; row++) {
    let col = 0;
    while (col < n) {
      if (!modules.get(row, col)) {
        col += 1;
        continue;
      }
      // 같은 줄에서 이어진 검은 칸은 사각형 하나로 묶는다.
      const start = col;
      while (col < n && modules.get(row, col)) col += 1;
      d += `M${start + QUIET_ZONE} ${row + QUIET_ZONE}h${col - start}v1h-${col - start}z`;
    }
  }
  return { size: n + QUIET_ZONE * 2, d };
}
