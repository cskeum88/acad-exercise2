// 휴대폰으로 시험할 때 쓰는 개발용 자전거의 QR 모음을 web/qr-sheet/index.html 로 만든다 (make qr-sheet).
// QR에는 화면이 읽는 그대로 자전거 번호만 담는다 (src/scan/qr.ts).
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import QRCode from "qrcode";

// 번호와 이름은 서버가 넣는 개발용 자전거 목록(devBikes)에서 읽는다.
const go = readFileSync(new URL("../../internal/wiring/wiring.go", import.meta.url), "utf8");
const bikes = [...go.matchAll(/^\t\{"(B\d{3})", "([^"]+)", /gm)].map(([, id, name]) => ({ id, name }));
if (bikes.length === 0) throw new Error("internal/wiring/wiring.go 의 devBikes 에서 자전거를 찾지 못했습니다");

const cards = await Promise.all(
  bikes.map(async ({ id, name }) => {
    const svg = await QRCode.toString(id, { type: "svg", errorCorrectionLevel: "M", margin: 4 });
    return `<section>${svg}<h2>${id}</h2><p>${name}</p></section>`;
  }),
);

// 화면에서는 한 번에 하나만 보이게(카메라가 옆의 QR을 읽지 않게), 종이에는 한 쪽에 두 개씩.
const html = `<!DOCTYPE html>
<html lang="ko">
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>자전거 QR 모음 (개발용)</title>
<style>
  body { margin: 0; font-family: system-ui, "Apple SD Gothic Neo", "Noto Sans KR", sans-serif; text-align: center; color: #17211c; background: #fff; }
  section { min-height: 100vh; display: flex; flex-direction: column; align-items: center; justify-content: center; break-inside: avoid; }
  svg { width: min(70vmin, 12cm); }
  h2 { margin: 0; font-size: 40px; }
  p { margin: 4px 0 0; font-size: 20px; }
  @media print { section { min-height: 0; height: 48vh; } svg { width: 9cm; } }
</style>
${cards.join("\n")}
</html>
`;

const out = new URL("../qr-sheet/index.html", import.meta.url);
mkdirSync(new URL(".", out), { recursive: true });
writeFileSync(out, html);
console.log(`자전거 ${bikes.length}대의 QR: ${fileURLToPath(out)}`);
