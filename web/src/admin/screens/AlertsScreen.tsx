import { useCallback } from "react";
import { alertLabel, alertLinks } from "../alerts";
import { useLoad, type Session } from "../session";
import type { Alert, AlertList } from "../types";
import { Problem, Screen, when } from "../ui";

// 이상 상황 (F27). 서버가 20초마다 찾아 적고, 끝나면 저절로 닫는다. 운영자가 여기서 바꾸는 것은 없다.
export function AlertsScreen({ session }: { session: Session }) {
  const { client } = session;
  const request = useCallback(() => client.GET("/admin/api/v1/alerts", { params: {} }), [client]);
  const { data, error, busy, at, reload } = useLoad<AlertList>(session, request);
  return (
    <Screen title="이상 상황" at={at} busy={busy} onRefresh={reload}>
      <Problem text={error} />
      {data && (
        <>
          <section aria-labelledby="open-alerts">
            <h2 id="open-alerts">지금 {data.open.length}건</h2>
            {data.open.length === 0 ? <p className="body">지금 이상 상황이 없어요.</p> : <AlertTable alerts={data.open} />}
            <p className="hint">원인이 없어지면 저절로 끝난 것으로 바뀌어요.</p>
          </section>
          <section aria-labelledby="ended-alerts">
            <h2 id="ended-alerts">최근에 끝난 것</h2>
            {data.resolved.length === 0 ? <p className="body">끝난 이상 상황이 없어요.</p> : <AlertTable alerts={data.resolved} ended />}
          </section>
        </>
      )}
    </Screen>
  );
}

function AlertTable({ alerts, ended = false }: { alerts: readonly Alert[]; ended?: boolean }) {
  return (
    <div className="table-box">
      <table className="table wide">
        <thead>
          <tr>
            <th scope="col">생긴 시각</th>
            {ended && <th scope="col">끝난 시각</th>}
            <th scope="col">종류</th>
            <th scope="col">내용</th>
            <th scope="col">이어서 볼 곳</th>
          </tr>
        </thead>
        <tbody>
          {alerts.map((a) => (
            <tr key={a.id} data-alert={a.kind}>
              <td data-label="생긴 시각" className="time">
                {when(a.detectedAt)}
              </td>
              {ended && (
                <td data-label="끝난 시각" className="time">
                  {when(a.resolvedAt)}
                </td>
              )}
              <td data-label="종류" className={ended ? undefined : "strong"}>
                {alertLabel(a.kind)}
              </td>
              <td data-label="내용" className="text">
                {a.detail}
              </td>
              <td data-label="이어서 볼 곳">
                <span className="links">
                  {alertLinks(a).map(({ text, href }) => (
                    <a key={href} className="text-link" href={href}>
                      {text}
                    </a>
                  ))}
                </span>
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}
