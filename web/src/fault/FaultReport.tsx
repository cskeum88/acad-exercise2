import { useEffect, useId, useRef, useState, type FormEvent } from "react";
import { ask } from "../api/ask";
import type { Client, FaultKind, FaultReport as Report, Rental } from "../api/client";
import { koreanDateTime } from "../fare";
import type { Notice } from "../reservation";
import {
  FAULTS,
  NOTE_MAX,
  canReportFault,
  faultAdvice,
  faultErrorText,
  faultLabel,
  faultProblem,
  lockReportedText,
  noteLength,
  reportedNotice,
  resolvedText,
} from "./fault";

type Props = {
  r: Rental;
  now: number;
  client: Client;
  say: (notice: Notice) => void;
  onReported: (report: Report) => void;
};

// 고장 신고(F15). 예약·이용 중 패널, 영수증, 이용 내역의 자세히 보기가 같이 쓴다.
// 신고한 고장을 시각과 함께 보이고 운영자가 확인했으면 그 시각도 보인다. 서버가 아직 받을 만하면 "고장 신고" 버튼을 둔다. 창을 띄우지 않고 카드 안에서 적는다.
// 패널(aria-live)이 글자마다 읽지 않게 이 안은 조용히 두고, 결과는 화면 위쪽 알림으로 읽어 준다.
export function FaultReport({ r, now, client, say, onReported }: Props) {
  const [open, setOpen] = useState(false);
  const button = useRef<HTMLButtonElement>(null);
  const wasOpen = useRef(false);
  useEffect(() => {
    if (wasOpen.current && !open) button.current?.focus();
    wasOpen.current = open;
  }, [open]);

  const reports = r.faultReports ?? [];
  const canReport = canReportFault(r, now);
  const lockText = lockReportedText(r);
  if (!canReport && reports.length === 0) return null;
  return (
    <div className="fault" aria-live="off">
      {reports.length > 0 && (
        <ul className="reports" aria-label="신고한 고장">
          {reports.map((f) => (
            <li key={f.kind}>
              <span className="row">
                <span>{faultLabel(f.kind)}</span>
                <span className="hint">{koreanDateTime(f.reportedAt)} 신고함</span>
              </span>
              {f.note && <span className="hint">{f.note}</span>}
              {f.resolvedAt && <span className="resolved">{resolvedText(f.resolvedAt)}</span>}
            </li>
          ))}
        </ul>
      )}
      {lockText && <p className="hint">{lockText}</p>}
      {canReport && !open && (
        <button ref={button} type="button" className="secondary" onClick={() => setOpen(true)}>
          고장 신고
        </button>
      )}
      {canReport && open && (
        <FaultForm
          r={r}
          client={client}
          onClose={() => setOpen(false)}
          onDone={(report, isNew) => {
            setOpen(false);
            onReported(report);
            say(reportedNotice(report, isNew, r.state));
          }}
        />
      )}
    </div>
  );
}

type FormProps = { r: Rental; client: Client; onClose: () => void; onDone: (report: Report, isNew: boolean) => void };

// 열리면 이 묶음에 초점을 옮긴다. Esc 는 닫기.
function FaultForm({ r, client, onClose, onDone }: FormProps) {
  const [kind, setKind] = useState<FaultKind | null>(null);
  const [note, setNote] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const box = useRef<HTMLFormElement>(null);
  const id = useId();
  useEffect(() => box.current?.focus(), []);

  const reportedAt = (k: FaultKind) => r.faultReports?.find((f) => f.kind === k)?.reportedAt;
  const advice = faultAdvice(r.state, kind);
  const length = noteLength(note);

  async function send(e: FormEvent) {
    e.preventDefault();
    const problem = faultProblem(kind, note);
    setError(problem);
    if (problem || !kind) return;
    setBusy(true);
    const { data, error, status } = await ask(
      client.POST("/api/v1/rentals/{rentalId}/fault", {
        params: { path: { rentalId: r.id } },
        body: { kind, note: note.trim() || undefined },
      }),
    );
    setBusy(false);
    if (data) onDone(data, status === 201);
    else setError(faultErrorText(error?.code, error?.message ?? ""));
  }

  return (
    <form
      ref={box}
      className="confirm"
      aria-labelledby={`${id}-t`}
      tabIndex={-1}
      noValidate
      onSubmit={send}
      onKeyDown={(e) => {
        if (e.key === "Escape" && !e.nativeEvent.isComposing) onClose(); // 한글을 만드는 중의 Esc 는 닫기가 아니다
      }}
    >
      <p id={`${id}-t`} className="confirm-q">
        고장 신고
      </p>
      <fieldset className="kinds">
        <legend className="body">어디가 고장 났나요?</legend>
        {FAULTS.map(({ kind: k, label }) => {
          const at = reportedAt(k);
          return (
            <label key={k} className="check">
              <input type="radio" name={`${id}-kind`} value={k} checked={kind === k} disabled={at !== undefined} onChange={() => {
                  setKind(k);
                  setError(null);
                }} />
              <span>
                {label}
                {at && <span className="hint"> · {koreanDateTime(at)} 신고함</span>}
              </span>
            </label>
          );
        })}
      </fieldset>
      {/* 고른 종류에 따라 바뀌는 안내. 나타날 때 읽히도록 늘 그려 둔다. */}
      <div aria-live="polite">{advice && <p className="message warn flat">{advice}</p>}</div>
      <label className="body" htmlFor={`${id}-n`}>
        설명 {kind === "other" ? "(꼭 적어 주세요)" : "(선택)"}
      </label>
      <textarea
        id={`${id}-n`}
        rows={3}
        value={note}
        required={kind === "other"}
        aria-describedby={`${id}-p ${id}-c`}
        onChange={(e) => {
          setNote(e.target.value);
          setError(null); // 고치는 동안 앞선 오류를 남겨 두지 않는다
        }}
      />
      <p className="row">
        <span id={`${id}-p`} className="hint">
          이름·전화번호는 적지 마세요.
        </span>
        <span id={`${id}-c`} className={length > NOTE_MAX ? "warn-text small" : "hint"}>
          {length}/{NOTE_MAX}자
        </span>
      </p>
      {/* 타는 중의 자물쇠 고장은 위 안내가 이용과 요금이 어떻게 되는지 이미 알린다. */}
      {!(r.state === "in_use" && kind === "lock") && <p className="hint">신고만으로 이용이 끝나거나 요금이 바뀌지 않아요.</p>}
      {error && (
        <p className="message flat" role="alert">
          {error}
        </p>
      )}
      <button type="submit" disabled={busy}>
        신고하기
      </button>
      <button type="button" className="secondary" disabled={busy} onClick={onClose}>
        닫기
      </button>
    </form>
  );
}
