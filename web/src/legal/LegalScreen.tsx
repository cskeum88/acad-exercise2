import type { Client, LegalDocument, LegalDocumentKind } from "../api/client";
import { ScreenBox } from "../Nav";
import { LoadFailed, Loading } from "../Paged";
import { HOME_HREF, legalHref } from "../route";
import { DRAFT_TEXT } from "./legal";
import { useLegalDocuments } from "./useLegalDocuments";

type Props = { client: Client; kind: LegalDocumentKind | null; signedIn: boolean };

// 약관 화면(F16): 게시한 문서의 목록과 하나의 전문. 로그인하지 않아도 열린다.
export function LegalScreen({ client, kind, signedIn }: Props) {
  const { docs, reload } = useLegalDocuments(client);
  const doc = docs?.find((d) => d.kind === kind);
  return (
    <ScreenBox id="legal-title" title={doc?.title ?? "약관"}>
      {kind ? (
        <a className="back" href={legalHref()}>
          약관 목록으로
        </a>
      ) : (
        !signedIn && (
          <a className="back" href={HOME_HREF}>
            로그인 화면으로
          </a>
        )
      )}
      {docs === undefined && <Loading />}
      {docs === null && <LoadFailed onRetry={reload} />}
      {docs && !kind && <DocumentList docs={docs} />}
      {docs && kind && (doc ? <DocumentText doc={doc} /> : <p className="body empty">지금은 게시하지 않는 문서예요.</p>)}
    </ScreenBox>
  );
}

function DocumentList({ docs }: { docs: LegalDocument[] }) {
  if (docs.length === 0) return <p className="body empty">아직 게시한 문서가 없어요.</p>;
  return (
    <ul className="rows" aria-label="약관 목록">
      {docs.map((d) => (
        <li key={d.kind}>
          <a className="list-row" href={legalHref(d.kind)}>
            <span className="row">
              <strong>{d.title}</strong>
              {d.draft && <DraftMark />}
            </span>
            <span className="hint">버전 {d.version}</span>
          </a>
        </li>
      ))}
    </ul>
  );
}

function DocumentText({ doc }: { doc: LegalDocument }) {
  return (
    <article className="card">
      <p className="row">
        <span className="hint">버전 {doc.version}</span>
        {doc.draft && <DraftMark />}
      </p>
      <DocumentBody doc={doc} />
    </article>
  );
}

const DraftMark = () => <span className="chip warn">초안</span>;

// 문서 본문. 동의 카드도 같은 글을 그 자리에서 펼쳐 보인다.
export function DocumentBody({ doc }: { doc: LegalDocument }) {
  return (
    <div className="document">
      {doc.draft && <p className="message warn flat">{DRAFT_TEXT}</p>}
      {doc.body.map((p, i) => (
        <p key={i} className="body">
          {p}
        </p>
      ))}
    </div>
  );
}
