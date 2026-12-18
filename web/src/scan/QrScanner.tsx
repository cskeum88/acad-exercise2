import { useEffect, useEffectEvent, useId, useRef, useState } from "react";
import { bikeIdFromQr, cameraErrorText } from "./qr";
import "./scan.css";

type Props = { onRead: (bikeId: string) => void; onClose: () => void };

const SCAN_EVERY_MS = 150;
const SCAN_WIDTH = 640;

// 휴대폰 뒤 카메라로 자전거 QR을 읽는다. 자전거 번호를 읽으면 카메라를 끄고 onRead 를 한 번만 부른다.
// 영상은 이 화면 안에서만 풀고 서버로 보내지 않는다. 카드 안에 나오고, 열리면 초점을 옮긴다. Esc 는 닫기.
export function QrScanner({ onRead, onClose }: Props) {
  const box = useRef<HTMLDivElement>(null);
  const video = useRef<HTMLVideoElement>(null);
  const id = useId();
  const [error, setError] = useState<string | null>(null);
  const [status, setStatus] = useState("카메라를 켜는 중이에요…");
  const read = useEffectEvent(onRead);

  useEffect(() => box.current?.focus(), []);

  useEffect(() => {
    let stopped = false;
    let stream: MediaStream | undefined;
    let timer: ReturnType<typeof setTimeout> | undefined;

    function stop() {
      stopped = true;
      clearTimeout(timer);
      stream?.getTracks().forEach((t) => t.stop());
    }

    async function start() {
      // https 가 아닌 주소에서는 mediaDevices 가 아예 없다 (타입에는 언제나 있는 것으로 나온다).
      const devices = navigator.mediaDevices as MediaDevices | undefined;
      if (!devices) return setError(cameraErrorText(""));
      stream = await devices.getUserMedia({ audio: false, video: { facingMode: "environment", width: { ideal: 1280 } } });
      // 허락을 묻는 사이에 닫았으면 방금 켜진 카메라를 바로 끈다.
      if (stopped) return stop();
      if (video.current) video.current.srcObject = stream;

      // 해독 코드는 처음 찍을 때만 받는다 (첫 화면을 가볍게).
      const { default: jsQR } = await import("jsqr");
      const canvas = document.createElement("canvas");
      const ctx = canvas.getContext("2d", { willReadFrequently: true });

      const scan = () => {
        if (stopped) return;
        const v = video.current;
        if (v && ctx && v.readyState >= v.HAVE_CURRENT_DATA) {
          const scale = Math.min(1, SCAN_WIDTH / v.videoWidth);
          canvas.width = Math.round(v.videoWidth * scale);
          canvas.height = Math.round(v.videoHeight * scale);
          ctx.drawImage(v, 0, 0, canvas.width, canvas.height);
          const image = ctx.getImageData(0, 0, canvas.width, canvas.height);
          const code = jsQR(image.data, image.width, image.height, { inversionAttempts: "dontInvert" });
          const bikeId = code && bikeIdFromQr(code.data);
          if (bikeId) {
            stop();
            return read(bikeId);
          }
          if (code?.data) setStatus("자전거 QR이 아니에요. 자전거에 붙은 QR을 비춰 주세요.");
        }
        timer = setTimeout(scan, SCAN_EVERY_MS);
      };
      setStatus("자전거 QR을 네모 안에 비춰 주세요.");
      scan();
    }

    start().catch((e: unknown) => {
      if (stopped) return;
      stop();
      setError(cameraErrorText(e instanceof Error ? e.name : "unknown"));
    });
    return stop;
  }, []);

  return (
    <div
      ref={box}
      className="scan"
      role="region"
      aria-labelledby={`${id}-t`}
      tabIndex={-1}
      onKeyDown={(e) => {
        if (e.key === "Escape") onClose();
      }}
    >
      <p id={`${id}-t`} className="scan-title">
        자전거 QR 찍기
      </p>
      {error ? (
        <p className="scan-error" role="alert">
          {error}
        </p>
      ) : (
        <>
          <div className="scan-view">
            <video ref={video} autoPlay playsInline muted aria-label="카메라 화면" />
            <span className="scan-frame" aria-hidden="true" />
          </div>
          <p className="body" role="status">
            {status}
          </p>
          <p className="hint">카메라 영상은 이 휴대폰에서만 읽고 어디에도 보내지 않아요.</p>
        </>
      )}
      <button type="button" className="secondary" onClick={onClose}>
        닫기
      </button>
    </div>
  );
}
