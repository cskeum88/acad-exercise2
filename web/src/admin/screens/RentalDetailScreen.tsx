import { useCallback, useState } from "react";
import { won } from "../admin";
import { decisionText, faultLabel } from "../faults";
import {
  END_FIRST_TEXT,
  LEDGER_HINT,
  PERSON_ERASED_TEXT,
  RETRY_HINT,
  endedNotice,
  ledgerAmount,
  ledgerLabel,
  moneyRows,
  personRows,
  refundLines,
  rentalTimes,
  retriedNotice,
  rideText,
} from "../rentals";
import { bikeHref, tabHref } from "../route";
import { useLoad, useSend, type Session } from "../session";
import type { FaultReport, LedgerEntry, Person, RentalDetail } from "../types";
import { Facts, Problem, RentalStatus, Screen, when } from "../ui";
import { EndRideForm } from "./EndRideForm";

type Props = { session: Session; rentalId: string; onChanged: () => void };

// 이용 건 하나: 시각, 금액, 결제 취소, 원장, 고장 신고와 운영자가 할 수 있는 일.
export function RentalDetailScreen({ session, rentalId, onChanged }: Props) {
  const { client, say } = session;
  const request = useCallback(() => client.GET("/admin/api/v1/rentals/{rentalId}", { params: { path: { rentalId } } }), [client, rentalId]);
  const { data, error, busy, at, reload, show } = useLoad<RentalDetail>(session, request);
  const [staleText, setStaleText] = useState("");

  function changed(detail: RentalDetail, text: string) {
    onChanged();
    setStaleText("");
    show(detail);
    say(text);
  }

  function stale(text: string) {
    onChanged();
    setStaleText(text);
    void reload();
  }

  return (
    <Screen
      title="이용 건"
      at={at}
      busy={busy}
      onRefresh={() => {
        setStaleText("");
        void reload();
      }}
    >
      <p className="crumbs">
        <a className="text-link" href={tabHref("rentals")}>
          ← 이용 이력
        </a>
        <span className="sub">번호 {rentalId}</span>
      </p>
      <Problem text={error} />
      <Problem text={staleText} />
      {data && (
        <>
          <div className="detail-grid">
            <div className="stack">
              <Summary detail={data} />
              <Refund session={session} detail={data} onDone={(d) => changed(d, retriedNotice(d.rental))} onStale={stale} />
            </div>
            <div className="stack">
              {data.canEndRide && <EndRide session={session} detail={data} onDone={(d) => changed(d, endedNotice(d.rental))} onStale={stale} />}
              <Reports reports={data.rental.faultReports} />
              <PersonCard session={session} rentalId={rentalId} />
            </div>
          </div>
          <Ledger entries={data.ledger} />
        </>
      )}
    </Screen>
  );
}

function Summary({ detail: { rental } }: { detail: RentalDetail }) {
  const ride = rideText(rental);
  return (
    <section className="card" aria-labelledby="rental-summary">
      <div className="card-title">
        <h2 id="rental-summary">자전거 {rental.bikeId}</h2>
        <RentalStatus rental={rental} />
        <a className="text-link" href={bikeHref(rental.bikeId)}>
          자전거 보기
        </a>
      </div>
      <h3>시각</h3>
      <Facts rows={[...rentalTimes(rental).map(({ label, at }) => ({ label, value: when(at) })), ...(ride ? [{ label: "이용 시간", value: ride }] : [])]} />
      <h3>금액</h3>
      <Facts rows={moneyRows(rental).map(({ label, krw, part, note }) => ({ label, part, value: note ? `${won(krw)} · ${note}` : won(krw) }))} />
      <p className="hint">요금 규칙 {rental.feeRuleVersion}번으로 계산해요.</p>
    </section>
  );
}

type ActionProps = { session: Session; detail: RentalDetail; onDone: (detail: RentalDetail) => void; onStale: (text: string) => void };

function Refund({ session, detail: { rental, canRetryRefund }, onDone, onStale }: ActionProps) {
  const { busy, error, send } = useSend(session, onDone, onStale);
  const lines = refundLines(rental);
  if (lines.length === 0) return null;
  return (
    <section className="card" aria-labelledby="rental-refund">
      <h2 id="rental-refund">결제 취소</h2>
      <div className="lines">
        {lines.map((line) => (
          <p key={line} className="body">
            {line}
          </p>
        ))}
      </div>
      {canRetryRefund && (
        <>
          <button
            type="button"
            disabled={busy}
            onClick={() => send(session.client.POST("/admin/api/v1/rentals/{rentalId}/refund/retry", { params: { path: { rentalId: rental.id } } }))}
          >
            결제 취소 다시 시도
          </button>
          <p className="hint">{RETRY_HINT}</p>
        </>
      )}
      <Problem text={error} />
    </section>
  );
}

