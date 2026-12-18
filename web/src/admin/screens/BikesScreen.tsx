import { Fragment, useCallback, useEffect, useState, type FormEvent } from "react";
import { CampusMap } from "../../CampusMap";
import {
  OUTSIDE_TEXT,
  REFRESH_MS,
  STATUSES,
  clockTime,
  countByStatus,
  markerLabel,
  outsideText,
  reasonError,
  statusColor,
  statusLabel,
  suspendedWhileBusy,
  suspensionText,
} from "../admin";
import type { AdminBike, AdminBikeList } from "../api/client";
import { bikeFaultText, resumeHint } from "../faults";
import { tabHref } from "../route";
import { usePoll, useSend, type Session } from "../session";
import { FormActions, NoteField, Problem } from "../ui";

type Pending = { bikeId: string; action: "suspend" | "resume" };

// 자전거 현황 (F20, F21, F22). 이 탭이 열려 있는 동안만 5초마다 다시 받는다.
// bikeId: 다른 탭에서 이 자전거를 보러 왔으면 그 줄을 찾아 준다.
export function BikesScreen({ session, bikeId }: { session: Session; bikeId: string | null }) {
  const { client, ask, say } = session;
  const [list, setList] = useState<AdminBikeList | null>(null);
  const [loadError, setLoadError] = useState("");
  const [staleText, setStaleText] = useState("");
  const [picked, setPicked] = useState<string | null>(bikeId);
  const [pending, setPending] = useState<Pending | null>(null);

  const load = useCallback(async () => {
    const answer = await ask(client.GET("/admin/api/v1/bikes", { params: {} }));
    if (answer.kind === "expired") return;
    if (answer.kind === "ok") {
      setList(answer.data);
      setLoadError("");
    } else setLoadError(answer.text);
  }, [ask, client]);

  useEffect(() => void load(), [load]);
  usePoll(session, load, REFRESH_MS);

  const loaded = list !== null;
  useEffect(() => {
    if (loaded && bikeId) scrollToBike(bikeId);
  }, [loaded, bikeId]);

  function pick(id: string) {
    setPicked(id);
    scrollToBike(id);
  }

  function open(next: Pending) {
    setStaleText("");
    setPending(next);
  }

  function changed(bike: AdminBike, action: Pending["action"]) {
    setList((l) => (l ? { ...l, bikes: l.bikes.map((b) => (b.id === bike.id ? bike : b)) } : l));
    setPending(null);
    say(`${bike.id} ${bike.name}: ${action === "suspend" ? "이용 중지했어요. 새 예약을 받지 않아요." : "다시 이용할 수 있게 했어요."}`);
    void load();
  }

  const bikes = list?.bikes ?? [];
  const counts = countByStatus(bikes);
  const outside = outsideText(bikes);

  return (
    <>
      <h1 className="sr-only" tabIndex={-1}>
        자전거
      </h1>
      <Problem text={loadError} />
      <Problem text={staleText} />

      <section className="summary-wrap" aria-label="상태별 자전거">
        <ul className="summary">
          {STATUSES.map((s) => (
            <li key={s} className="stat" data-status={s}>
              <span className="dot" style={{ background: statusColor(s) }} aria-hidden="true" />
              <span className="stat-label">{statusLabel(s)}</span> <strong className="stat-n">{counts[s]}</strong>대
            </li>
          ))}
        </ul>
        <div className="summary-foot">
          <p className="hint" aria-live="off">
            전체 {bikes.length}대 · {list ? `${clockTime(list.asOf)} 기준` : "불러오는 중"} · 5초마다 새로 받아요
          </p>
          {outside && <span className="chip warn">{outside}</span>}
        </div>
      </section>

      <div className="admin-grid">
        <section className="admin-map" aria-label="자전거 위치">
          <CampusMap bikes={bikes} picked={picked} onPick={pick} tone={(b) => ({ color: statusColor(b.status), label: markerLabel(b) })} />
          <p className="hint">표시를 누르면 표에서 그 자전거를 찾아 줘요.</p>
        </section>

        <section className="admin-list" aria-label="자전거 목록">
          <table className="table bike-table">
            <thead>
              <tr>
                <th scope="col">번호</th>
                <th scope="col">이름</th>
                <th scope="col">배터리</th>
                <th scope="col">상태</th>
                <th scope="col">이용 중지 사유·관리자·시각</th>
                <th scope="col">
                  <span className="sr-only">작업</span>
                </th>
              </tr>
            </thead>
            <tbody>
              {bikes.map((b) => (
                <Fragment key={b.id}>
                  <BikeRow bike={b} picked={b.id === picked} open={pending?.bikeId === b.id} onOpen={(action) => open({ bikeId: b.id, action })} />
                  {pending?.bikeId === b.id && (
                    <tr className="form-row">
                      <td colSpan={6}>
                        <ReasonForm
                          session={session}
                          bike={b}
                          action={pending.action}
                          onDone={(bike) => changed(bike, pending.action)}
                          onCancel={() => setPending(null)}
                          onStale={(text) => {
                            setPending(null);
                            setStaleText(text);
                            void load();
                          }}
                        />
                      </td>
                    </tr>
                  )}
                </Fragment>
              ))}
            </tbody>
          </table>
        </section>
      </div>
    </>
  );
}

