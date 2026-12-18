import { useEffect, useId, useRef, useState } from "react";
import type { Rental } from "./api/client";
import { MockCheckout } from "./Checkout";
import { extraRuleText, minutesText, nextFareText } from "./fare";
import { MockOutage } from "./MockOutage";
import { ridePauseHint, type OutageTest } from "./outage";
import { Receipt } from "./Receipt";
import { elapsed, nextAction, remaining, secondsLeft, unlockSlowText, waitText, won } from "./rental";
import { cancelQuestion, closedNotice, prepayParts } from "./reservation";
import { QrScanner } from "./scan/QrScanner";

type BodyProps = {
  r: Rental;
  now: number;
  active: boolean; // 자전거 화면이 보이는가. 다른 화면을 보는 동안 카메라를 켜 두지 않는다
  busy: boolean;
  approvalSent: boolean;
  extraSent: boolean;
  expired: boolean;
  paused: boolean; // 연동 장애로 새 예약을 받지 않음: 타는 동안 반납 확인이 늦어질 수 있다고 알린다
  onPay: (token: string) => void;
  onPayExtra: (token: string) => void;
  mockDevice: boolean; // 제조사가 모의 연동일 때만 "모의:" 버튼을 보인다
  onScan: () => void; // 찍기를 시작함: 앞서 잘못 찍은 QR의 오류를 지운다
  onUnlock: (bikeId: string) => void;
  onJam: () => void;
  onCancel: () => void;
  onLock: () => void;
  onTestOutage: (test: OutageTest) => void;
  onAgain: () => void;
};

