import { useCallback, useState, type FormEvent } from "react";
import { decisionText, faultLabel, initialRefund, refundBlockedText, refundEffects, resolveError, resolvedNotice, waitText } from "../faults";
import { END_FIRST_TEXT, endedNotice, moneyText } from "../rentals";
import { bikeHref, rentalHref } from "../route";
import { useLoad, useSend, type Session } from "../session";
import type { Fault, FaultList } from "../types";
import { Choices, Facts, FormActions, NoteField, Problem, RentalStatus, Screen, when } from "../ui";
import { EndRideForm } from "./EndRideForm";

// 고장 신고 (F28): 처리하지 않은 것은 카드로 하나씩, 처리한 것은 표로.
export function FaultsScreen({ session }: { session: Session }) {
  const { client, say } = session;
  const request = useCallback(() => client.GET("/admin/api/v1/faults", { params: {} }), [client]);
  const { data, error, busy, at, reload } = useLoad<FaultList>(session, request);
  const [staleText, setStaleText] = useState("");

  function done(text: string) {
    setStaleText("");
    say(text);
    void reload();
  }

  function stale(text: string) {
    setStaleText(text);
    void reload();
  }

  return (
    <Screen
      title="고장 신고"
      at={at}
      busy={busy}
      onRefresh={() => {
        setStaleText("");
        void reload();
      }}
    >
      <Problem text={error} />
      <Problem text={staleText} />
      {data && (
        <>
          <section aria-labelledby="open-faults">
            <h2 id="open-faults">처리할 신고 {data.open.length}건</h2>
            {data.open.length === 0 && <p className="body">처리할 고장 신고가 없어요.</p>}
            <ul className="cards">
              {data.open.map((f) => (
                <li key={f.report.id}>
                  <OpenFault session={session} fault={f} onDone={done} onStale={stale} />
                </li>
              ))}
            </ul>
          </section>
          <section aria-labelledby="resolved-faults">
            <h2 id="resolved-faults">최근에 처리한 신고</h2>
            {data.resolved.length === 0 ? <p className="body">아직 처리한 신고가 없어요.</p> : <ResolvedFaults faults={data.resolved} />}
          </section>
        </>
      )}
    </Screen>
  );
}

type OpenFaultProps = { session: Session; fault: Fault; onDone: (text: string) => void; onStale: (text: string) => void };

function OpenFault({ session, fault, onDone, onStale }: OpenFaultProps) {
  const [form, setForm] = useState<"end" | "resolve" | null>(null);
  const { report, rental, bikeSuspended, canResolve } = fault;
  const name = `${report.bikeId} ${faultLabel(report.kind)}`;
  const riding = rental.state === "in_use";
  const wait = waitText(fault);
  const close = () => setForm(null);
  const stale = (text: string) => {
    close();
    onStale(text);
  };

  return (
    <article className="card" data-fault={report.id} aria-label={`${name} 신고`}>
      <div className="card-title">
        <h3>{name}</h3>
        {bikeSuspended && <span className="chip warn">자전거 이용 중지됨</span>}
        <span className="hint">{when(report.reportedAt)} 신고</span>
      </div>
      <Facts
        rows={[
          { label: "이용자 설명", value: report.note ?? "적지 않음" },
          { label: "이용 건", value: <RentalStatus rental={rental} withFaults={false} /> },
          { label: "돈", value: moneyText(rental) },
        ]}
      />
      {riding && <p className="warn-text">{END_FIRST_TEXT}</p>}
      {wait && <p className="hint">{wait}</p>}
      {form === "end" && riding && (
        <EndRideForm
          session={session}
          rental={rental}
          reports={[report]}
          initial={report.id}
          onDone={(d) => {
            close();
            onDone(`${endedNotice(d.rental)} 이제 이 신고를 처리할 수 있어요.`);
          }}
          onStale={stale}
          onCancel={close}
        />
      )}
      {form === "resolve" && canResolve && (
        <ResolveForm
          session={session}
          fault={fault}
          onDone={(f) => {
            close();
            onDone(resolvedNotice(f));
          }}
          onStale={stale}
          onCancel={close}
        />
      )}
      <div className="card-actions">
        {riding && form === null && (
          <button type="button" className="warn" aria-label={`${name} 이용 종료`} onClick={() => setForm("end")}>
            이용 종료
          </button>
        )}
        {canResolve && form === null && (
          <button type="button" aria-label={`${name} 처리`} onClick={() => setForm("resolve")}>
            처리
          </button>
        )}
        <a className="text-link" href={rentalHref(rental.id)} aria-label={`${name} 이용 건 보기`}>
          이용 건 보기
        </a>
        <a className="text-link" href={bikeHref(report.bikeId)}>
          자전거 {report.bikeId}
        </a>
      </div>
    </article>
  );
}

