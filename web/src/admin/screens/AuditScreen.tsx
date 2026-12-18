import { useCallback, useEffect, useState, type FormEvent } from "react";
import { exactTime } from "../admin";
import { CATEGORIES, EMPTY_AUDIT, actionLabel, actorLabel, auditFormError, auditQuery, auditTarget, type AuditForm } from "../auditLog";
import { usePages, type Session } from "../session";
import type { AuditCategory, AuditEntry, AuditList } from "../types";
import { Field, Problem, Screen } from "../ui";

const pageOf = (d: AuditList) => ({ items: d.entries, next: d.next });

// 감사 기록 (F26): 누가, 언제, 무엇을 봤거나 바꿨고, 무엇이 거부됐는지.
export function AuditScreen({ session }: { session: Session }) {
  const { client } = session;
  const request = useCallback((form: AuditForm, before?: number) => client.GET("/admin/api/v1/audit", { params: { query: auditQuery(form, before) } }), [client]);
  const { items, next, error, busy, at, find, more, refresh } = usePages<AuditForm, AuditList, AuditEntry, number>(session, request, pageOf);
  const [form, setForm] = useState(EMPTY_AUDIT);
  const [formError, setFormError] = useState("");

  useEffect(() => void find(EMPTY_AUDIT), [find]);

  async function submit(e: FormEvent) {
    e.preventDefault();
    const invalid = auditFormError(form);
    setFormError(invalid ?? "");
    if (!invalid) await find({ ...form });
  }

  const set = (part: Partial<AuditForm>) => setForm({ ...form, ...part });
  return (
    <Screen title="감사 기록" at={at} busy={busy} onRefresh={refresh}>
      <form className="filters" onSubmit={submit} aria-label="감사 기록 찾기">
        <Field id="audit-category" label="기록 종류">
          <select id="audit-category" value={form.category} onChange={(e) => set({ category: e.target.value as AuditCategory })}>
            {CATEGORIES.map((c) => (
              <option key={c.id} value={c.id}>
                {c.label}
              </option>
            ))}
          </select>
        </Field>
        <Field id="audit-actor" label="누가 (관리자 ID)">
          <input id="audit-actor" maxLength={200} autoComplete="off" spellCheck={false} value={form.actor} onChange={(e) => set({ actor: e.target.value })} />
        </Field>
        <Field id="audit-from" label="시작 날짜">
          <input id="audit-from" type="date" value={form.from} onChange={(e) => set({ from: e.target.value })} />
        </Field>
        <Field id="audit-to" label="끝 날짜 (그날까지)">
          <input id="audit-to" type="date" value={form.to} onChange={(e) => set({ to: e.target.value })} />
        </Field>
        <button type="submit">찾기</button>
      </form>
      <Problem text={formError} />
      <Problem text={error} />
      {items && items.length === 0 && <p className="body">조건에 맞는 기록이 없어요.</p>}
      {items && items.length > 0 && <AuditTable entries={items} />}
      {next !== undefined && (
        <button type="button" className="secondary more" disabled={busy} onClick={() => more(next)}>
          더 보기
        </button>
      )}
    </Screen>
  );
}

function AuditTable({ entries }: { entries: readonly AuditEntry[] }) {
  return (
    <div className="table-box">
      <table className="table wide">
        <thead>
          <tr>
            <th scope="col">시각</th>
            <th scope="col">누가·접속한 곳</th>
            <th scope="col">한 일</th>
            <th scope="col">대상</th>
            <th scope="col">내용</th>
          </tr>
        </thead>
        <tbody>
          {entries.map((e) => (
            <tr key={e.id} data-audit={e.action}>
              <td data-label="시각" className="time">
                {exactTime(e.at)}
              </td>
              <td data-label="누가" className="who-when">
                <span>
                  {actorLabel(e.actor)}
                  {e.remoteAddr && <span className="sub">{e.remoteAddr}</span>}
                </span>
              </td>
              <td data-label="한 일">
                <span className="marks">
                  {actionLabel(e.action)}
                  {e.result === "rejected" && <span className="chip warn">거부됨</span>}
                </span>
              </td>
              <td data-label="대상" className="id">
                <Target target={e.target} />
              </td>
              <td data-label="내용" className="text">
                {e.detail}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

function Target({ target }: { target: string }) {
  const { text, href } = auditTarget(target);
  return href ? (
    <a className="text-link" href={href}>
      {text}
    </a>
  ) : (
    text
  );
}
