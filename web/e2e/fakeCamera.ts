import { writeFileSync } from "node:fs";
import { chromium, type Browser, type Page } from "@playwright/test";
import { create } from "qrcode";

// 가짜 카메라: Chrome 이 카메라 대신 틀어 주는 영상 파일(y4m)을 만든다. 영상에는 QR이 담겨 있다.
// 화면 코드는 진짜 카메라와 똑같이 getUserMedia → 영상 → 해독을 거친다.
const WIDTH = 640;
const HEIGHT = 480;
const FPS = 2;
const CELL = 10; // QR 한 칸의 크기(점)
const QUIET_ZONE = 4; // QR 둘레의 빈 테두리(칸)
const [BLACK, GRAY, WHITE] = [16, 110, 235];

// QR을 한가운데 둔 한 장면. 흑백이라 색 정보(U·V)는 모두 128 이다 (I420).
function frame(text: string): Buffer {
  const { modules } = create(text, { errorCorrectionLevel: "M" });
  const yuv = Buffer.alloc((WIDTH * HEIGHT * 3) / 2, 128);
  const side = (modules.size + 2 * QUIET_ZONE) * CELL;
  const [left, top] = [(WIDTH - side) / 2, (HEIGHT - side) / 2];
  for (let y = 0; y < HEIGHT; y++) {
    for (let x = 0; x < WIDTH; x++) {
      const inside = x >= left && x < left + side && y >= top && y < top + side;
      const col = Math.floor((x - left) / CELL) - QUIET_ZONE;
      const row = Math.floor((y - top) / CELL) - QUIET_ZONE;
      const dark = col >= 0 && row >= 0 && col < modules.size && row < modules.size && modules.get(row, col);
      yuv[y * WIDTH + x] = !inside ? GRAY : dark ? BLACK : WHITE;
    }
  }
  return yuv;
}

// 장면을 차례로 정한 시간(초)만큼 보여 주는 영상. 카메라를 켤 때마다 처음부터 나오고, 끝나면 되풀이된다.
export type Shot = { text: string; seconds: number };

export function writeVideo(file: string, shots: Shot[]) {
  const parts: Buffer[] = [Buffer.from(`YUV4MPEG2 W${WIDTH} H${HEIGHT} F${FPS}:1 Ip A1:1 C420\n`)];
  for (const { text, seconds } of shots) {
    const yuv = frame(text);
    for (let i = 0; i < seconds * FPS; i++) parts.push(Buffer.from("FRAME\n"), yuv);
  }
  writeFileSync(file, Buffer.concat(parts));
}

// 이 영상을 카메라로 쓰는 Chrome 을 띄운다. 카메라 허락은 묻지 않고 바로 허락한다.
export function launchWithCamera(videoFile: string): Promise<Browser> {
  return chromium.launch({
    args: [
      "--use-fake-device-for-media-stream",
      "--use-fake-ui-for-media-stream",
      `--use-file-for-fake-video-capture=${videoFile}`,
    ],
  });
}

// 카메라 허락을 거절하는 Chrome.
export function launchWithCameraDenied(): Promise<Browser> {
  return chromium.launch({ args: ["--use-fake-device-for-media-stream", "--use-fake-ui-for-media-stream=deny"] });
}

// 화면이 켠 카메라를 모두 기억해 둔다 (껐는지 보려고). 화면을 열기 전에 부른다.
// holdFirst: 첫 번째 카메라 허락의 답을 allowCamera() 를 부를 때까지 붙잡아 둔다.
type CameraWindow = Window & { cameraTracks: MediaStreamTrack[]; allowCamera?: () => void };

export async function watchCamera(page: Page, { holdFirst = false } = {}) {
  await page.addInitScript((hold) => {
    const w = window as unknown as CameraWindow;
    w.cameraTracks = [];
    const open = navigator.mediaDevices.getUserMedia.bind(navigator.mediaDevices);
    let held = hold ? new Promise<void>((allow) => (w.allowCamera = allow)) : undefined;
    navigator.mediaDevices.getUserMedia = async (constraints) => {
      const wait = held;
      held = undefined;
      const stream = await open(constraints);
      w.cameraTracks.push(...stream.getTracks());
      await wait;
      return stream;
    };
  }, holdFirst);
}

export const allowCamera = (page: Page) => page.evaluate(() => (window as unknown as CameraWindow).allowCamera!());

// 지금까지 켠 카메라들의 상태. 켜져 있으면 "live", 껐으면 "ended".
export const cameraStates = (page: Page) =>
  page.evaluate(() => (window as unknown as CameraWindow).cameraTracks.map((t) => t.readyState));
