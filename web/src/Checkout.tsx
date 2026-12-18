import type { ReactNode } from "react";

// 모의 PG 결제창이 돌려주는 카드 인증 결과 (internal/adapter/pg/mock.go)
const MOCK_AUTH_OK = "mock-auth-ok";
const MOCK_AUTH_DECLINE = "mock-auth-decline";

type Props = { children: ReactNode; payLabel: string; busy: boolean; onPay: (authToken: string) => void };

// 모의 결제창: 정상 카드와 거절되는 카드. 30분 선결제와 반납 뒤 추가 요금이 같이 쓴다.
// children 은 낼 금액 줄들이다.
export function MockCheckout({ children, payLabel, busy, onPay }: Props) {
  return (
    <div className="checkout">
      <p className="mock">모의 결제창 — 실제 PG가 아닙니다</p>
      {children}
      <button type="button" disabled={busy} onClick={() => onPay(MOCK_AUTH_OK)}>
        {payLabel}
      </button>
      <button type="button" className="secondary" disabled={busy} onClick={() => onPay(MOCK_AUTH_DECLINE)}>
        거절되는 카드로 시험
      </button>
    </div>
  );
}
