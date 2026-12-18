import { useId, type ReactNode } from "react";
import { REASON_MAX, charCount, clockTime, pastTime } from "./admin";
import { rentalMarks, stateLabel } from "./rentals";
import type { Rental } from "./types";

// 탭들이 함께 쓰는 작은 조각.

// 지난 기록의 시각. 올해가 아니면 해를 붙인다.
export const when = (iso: string | undefined) => pastTime(iso, Date.now());

export function Problem({ text }: { text: string }) {
  return text ? (
    <p className="message" role="alert">
      {text}
    </p>
  ) : null;
}

type ScreenProps = {
  title: string;
  at: string; // 마지막으로 받은 시각. 아직이면 빈 문자열
  busy: boolean;
  onRefresh: () => unknown;
  children: ReactNode;
};

// 탭 하나의 틀: 제목, 언제 받은 것인지, 새로 고침.
export function Screen({ title, at, busy, onRefresh, children }: ScreenProps) {
  const id = useId();
  return (
    <section className="admin-screen" aria-labelledby={id} aria-busy={busy}>
      <div className="screen-head">
        <h1 id={id} tabIndex={-1}>
          {title}
        </h1>
        <span className="hint">{busy ? "불러오는 중이에요…" : at && `${clockTime(at)} 기준`}</span>
        <button type="button" className="secondary" onClick={onRefresh}>
          새로 고침
        </button>
      </div>
      {children}
    </section>
  );
}

type NoteFieldProps = {
  label: string;
  value: string;
  onChange: (value: string) => void;
  invalid: boolean;
  placeholder: string;
  autoFocus?: boolean;
};

// 운영자가 적는 글(사유, 처리 내용, 확인한 내용). 1~200자이고 감사 기록에 남는다.
export function NoteField({ label, value, onChange, invalid, placeholder, autoFocus }: NoteFieldProps) {
  const id = useId();
  const n = charCount(value.trim());
  return (
    <>
      <label className="field" htmlFor={id}>
        <span>{label}</span>
        <textarea
          id={id}
          rows={2}
          value={value}
          aria-invalid={invalid || undefined}
          aria-describedby={`${id}-count`}
          placeholder={placeholder}
          autoFocus={autoFocus}
          onChange={(e) => onChange(e.target.value)}
        />
      </label>
      <p id={`${id}-count`} className={n > REASON_MAX ? "hint over" : "hint"}>
        {n}/{REASON_MAX}자 · 감사 기록에 남아요
      </p>
    </>
  );
}

// 찾기 칸 하나: 이름과 입력 칸. children 은 같은 id 를 가진 입력 칸이다.
export function Field({ id, label, children }: { id: string; label: string; children: ReactNode }) {
  return (
    <div className="field">
      <label htmlFor={id}>{label}</label>
      {children}
    </div>
  );
}

type FormActionsProps = { submit: string; busy: boolean; warn?: boolean; onCancel: () => void };

export function FormActions({ submit, busy, warn, onCancel }: FormActionsProps) {
  return (
    <div className="reason-actions">
      <button type="submit" className={warn ? "warn" : undefined} disabled={busy}>
        {submit}
      </button>
      <button type="button" className="secondary" onClick={onCancel}>
        취소
      </button>
    </div>
  );
}

export type Choice<V> = { value: V; label: string; hint?: string; disabled?: boolean };

type ChoicesProps<V> = { legend: string; choices: readonly Choice<V>[]; value: V | null; onPick: (value: V) => void };

// 하나만 고르는 칸들. value 가 null 이면 아무것도 고르지 않은 채로 보인다.
export function Choices<V extends string | number | boolean>({ legend, choices, value, onPick }: ChoicesProps<V>) {
  const name = useId();
  return (
    <fieldset className="choices">
      <legend>{legend}</legend>
      {choices.map((c) => (
        <div key={String(c.value)} className="choice">
          <label>
            <input
              type="radio"
              name={name}
              checked={c.value === value}
              disabled={c.disabled}
              aria-describedby={c.hint ? `${name}-${String(c.value)}` : undefined}
              onChange={() => onPick(c.value)}
            />
            <span>{c.label}</span>
          </label>
          {c.hint && (
            <p id={`${name}-${String(c.value)}`} className="hint">
              {c.hint}
            </p>
          )}
        </div>
      ))}
    </fieldset>
  );
}

// 이름과 값의 목록.
export function Facts({ rows }: { rows: readonly { label: string; value: ReactNode; part?: boolean }[] }) {
  return (
    <dl className="facts">
      {rows.map(({ label, value, part }) => (
        <div key={label} className={part ? "part" : undefined}>
          <dt>{label}</dt>
          <dd>{value}</dd>
        </div>
      ))}
    </dl>
  );
}

// 이용 건의 상태와 그 옆의 표시. withFaults: 고장 신고의 개수도 보일지 (고장 신고 카드 안에서는 되풀이라 뺀다).
export function RentalStatus({ rental, withFaults = true }: { rental: Rental; withFaults?: boolean }) {
  return (
    <span className="marks">
      <span className={rental.state === "due" ? "state due" : "state"}>{stateLabel(rental.state)}</span>
      {rentalMarks(rental, withFaults).map((m) => (
        <span key={m.text} className={m.warn ? "chip warn" : "chip plain"}>
          {m.text}
        </span>
      ))}
    </span>
  );
}
