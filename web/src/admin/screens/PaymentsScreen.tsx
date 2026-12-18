import { useCallback, useState, type FormEvent } from "react";
import { reasonError, won } from "../admin";
import { CHECK_HINT, mismatchAmounts, mismatchLabel, unpaidCutText, unpaidSummary } from "../payments";
import { rentalHref } from "../route";
import { useLoad, useSend, type Session } from "../session";
import type { Mismatch, MismatchList, Rental, UnpaidList } from "../types";
import { Facts, FormActions, NoteField, Problem, RentalStatus, Screen, when } from "../ui";

// 결제 (F24): 아직 받지 못한 추가 요금과, PG와 원장이 어긋난 결제.
export function PaymentsScreen({ session }: { session: Session }) {
  const { client, say } = session;
  const [staleText, setStaleText] = useState("");
  const askUnpaid = useCallback(() => client.GET("/admin/api/v1/payments/unpaid", { params: {} }), [client]);
  const askMismatches = useCallback(() => client.GET("/admin/api/v1/payments/mismatches", { params: {} }), [client]);
  const unpaid = useLoad<UnpaidList>(session, askUnpaid);
  const mismatches = useLoad<MismatchList>(session, askMismatches);

  return (
    <Screen
      title="결제"
      at={unpaid.at && mismatches.at}
      busy={unpaid.busy || mismatches.busy}
      onRefresh={() => {
        setStaleText("");
        void unpaid.reload();
        void mismatches.reload();
      }}
    >
      <Problem text={staleText} />
      <section aria-labelledby="mismatches">
        <h2 id="mismatches">결제 불일치</h2>
        <p className="hint">PG(카드 결제)와 우리 원장을 3분마다 맞춰 본 결과예요.</p>
        <Problem text={mismatches.error} />
        {mismatches.data && (
          <>
            {mismatches.data.open.length === 0 && <p className="body">지금 어긋난 결제가 없어요.</p>}
            <ul className="cards">
              {mismatches.data.open.map((m) => (
                <li key={m.id}>
                  <OpenMismatch
                    session={session}
                    mismatch={m}
                    onDone={() => {
                      setStaleText("");
                      say(`${mismatchLabel(m.kind)}: 확인했다고 적었어요. 맞춰지면 저절로 풀려요.`);
                      void mismatches.reload();
                    }}
                    onStale={(text) => {
                      setStaleText(text);
                      void mismatches.reload();
                    }}
                  />
                </li>
              ))}
            </ul>
            {mismatches.data.resolved.length > 0 && <ResolvedMismatches mismatches={mismatches.data.resolved} />}
          </>
        )}
      </section>
      <section aria-labelledby="unpaid">
        <h2 id="unpaid">미수금</h2>
        <Problem text={unpaid.error} />
        {unpaid.data && (
          <>
            <p className="body" data-testid="unpaid-total">
              {unpaidSummary(unpaid.data)}
            </p>
            {unpaid.data.rentals.length > 0 && <UnpaidTable rentals={unpaid.data.rentals} />}
            {unpaidCutText(unpaid.data) && <p className="hint">{unpaidCutText(unpaid.data)}</p>}
          </>
        )}
      </section>
    </Screen>
  );
}

