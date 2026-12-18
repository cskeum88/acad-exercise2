import type { Rental } from "./api/client";
import { MockCheckout } from "./Checkout";
import { EXTRA_WAITING_TEXT, extraAmount, extraDueText, extraView, fareBreakdown, koreanDateTime, minutesText, operatorEndText } from "./fare";
import { cardCancelParts, cardCancelText, closedMoney } from "./history/history";
import { won } from "./rental";
import { extraParts, prepayParts } from "./reservation";

type Props = {
  r: Rental;
  busy: boolean;
  extraSent: boolean; // 추가 요금 승인 결과를 기다리는 중 (202 또는 PAYMENT_IN_PROGRESS)
  onPayExtra: (authToken: string) => void;
  onAgain: () => void;
};

// 반납 뒤 영수증. 미수금이면 추가 요금 결제창을 보인다 (3단계).
export function Receipt({ r, busy, extraSent, onPayExtra, onAgain }: Props) {
  const view = extraView(r, extraSent);
  return (
    <div className="stack">
      <ReceiptRows r={r} />
      {view === "pay" && (
        <>
          <p className="warn-text">{extraDueText(r)}</p>
          <MockCheckout payLabel="추가 요금 결제" busy={busy} onPay={onPayExtra}>
            <div className="row">
              <span>추가 요금</span>
              <span>
                <strong>{won(extraAmount(r))}</strong>
              </span>
            </div>
          </MockCheckout>
          <p className="hint">추가 요금은 카드로만 낼 수 있어요.</p>
        </>
      )}
      {view === "waiting" && <p className="body waiting">{EXTRA_WAITING_TEXT}</p>}
      {r.state === "settled" && (
        <button type="button" onClick={onAgain}>
          다시 예약하기
        </button>
      )}
    </div>
  );
}

// 영수증의 금액 줄들: 이용 시간과 요금, 선결제, 추가 결제와 낸 시각.
// 반납 직후의 영수증과 이용 내역의 자세히 보기가 같이 쓴다.
export function ReceiptRows({ r }: { r: Rental }) {
  return (
    <>
      <RideRows r={r} fareLabel="요금" />
      <PrepayRows r={r} />
      <div className="row total">
        <span>추가 결제</span>
        <span>{won(r.extraKrw)}</span>
      </div>
      {extraView(r, false) === "paid" && r.extraPaidAt && <Row label="추가 결제 시각" value={koreanDateTime(r.extraPaidAt)} />}
    </>
  );
}

// 이용 시간, 요금과 그 설명(이 건에 고정된 요금 규칙). 운영자가 이용을 끝냈으면 그 사실과 요금을 어디까지 셌는지 먼저 알린다.
function RideRows({ r, fareLabel }: { r: Rental; fareLabel: string }) {
  const fare = fareBreakdown(r);
  const ended = operatorEndText(r);
  return (
    <>
      {ended && <p className="body">{ended}</p>}
      <Row label="이용 시간" value={minutesText(r.rideMinutes ?? 0)} />
      <Row label={fareLabel} value={won(r.fareKrw)} />
      {fare && (
        <div className="fare-note">
          <p className="hint">{fare.summary}</p>
          {fare.capped && <p className="hint">{fare.capped}</p>}
        </div>
      )}
    </>
  );
}

// 선결제. 적립금을 썼으면 적립금과 카드로 나눈 금액도 보인다.
export function PrepayRows({ r }: { r: Rental }) {
  const { credit, card } = prepayParts(r);
  return <PaidRows label="선결제" paid={r.prepayKrw} credit={credit} card={card} />;
}

function PaidRows({ label, paid, credit, card }: { label: string; paid: number; credit: number; card: number }) {
  return (
    <>
      <Row label={label} value={won(paid)} />
      {credit > 0 && (
        <>
          <Row part label="적립금 사용" value={won(credit)} />
          <Row part label="카드 결제" value={won(card)} />
        </>
      )}
    </>
  );
}

// 취소·만료되거나 결제가 취소된 건의 돈: 낸 금액, 적립금으로 돌려받은 금액, 카드 결제 취소가 어디까지 갔는지.
// 탄 뒤에 취소한 건(fault_accepted)은 원래 요금부터, 받지 않는 추가 요금과 남은 요금이 없다는 것까지 보인다.
export function ClosedRows({ r }: { r: Rental }) {
  const { paid, credit, card, credited, cardCancelled } = closedMoney(r);
  if (paid === 0) return <p className="hint">낸 돈이 없어 돌려드릴 금액은 없어요.</p>;
  const ridden = r.refundReason === "fault_accepted";
  const { waived } = extraParts(r);
  return (
    <>
      {ridden && <RideRows r={r} fareLabel="원래 요금" />}
      <PaidRows label="낸 금액" paid={paid} credit={credit} card={card} />
      {credited > 0 && <Row label="적립금으로 돌려받음" value={won(credited)} />}
      {cardCancelled > 0 && <Row label={`카드 결제 취소 (${cardCancelText(r)})`} value={won(cardCancelled)} />}
      {cardCancelParts(r).map(({ label, krw }) => (
        <Row key={label} part label={label} value={won(krw)} />
      ))}
      {waived > 0 && <Row label="받지 않는 추가 요금" value={won(waived)} />}
      {ridden && (
        <div className="row total">
          <span>최종 요금</span>
          <span>{won(0)}</span>
        </div>
      )}
    </>
  );
}

function Row({ label, value, part = false }: { label: string; value: string; part?: boolean }) {
  return (
    <div className={part ? "row part" : "row"}>
      <span className="hint">{label}</span>
      <span>{value}</span>
    </div>
  );
}
