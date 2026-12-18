import { useCallback, useEffect, useState } from "react";
import { ask } from "../api/ask";
import type { Client, Rental } from "../api/client";
import { extraDueText, koreanDateTime } from "../fare";
import { FaultReport } from "../fault/FaultReport";
import { withReport } from "../fault/fault";
import { ScreenBox } from "../Nav";
import { LoadFailed, Loading } from "../Paged";
import { ClosedRows, PrepayRows, ReceiptRows } from "../Receipt";
import { rentalLabel } from "../rental";
import type { Notice } from "../reservation";
import { HOME_HREF, historyHref } from "../route";
import { closedText, detailKind, detailRefreshMs, rentalTimes } from "./history";

type Props = { client: Client; id: string; nameOf: (bikeId: string) => string };

// 이용 건 하나의 영수증(F12). 여기서는 결제하지 않는다: 진행 중이거나 추가 요금이 남은 건은 자전거 화면으로 보낸다.
// id 가 바뀌면 새로 그린다 (부르는 쪽이 key 를 준다).
export function RentalDetail({ client, id, nameOf }: Props) {
  const [r, setRental] = useState<Rental | null>(null);
  const [problem, setProblem] = useState<"gone" | "failed" | null>(null);
  const [notice, setNotice] = useState<Notice | null>(null);
  const [openedAt] = useState(() => Date.now());

  const load = useCallback(async () => {
    const { data, status } = await ask(client.GET("/api/v1/rentals/{rentalId}", { params: { path: { rentalId: id } } }));
    if (data) setRental(data);
    setProblem(data ? null : status === 404 ? "gone" : "failed");
  }, [client, id]);
  useEffect(() => void load(), [load]);

  const every = detailRefreshMs(r?.state);
  useEffect(() => {
    if (every === null) return;
    const t = setInterval(() => void load(), every);
    return () => clearInterval(t);
  }, [load, every]);

  return (
    <ScreenBox id="detail-title" title="이용 자세히 보기">
      <a className="back" href={historyHref()}>
        이용 내역으로
      </a>
      <div role="status">{notice && <p className={`message flat ${notice.kind}`}>{notice.text}</p>}</div>
      {!r && !problem && <Loading />}
      {!r && problem === "gone" && <p className="body empty">이용 내역을 찾을 수 없어요.</p>}
      {!r && problem === "failed" && (
        <LoadFailed
          onRetry={() => {
            setProblem(null);
            void load();
          }}
        />
      )}
      {r && (
        <div className="card">
          <div className="card-head">
            <span className="title">{nameOf(r.bikeId)}</span>
            <span className={r.state === "due" || r.state === "refunding" ? "chip warn" : "chip"}>{rentalLabel(r)}</span>
          </div>
          <div className="stack">
            {rentalTimes(r).map(({ label, at }) => (
              <div key={label} className="row">
                <span className="hint">{label}</span>
                <span>{koreanDateTime(at)}</span>
              </div>
            ))}
          </div>
          <DetailBody r={r} />
          <FaultReport r={r} now={openedAt} client={client} say={setNotice} onReported={(f) => setRental((x) => x && withReport(x, f))} />
        </div>
      )}
    </ScreenBox>
  );
}

function DetailBody({ r }: { r: Rental }) {
  switch (detailKind(r)) {
    case "receipt":
      return (
        <div className="stack">
          <ReceiptRows r={r} />
          {r.state === "due" && (
            <>
              <p className="warn-text">{extraDueText(r)}</p>
              <a className="button" href={HOME_HREF}>
                추가 요금 내러 가기
              </a>
            </>
          )}
        </div>
      );
    case "closed":
      return (
        <div className="stack">
          <p className="body">{closedText(r)}</p>
          <ClosedRows r={r} />
        </div>
      );
    default:
      return (
        <div className="stack">
          <PrepayRows r={r} />
          <p className="body">아직 진행 중이에요. 자전거 화면에서 이어 가 주세요.</p>
          <a className="button" href={HOME_HREF}>
            자전거 화면으로
          </a>
        </div>
      );
  }
}