type ResolveFormProps = { session: Session; fault: Fault; onDone: (fault: Fault) => void; onStale: (text: string) => void; onCancel: () => void };

function ResolveForm({ session, fault, onDone, onStale, onCancel }: ResolveFormProps) {
  const { report, rental, canRefund } = fault;
  const [refund, setRefund] = useState<boolean | null>(initialRefund(fault));
  const [note, setNote] = useState("");
  const { busy, error, setError, send } = useSend(session, onDone, onStale);
  const name = `${report.bikeId} ${faultLabel(report.kind)}`;

  async function submit(e: FormEvent) {
    e.preventDefault();
    const invalid = resolveError(refund, note);
    if (refund === null || invalid) return setError(invalid ?? "");
    await send(session.client.POST("/admin/api/v1/faults/{faultId}/resolve", { params: { path: { faultId: report.id } }, body: { refund, note: note.trim() } }));
  }

  return (
    <form className="reason-form boxed" onSubmit={submit} aria-label={`${name} 신고 처리`}>
      <Choices
        legend="결제를 취소할까요?"
        choices={[
          { value: true, label: "고장을 인정하고 결제를 취소하기", hint: canRefund ? refundEffects(rental).join(" ") : refundBlockedText(rental), disabled: !canRefund },
          { value: false, label: "결제를 그대로 두기", hint: "돈은 바뀌지 않고 신고만 닫아요." },
        ]}
        value={refund}
        onPick={(v) => {
          setRefund(v);
          setError("");
        }}
      />
      <NoteField
        label="처리 내용"
        value={note}
        onChange={(v) => {
          setNote(v);
          setError("");
        }}
        invalid={error !== ""}
        placeholder="예: 현장에서 브레이크 줄이 끊어진 것을 확인함"
      />
      <p className="hint">처리한 신고는 다시 열 수 없어요. 처리 내용은 이용자에게 보이지 않아요.</p>
      <Problem text={error} />
      <FormActions submit="처리하기" busy={busy} onCancel={onCancel} />
    </form>
  );
}

function ResolvedFaults({ faults }: { faults: readonly Fault[] }) {
  return (
    <div className="table-box">
      <table className="table wide">
        <thead>
          <tr>
            <th scope="col">신고 시각</th>
            <th scope="col">자전거</th>
            <th scope="col">고장</th>
            <th scope="col">결정</th>
            <th scope="col">처리 내용</th>
            <th scope="col">처리한 사람·시각</th>
            <th scope="col">이용 건</th>
          </tr>
        </thead>
        <tbody>
          {faults.map(({ report, rental, bikeSuspended }) => (
            <tr key={report.id} data-fault={report.id}>
              <td data-label="신고 시각" className="time">
                {when(report.reportedAt)}
              </td>
              <td data-label="자전거" className="mono">
                <span className="marks">
                  {report.bikeId}
                  {bikeSuspended && <span className="chip warn">이용 중지됨</span>}
                </span>
              </td>
              <td data-label="고장">{faultLabel(report.kind)}</td>
              <td data-label="결정">{decisionText(report)}</td>
              <td data-label="처리 내용" className="text">
                {report.resolutionNote}
              </td>
              <td data-label="처리한 사람·시각" className="who-when">
                <span>
                  {report.resolvedBy} <span className="sub">{when(report.resolvedAt)}</span>
                </span>
              </td>
              <td data-label="이용 건">
                <a className="text-link" href={rentalHref(rental.id)} aria-label={`${report.bikeId} ${faultLabel(report.kind)} 이용 건 보기`}>
                  보기
                </a>
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}
