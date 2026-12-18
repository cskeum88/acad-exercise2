import { useCallback } from "react";
import { minutesText, won } from "../admin";
import { FILE_HINT, problemText, ruleLines, unitText } from "../feeRules";
import { useLoad, type Session } from "../session";
import type { FeeRules } from "../types";
import { Problem, Screen, when } from "../ui";

// 요금 규칙 (F25): 지금 규칙, 파일에 있는 오류, 지난 규칙과 오류. 규칙은 서버의 파일에서만 바꾼다.
export function FeeRulesScreen({ session }: { session: Session }) {
  const { client } = session;
  const request = useCallback(() => client.GET("/admin/api/v1/fee-rules", { params: {} }), [client]);
  const { data, error, busy, at, reload } = useLoad<FeeRules>(session, request);
  return (
    <Screen title="요금 규칙" at={at} busy={busy} onRefresh={reload}>
      <Problem text={error} />
      {data && (
        <>
          {data.problem !== undefined && (
            <div className="message file-problem" role="alert">
              <strong>{problemText(data.current.version)}</strong>
              <p>{data.problem}</p>
            </div>
          )}
          <section className="card" aria-labelledby="current-rule">
            <div className="card-title">
              <h2 id="current-rule">지금 규칙</h2>
              <span className="hint">
                {data.current.version}번 · {when(data.current.appliedAt)}부터
              </span>
            </div>
            <div className="lines">
              {ruleLines(data.current).map((line) => (
                <p key={line} className="body">
                  {line}
                </p>
              ))}
            </div>
            <p className="hint">{FILE_HINT}</p>
          </section>
          <section aria-labelledby="rule-versions">
            <h2 id="rule-versions">반영한 규칙</h2>
            <div className="table-box">
              <table className="table">
                <thead>
                  <tr>
                    <th scope="col">번호</th>
                    <th scope="col">반영한 시각</th>
                    <th scope="col">기본</th>
                    <th scope="col">추가 요금</th>
                    <th scope="col">최대</th>
                    <th scope="col">예약 유지</th>
                  </tr>
                </thead>
                <tbody>
                  {data.versions.map((v) => (
                    <tr key={v.version} data-version={v.version}>
                      <td data-label="번호" className="mono">
                        <span className="marks">
                          {v.version}번{v.version === data.current.version && <span className="chip">지금</span>}
                        </span>
                      </td>
                      <td data-label="반영한 시각" className="time">
                        {when(v.appliedAt)}
                      </td>
                      <td data-label="기본">
                        {minutesText(v.baseMinutes)} {won(v.baseKrw)}
                      </td>
                      <td data-label="추가 요금">{unitText(v)}</td>
                      <td data-label="최대">{won(v.maxKrw)}</td>
                      <td data-label="예약 유지">{minutesText(v.holdMinutes)}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </section>
          <section aria-labelledby="rule-errors">
            <h2 id="rule-errors">지난 파일 오류</h2>
            {data.errors.length === 0 ? (
              <p className="body">반영하지 못한 파일이 없어요.</p>
            ) : (
              <div className="table-box">
                <table className="table">
                  <thead>
                    <tr>
                      <th scope="col">처음 발견한 시각</th>
                      <th scope="col">오류</th>
                    </tr>
                  </thead>
                  <tbody>
                    {data.errors.map((e) => (
                      <tr key={`${e.at} ${e.message}`}>
                        <td data-label="처음 발견한 시각" className="time">
                          {when(e.at)}
                        </td>
                        <td data-label="오류" className="text">
                          {e.message}
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </section>
        </>
      )}
    </Screen>
  );
}