function EndRide({ session, detail: { rental }, onDone, onStale }: ActionProps) {
  const [open, setOpen] = useState(false);
  const reports = rental.faultReports.filter((f) => !f.resolvedAt);
  return (
    <section className="card" aria-labelledby="rental-end">
      <h2 id="rental-end">이용 종료</h2>
      <p className="body">자전거를 잠글 수 없어 이용이 끝나지 않을 때만 쓰세요.</p>
      <p className="warn-text">{END_FIRST_TEXT}</p>
      {open ? (
        <EndRideForm
          session={session}
          rental={rental}
          reports={reports}
          // 신고가 있으면 어느 시각까지 셀지 운영자가 고른다. 없으면 고를 것이 지금뿐이다.
          initial={reports.length > 0 ? null : "now"}
          onDone={onDone}
          onStale={onStale}
          onCancel={() => setOpen(false)}
        />
      ) : (
        <button type="button" className="warn" onClick={() => setOpen(true)}>
          이용 종료
        </button>
      )}
    </section>
  );
}

function Reports({ reports }: { reports: readonly FaultReport[] }) {
  if (reports.length === 0) return null;
  return (
    <section className="card" aria-labelledby="rental-faults">
      <h2 id="rental-faults">고장 신고</h2>
      <ul className="report-list">
        {reports.map((f) => (
          <li key={f.id} data-fault={f.id}>
            <p>
              <strong>{faultLabel(f.kind)}</strong> <span className="sub">{when(f.reportedAt)} 신고</span>
            </p>
            {f.note && <p className="body">{f.note}</p>}
            {f.resolvedAt ? (
              <p className="hint">
                {decisionText(f)} · {f.resolutionNote} · {f.resolvedBy} · {when(f.resolvedAt)}
              </p>
            ) : (
              <a className="text-link" href={tabHref("faults")}>
                처리하러 가기
              </a>
            )}
          </li>
        ))}
      </ul>
    </section>
  );
}

// 누구의 이용 건인지. 눌렀을 때만 묻고, 답은 이 조각의 상태에만 두어 화면을 떠나면 사라진다.
function PersonCard({ session, rentalId }: { session: Session; rentalId: string }) {
  const [person, setPerson] = useState<Person | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  async function look() {
    setBusy(true);
    setError("");
    const answer = await session.ask(session.client.GET("/admin/api/v1/rentals/{rentalId}/person", { params: { path: { rentalId } } }));
    if (answer.kind === "expired") return;
    setBusy(false);
    if (answer.kind === "ok") setPerson(answer.data);
    else setError(answer.text);
  }

  const rows = person && personRows(person);
  return (
    <section className="card" aria-labelledby="rental-person">
      <h2 id="rental-person">이용자</h2>
      {!person && (
        <button type="button" className="secondary" disabled={busy} onClick={look}>
          이용자 확인
        </button>
      )}
      {rows && <Facts rows={rows.map(({ label, text }) => ({ label, value: text }))} />}
      {person && !rows && <p className="body">{PERSON_ERASED_TEXT}</p>}
      <p className="hint">볼 때마다 누구의 개인정보를 봤는지 감사 기록에 남아요. 이 화면을 떠나면 지워져요.</p>
      <Problem text={error} />
    </section>
  );
}

function Ledger({ entries }: { entries: readonly LedgerEntry[] }) {
  return (
    <section aria-labelledby="rental-ledger">
      <h2 id="rental-ledger">원장</h2>
      {entries.length === 0 ? (
        <p className="body">아직 적힌 돈이 없어요.</p>
      ) : (
        <>
          <div className="table-box">
            <table className="table">
              <thead>
                <tr>
                  <th scope="col">적은 시각</th>
                  <th scope="col">내용</th>
                  <th scope="col" className="num">
                    금액
                  </th>
                  <th scope="col">승인번호</th>
                </tr>
              </thead>
              <tbody>
                {entries.map((e, i) => (
                  <tr key={i} data-ledger={e.kind}>
                    <td data-label="적은 시각" className="time">
                      {when(e.recordedAt)}
                    </td>
                    <td data-label="내용">{ledgerLabel(e.kind)}</td>
                    <td data-label="금액" className="num">
                      {ledgerAmount(e)}
                    </td>
                    <td data-label="승인번호">{e.approvalNo ?? <span className="sub">—</span>}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
          <p className="hint">{LEDGER_HINT}</p>
        </>
      )}
    </section>
  );
}
