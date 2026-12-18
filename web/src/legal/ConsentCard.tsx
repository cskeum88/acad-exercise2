import { useId, useState } from "react";
import { ask } from "../api/ask";
import type { Client, LegalDocumentKind } from "../api/client";
import { LoadFailed, Loading } from "../Paged";
import { errorText } from "../rental";
import type { Notice } from "../reservation";
import { DOCUMENT_CHANGED_TEXT, allTicked, consentBody, docsToAgree, tick, tickAll, type Ticks } from "./legal";
import { DocumentBody } from "./LegalScreen";
import { useLegalDocuments } from "./useLegalDocuments";

type Props = {
  client: Client;
  needed: LegalDocumentKind[]; // Me.consentsNeeded
  say: (notice: Notice | null) => void;
  onAgreed: (stillNeeded: LegalDocumentKind[]) => void;
  onStale: () => void; // 동의할 문서가 바뀌었다: 내 정보를 다시 받는다
};

// 예약하기 전의 약관·개인정보 동의(F16). 동의할 것이 남은 사람에게 지도 대신 나온다.
// 화면에 보인 문서의 판을 그대로 보낸다. 그 사이 판이 바뀌었으면(409) 새로 받아 처음부터 다시 묻는다.
export function ConsentCard({ client, needed, say, onAgreed, onStale }: Props) {
  const { docs, reload } = useLegalDocuments(client);
  const [ticks, setTicks] = useState<Ticks>(new Set());
  const [busy, setBusy] = useState(false);
  const id = useId();

  const startOver = () => {
    setTicks(new Set());
    onStale();
    void reload();
  };

  if (docs === undefined) return <Loading />;
  const asked = docs ? docsToAgree(docs, needed) : [];
  if (asked.length === 0) return <LoadFailed onRetry={startOver} />;

  async function agree() {
    setBusy(true);
    const { data, error } = await ask(client.POST("/api/v1/consents", { body: consentBody(asked) }));
    setBusy(false);
    if (data) return onAgreed(data.needed);
    if (error?.code !== "DOCUMENT_CHANGED") return say({ kind: "error", text: errorText(error?.code, error?.message ?? "") });
    say({ kind: "warn", text: DOCUMENT_CHANGED_TEXT });
    startOver();
  }

  const all = allTicked(asked, ticks);
  return (
    <div className="card" role="group" aria-labelledby={`${id}-t`} aria-describedby={`${id}-d`}>
      <p id={`${id}-t`} className="title">
        약관 동의
      </p>
      <p id={`${id}-d`} className="body">
        예약하기 전에 아래 문서를 읽고 동의해 주세요. 동의하지 않으면 새로 예약할 수 없어요.
      </p>
      <label className="check all">
        <input type="checkbox" checked={all} onChange={(e) => setTicks(tickAll(asked, e.target.checked))} />
        <span>모두 동의</span>
      </label>
      {asked.map((d) => (
        <div key={d.kind} className="consent">
          <label className="check">
            <input type="checkbox" checked={ticks.has(d.kind)} onChange={(e) => setTicks(tick(ticks, d.kind, e.target.checked))} />
            <span>(필수) {d.title}</span>
          </label>
          <details>
            <summary>
              <span className="sr-only">{d.title} </span>내용 읽기{d.draft && " (초안)"}
            </summary>
            <DocumentBody doc={d} />
          </details>
        </div>
      ))}
      <button type="button" disabled={!all || busy} onClick={agree}>
        동의하고 시작하기
      </button>
    </div>
  );
}
