import type { OutageTest } from "./outage";

type Props = { busy: boolean; onTest: (test: OutageTest) => void };

// 모의 장애 시험 (모의 연동에서만 보인다). 시연 때만 쓰므로 접어 둔다.
export function MockOutage({ busy, onTest }: Props) {
  return (
    <details className="mock-outage">
      <summary>모의 장애 시험</summary>
      <div className="mock-outage-actions">
        <button type="button" className="secondary" disabled={busy} onClick={() => onTest("cutVendor")}>
          자전거 회사 연결 끊기
        </button>
        <button type="button" className="secondary" disabled={busy} onClick={() => onTest("cutPg")}>
          카드 결제 연결 끊기
        </button>
        <button type="button" className="secondary" disabled={busy} onClick={() => onTest("restore")}>
          모두 다시 연결하기
        </button>
      </div>
    </details>
  );
}