const scrollToBike = (id: string) => document.getElementById(`bike-${id}`)?.scrollIntoView({ block: "nearest", behavior: "smooth" });

type BikeRowProps = { bike: AdminBike; picked: boolean; open: boolean; onOpen: (action: Pending["action"]) => void };

function BikeRow({ bike: b, picked, open, onOpen }: BikeRowProps) {
  const faults = bikeFaultText(b.openFaults);
  return (
    <tr id={`bike-${b.id}`} data-bike={b.id} className={picked ? "picked" : undefined}>
      <td data-label="번호" className="mono">
        {b.id}
      </td>
      <td data-label="이름">{b.name}</td>
      <td data-label="배터리" className={b.batteryLow ? "low" : undefined}>
        <span className="marks">
          {b.batteryPercent}%{b.batteryLow && <span className="chip warn">배터리 부족</span>}
        </span>
      </td>
      <td data-label="상태">
        <span className="marks">
          <span className="status">
            <span className="dot" style={{ background: statusColor(b.status) }} aria-hidden="true" />
            {statusLabel(b.status)}
          </span>
          {suspendedWhileBusy(b) && <span className="chip warn">이용 중지됨</span>}
          {b.outsideCampus && <span className="chip warn">{OUTSIDE_TEXT}</span>}
          {faults && (
            <a className="chip warn" href={tabHref("faults")}>
              {faults}
            </a>
          )}
        </span>
      </td>
      <td data-label="이용 중지" className="why">
        {suspensionText(b) || <span className="sub">—</span>}
      </td>
      <td data-label="작업" className="act">
        {open ? null : b.suspended ? (
          <button type="button" className="secondary" aria-label={`${b.id} 이용 재개`} onClick={() => onOpen("resume")}>
            이용 재개
          </button>
        ) : (
          <button type="button" className="secondary warn" aria-label={`${b.id} 이용 중지`} onClick={() => onOpen("suspend")}>
            이용 중지
          </button>
        )}
      </td>
    </tr>
  );
}

type ReasonFormProps = {
  session: Session;
  bike: AdminBike;
  action: Pending["action"];
  onDone: (bike: AdminBike) => void;
  onCancel: () => void;
  onStale: (text: string) => void;
};

function ReasonForm({ session, bike, action, onDone, onCancel, onStale }: ReasonFormProps) {
  const [reason, setReason] = useState("");
  const { busy, error, setError, send } = useSend(session, onDone, onStale);
  const suspend = action === "suspend";
  const verb = suspend ? "이용 중지" : "이용 재개";
  const busyBike = bike.status === "reserved" || bike.status === "in_use";
  const faultHint = resumeHint(bike.openFaults);

  async function submit(e: FormEvent) {
    e.preventDefault();
    const invalid = reasonError(reason);
    if (invalid) return setError(invalid);
    const opts = { params: { path: { bikeId: bike.id } }, body: { reason: reason.trim() } };
    const { client } = session;
    await send(suspend ? client.POST("/admin/api/v1/bikes/{bikeId}/suspend", opts) : client.POST("/admin/api/v1/bikes/{bikeId}/resume", opts));
  }

  return (
    <form className="reason-form" onSubmit={submit} aria-label={`${bike.id} ${bike.name} ${verb}`}>
      <NoteField
        label={`${bike.id} ${bike.name} ${verb} 사유`}
        value={reason}
        onChange={(v) => {
          setReason(v);
          setError("");
        }}
        invalid={error !== ""}
        placeholder={suspend ? "예: 앞바퀴 펑크, 수리 맡김" : "예: 수리 끝, 점검 완료"}
        autoFocus
      />
      {suspend && busyBike && <p className="warn-text">타는 중인 건은 끝까지 진행되고 새 예약만 막힙니다.</p>}
      {suspend && !busyBike && <p className="hint">이용 중지하면 이용자 지도에서 사라지고 새 예약을 받지 않아요.</p>}
      {!suspend && faultHint && <p className="warn-text">{faultHint}</p>}
      <Problem text={error} />
      <FormActions submit={`${verb}하기`} busy={busy} warn={suspend} onCancel={onCancel} />
    </form>
  );
}
