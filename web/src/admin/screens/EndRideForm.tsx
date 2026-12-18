import { useState, type FormEvent } from "react";
import { END_EFFECT_TEXT, endChoices, endRideBody, endRideError, type EndAt } from "../rentals";
import { useSend, type Session } from "../session";
import type { FaultReport, Rental, RentalDetail } from "../types";
import { Choices, FormActions, NoteField, Problem } from "../ui";

type Props = {
  session: Session;
  rental: Rental;
  reports: readonly FaultReport[]; // 요금을 셀 마지막 시각으로 고를 수 있는 신고
  initial: EndAt;
  onDone: (detail: RentalDetail) => void;
  onStale: (text: string) => void;
  onCancel: () => void;
};

// 이용 종료 (F28): 잠글 수 없는 자전거의 이용을 운영자가 끝낸다. 고장 신고 탭과 이용 건 화면이 함께 쓴다.
export function EndRideForm({ session, rental, reports, initial, onDone, onStale, onCancel }: Props) {
  const [until, setUntil] = useState<EndAt>(initial);
  const [reason, setReason] = useState("");
  const { busy, error, setError, send } = useSend(session, onDone, onStale);

  async function submit(e: FormEvent) {
    e.preventDefault();
    const invalid = endRideError(until, reason);
    if (invalid) return setError(invalid);
    await send(session.client.POST("/admin/api/v1/rentals/{rentalId}/end", { params: { path: { rentalId: rental.id } }, body: endRideBody(until, reason) }));
  }

  return (
    <form className="reason-form boxed" onSubmit={submit} aria-label={`${rental.bikeId} 이용 종료`}>
      <Choices
        legend="요금을 언제까지 셀까요?"
        choices={endChoices(reports)}
        value={until}
        onPick={(v) => {
          setUntil(v);
          setError("");
        }}
      />
      <NoteField
        label="이용 종료 사유"
        value={reason}
        onChange={(v) => {
          setReason(v);
          setError("");
        }}
        invalid={error !== ""}
        placeholder="예: 자물쇠가 잠기지 않아 현장에서 회수함"
        autoFocus
      />
      <p className="hint">{END_EFFECT_TEXT}</p>
      <Problem text={error} />
      <FormActions submit="이용 종료하기" busy={busy} warn onCancel={onCancel} />
    </form>
  );
}