// 이용 건의 상태마다 다른 패널: 결제 → QR 찍기 → 이용 중 → 영수증. 시간과 요금 문구는 이 건에 고정된 요금 규칙으로 쓴다.
export function RentalBody({
  r,
  now,
  active,
  busy,
  approvalSent,
  extraSent,
  expired,
  paused,
  onPay,
  onPayExtra,
  mockDevice,
  onScan,
  onUnlock,
  onJam,
  onCancel,
  onLock,
  onTestOutage,
  onAgain,
}: BodyProps) {
  // 이 상태를 보이기 시작한 때. 상태가 바뀌면 key 가 달라져 새로 잡힌다.
  const [since] = useState(now);
  // 예약 취소는 한 번 더 묻는다 (창을 띄우지 않고 카드 안에서). 돌아가면 "예약 취소" 버튼에 초점을 돌려준다.
  const [confirming, setConfirming] = useState(false);
  const cancelButton = useRef<HTMLButtonElement>(null);
  const wasConfirming = useRef(false);
  useEffect(() => {
    if (wasConfirming.current && !confirming) cancelButton.current?.focus();
    wasConfirming.current = confirming;
  }, [confirming]);
  // QR 찍기도 카드 안에서 열고, 닫으면 "QR 찍기" 버튼에 초점을 돌려준다.
  const [scanning, setScanning] = useState(false);
  const scanButton = useRef<HTMLButtonElement>(null);
  const wasScanning = useRef(false);
  useEffect(() => {
    if (wasScanning.current && !scanning) scanButton.current?.focus();
    wasScanning.current = scanning;
  }, [scanning]);
  useEffect(() => {
    if (!active) setScanning(false);
  }, [active]);

  const confirm = confirming ? <CancelConfirm r={r} busy={busy} onYes={onCancel} onNo={() => setConfirming(false)} /> : null;
  const askCancel = (
    <button ref={cancelButton} type="button" className="secondary" disabled={busy} onClick={() => setConfirming(true)}>
      예약 취소
    </button>
  );

  const { baseMinutes, holdMinutes, maxKrw } = r.feeRule;
  switch (nextAction(r.state, approvalSent)) {
    case "pay": {
      const { credit, card } = prepayParts(r);
      const ride = `자전거 ${minutesText(baseMinutes)} 이용`;
      return (
        <div className="stack">
          <p className="warn-text" aria-live="off">
            결제 남은 시간 {remaining(r.paymentDeadline, now)}
          </p>
          {confirm ?? (
            <>
              <MockCheckout payLabel="카드 인증하고 결제" busy={busy} onPay={onPay}>
                {credit > 0 ? (
                  <>
                    <div className="row">
                      <span>{ride}</span>
                      <span>{won(r.prepayKrw)}</span>
                    </div>
                    <div className="row">
                      <span>적립금 사용</span>
                      <span>−{won(credit)}</span>
                    </div>
                    <div className="row total">
                      <span>카드로 낼 금액</span>
                      <span>{won(r.checkout?.amountKrw ?? card)}</span>
                    </div>
                  </>
                ) : (
                  <div className="row">
                    <span>{ride}</span>
                    <strong>{won(r.checkout?.amountKrw ?? r.prepayKrw)}</strong>
                  </div>
                )}
              </MockCheckout>
              <p className="hint">3분 안에 결제하지 않으면 예약이 풀려요.</p>
              {askCancel}
            </>
          )}
        </div>
      );
    }
    case "unlock": {
      // 예약 시간. 지나면 서버 주기 작업이 만료하고 낸 금액을 적립한다. 그때까지 기다린다.
      if (expired || (r.reservedUntil && secondsLeft(r.reservedUntil, now) === 0)) {
        return (
          <p className="body waiting">
            예약 시간 {holdMinutes}분이 지났어요. 낸 {won(r.prepayKrw)}은 적립금으로 돌려드려요. 잠시만 기다려 주세요…
          </p>
        );
      }
      const scanner = scanning ? (
        <QrScanner
          onRead={(bikeId) => {
            setScanning(false);
            onUnlock(bikeId);
          }}
          onClose={() => setScanning(false)}
        />
      ) : null;
      return (
        <div className="stack">
          <div className="countdown" aria-live="off">
            <span className="hint">남은 예약 시간</span>
            <span className="mid">{r.reservedUntil ? remaining(r.reservedUntil, now) : `${holdMinutes}:00`}</span>
          </div>
          {scanner ?? confirm ?? (
            <>
              <p className="body">
                자전거에 붙은 QR을 이 시간 안에 찍어 주세요. 그동안 다른 사람은 이 자전거를 예약할 수 없어요. 시간이 지나면 낸 {won(r.prepayKrw)}은
                적립금으로 돌려드려요.
              </p>
              <button
                ref={scanButton}
                type="button"
                disabled={busy}
                onClick={() => {
                  onScan();
                  setScanning(true);
                }}
              >
                QR 찍기
              </button>
              {mockDevice && (
                <>
                  <button type="button" className="secondary" disabled={busy} onClick={() => onUnlock(r.bikeId)}>
                    모의: 카메라 없이 잠금 풀기
                  </button>
                  <button type="button" className="secondary" disabled={busy} onClick={onJam}>
                    모의: 잠금이 안 풀리는 고장
                  </button>
                </>
              )}
              {askCancel}
            </>
          )}
        </div>
      );
    }
    case "ride": {
      const pauseHint = ridePauseHint(paused);
      const nextFare = nextFareText(r, now);
      return (
        <div className="stack">
          <div className="ride">
            <div aria-live="off">
              <p className="hint">이용 시간</p>
              <p className="big">{r.startedAt ? elapsed(r.startedAt, now) : "0:00"}</p>
            </div>
            <div className="right">
              <p className="hint">지금 요금</p>
              <p className="mid">{won(r.currentFareKrw ?? r.prepayKrw)}</p>
            </div>
          </div>
          <p className="next-fare" aria-live="off">
            {nextFare}
          </p>
          <p className="body">다 타면 거치대에 세우고 자물쇠를 잠그세요. 잠근 시각으로 요금이 정해져요.</p>
          <p className="hint">
            {extraRuleText(r.feeRule)} 아무리 오래 타도 {won(maxKrw)}까지만 받아요.
          </p>
          {pauseHint && <p className="hint">{pauseHint}</p>}
          {mockDevice && (
            <>
              <button type="button" disabled={busy} onClick={onLock}>
                반납하기 (모의: 자물쇠 잠그기)
              </button>
              <MockOutage busy={busy} onTest={onTestOutage} />
            </>
          )}
        </div>
      );
    }
    case "receipt":
      return <Receipt r={r} busy={busy} extraSent={extraSent} onPayExtra={onPayExtra} onAgain={onAgain} />;
    case "wait": {
      // 덧붙는 안내는 패널(aria-live)이 나타나거나 바뀔 때 한 번씩만 읽어 준다.
      const slow = unlockSlowText(r.state, now - since);
      return (
        <div className="stack">
          <p className="body waiting">{waitText(r)}</p>
          {slow && <p className="hint">{slow}</p>}
        </div>
      );
    }
    default:
      return (
        <div className="stack">
          <p className="body">{closedNotice(r, approvalSent).text}</p>
          <button type="button" onClick={onAgain}>
            다시 예약하기
          </button>
        </div>
      );
  }
}

type ConfirmProps = { r: Rental; busy: boolean; onYes: () => void; onNo: () => void };

// 취소 확인. 열리면 이 묶음에 초점을 옮겨 화면 낭독기가 질문과 금액을 읽게 한다. Esc 는 돌아가기.
function CancelConfirm({ r, busy, onYes, onNo }: ConfirmProps) {
  const box = useRef<HTMLDivElement>(null);
  const id = useId();
  useEffect(() => box.current?.focus(), []);
  return (
    <div
      ref={box}
      className="confirm"
      role="group"
      aria-labelledby={`${id}-q`}
      aria-describedby={`${id}-d`}
      tabIndex={-1}
      onKeyDown={(e) => {
        if (e.key === "Escape") onNo();
      }}
    >
      <p id={`${id}-q`} className="confirm-q">
        예약을 취소할까요?
      </p>
      <p id={`${id}-d`} className="body">
        {cancelQuestion(r)}
      </p>
      <button type="button" className="danger" disabled={busy} onClick={onYes}>
        취소하기
      </button>
      <button type="button" className="secondary" disabled={busy} onClick={onNo}>
        돌아가기
      </button>
    </div>
  );
}
