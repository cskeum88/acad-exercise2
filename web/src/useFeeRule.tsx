import { useEffect, useRef, useState } from "react";
import { ask } from "./api/ask";
import type { Client, FeeRule } from "./api/client";

const ANSWER_WITHIN_MS = 5000;

// 지금 예약하면 적용되는 요금 규칙. 앱을 열 때와 자전거를 고를 때마다 새로 받는다.
// 받지 못하면 null: 예전 금액을 보이지 않고 금액을 아예 보이지 않는다.
export function useFeeRule(client: Client, picked: string | null): FeeRule | null {
  const [rule, setRule] = useState<FeeRule | null>(null);
  const asked = useRef(0);
  useEffect(() => {
    const n = ++asked.current;
    void ask(client.GET("/api/v1/fee-rule", { signal: AbortSignal.timeout(ANSWER_WITHIN_MS) })).then(({ data }) => {
      if (asked.current === n) setRule(data ?? null); // 늦게 온 앞선 답은 버린다
    });
  }, [client, picked]);
  return rule;
}