function UnpaidTable({ rentals }: { rentals: readonly Rental[] }) {
  return (
    <div className="table-box">
      <table className="table wide">
        <thead>
          <tr>
            <th scope="col">반납한 시각</th>
            <th scope="col">자전거</th>
            <th scope="col">상태</th>
            <th scope="col" className="num">
              요금
            </th>
            <th scope="col" className="num">
              받을 추가 요금
            </th>
            <th scope="col">이용 건</th>
          </tr>
        </thead>
        <tbody>
          {rentals.map((r) => (
            <tr key={r.id} data-rental={r.id}>
              <td data-label="반납한 시각" className="time">
                {when(r.lockedAt)}
              </td>
              <td data-label="자전거" className="mono">
                {r.bikeId}
              </td>
              <td data-label="상태">
                <RentalStatus rental={r} />
              </td>
              <td data-label="요금" className="num">
                {r.fareKrw !== undefined && won(r.fareKrw)}
              </td>
              <td data-label="받을 추가 요금" className="num strong">
                {r.extraKrw !== undefined && won(r.extraKrw)}
              </td>
              <td data-label="이용 건">
                <a className="text-link" href={rentalHref(r.id)} aria-label={`${when(r.lockedAt)} ${r.bikeId} 자세히`}>
                  자세히
                </a>
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

type OpenMismatchProps = { session: Session; mismatch: Mismatch; onDone: () => void; onStale: (text: string) => void };

function OpenMismatch({ session, mismatch: m, onDone, onStale }: OpenMismatchProps) {
  const [open, setOpen] = useState(false);
  const label = mismatchLabel(m.kind);
  return (
    <article className="card" data-mismatch={m.id} aria-label={label}>
      <div className="card-title">
        <h3>{label}</h3>
        <span className={m.checkedAt ? "chip plain" : "chip warn"}>{m.checkedAt ? "확인함" : "확인 안 함"}</span>
        <span className="hint">
          {when(m.firstSeenAt)}부터 · 마지막으로 맞춰 본 때 {when(m.lastSeenAt)}
        </span>
      </div>
      <p className="body">{m.detail}</p>
      <Facts
        rows={[
          ...mismatchAmounts(m).map(({ label: side, text }) => ({ label: side, value: text })),
          { label: "주문번호", value: <span className="id">{m.orderId}</span> },
          ...(m.checkedAt ? [{ label: "확인한 내용", value: <Checked mismatch={m} /> }] : []),
        ]}
      />
      {open && (
        <CheckForm
          session={session}
          mismatch={m}
          onDone={() => {
            setOpen(false);
            onDone();
          }}
          onStale={(text) => {
            setOpen(false);
            onStale(text);
          }}
          onCancel={() => setOpen(false)}
        />
      )}
      <div className="card-actions">
        {!open && (
          <button type="button" className="secondary" onClick={() => setOpen(true)}>
            {m.checkedAt ? "확인한 내용 다시 적기" : "확인했다고 적기"}
          </button>
        )}
        {m.rentalId && (
          <a className="text-link" href={rentalHref(m.rentalId)}>
            이용 건 보기
          </a>
        )}
      </div>
    </article>
  );
}

const Checked = ({ mismatch: m }: { mismatch: Mismatch }) => (
  <>
    {m.checkNote} <span className="sub">({[m.checkedBy, when(m.checkedAt)].join(" · ")})</span>
  </>
);

type CheckFormProps = { session: Session; mismatch: Mismatch; onDone: () => void; onStale: (text: string) => void; onCancel: () => void };

function CheckForm({ session, mismatch: m, onDone, onStale, onCancel }: CheckFormProps) {
  const [note, setNote] = useState("");
  const { busy, error, setError, send } = useSend<Mismatch>(session, onDone, onStale);

  async function submit(e: FormEvent) {
    e.preventDefault();
    const invalid = reasonError(note, "확인한 내용");
    if (invalid) return setError(invalid);
    await send(session.client.POST("/admin/api/v1/payments/mismatches/{mismatchId}/check", { params: { path: { mismatchId: m.id } }, body: { reason: note.trim() } }));
  }

  return (
    <form className="reason-form boxed" onSubmit={submit} aria-label={`${mismatchLabel(m.kind)} 확인`}>
      <NoteField
        label="확인한 내용"
        value={note}
        onChange={(v) => {
          setNote(v);
          setError("");
        }}
        invalid={error !== ""}
        placeholder="예: PG 관리 화면에서 취소된 것을 확인함"
        autoFocus
      />
      <p className="hint">{CHECK_HINT}</p>
      <Problem text={error} />
      <FormActions submit="적기" busy={busy} onCancel={onCancel} />
    </form>
  );
}

function ResolvedMismatches({ mismatches }: { mismatches: readonly Mismatch[] }) {
  return (
    <>
      <h3>최근에 풀린 것</h3>
      <div className="table-box">
        <table className="table wide">
          <thead>
            <tr>
              <th scope="col">풀린 시각</th>
              <th scope="col">무엇이 어긋났나</th>
              <th scope="col">내용</th>
              <th scope="col">확인한 내용</th>
              <th scope="col">이용 건</th>
            </tr>
          </thead>
          <tbody>
            {mismatches.map((m) => (
              <tr key={m.id} data-mismatch={m.id}>
                <td data-label="풀린 시각" className="time">
                  {when(m.resolvedAt)}
                </td>
                <td data-label="무엇이 어긋났나">{mismatchLabel(m.kind)}</td>
                <td data-label="내용" className="text">
                  {m.detail}
                </td>
                <td data-label="확인한 내용" className="text">
                  {m.checkedAt ? <Checked mismatch={m} /> : <span className="sub">—</span>}
                </td>
                <td data-label="이용 건">
                  {m.rentalId ? (
                    <a className="text-link" href={rentalHref(m.rentalId)} aria-label={`${mismatchLabel(m.kind)} 이용 건 보기`}>
                      보기
                    </a>
                  ) : (
                    <span className="sub">—</span>
                  )}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </>
  );
}
