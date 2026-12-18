import { errorText } from "./admin";
import type { ApiError } from "./api/client";

// 요청 하나의 결과를 화면이 할 일로 나눈다. 어느 화면이든 같은 규칙을 쓴다.
//   ok       받은 값을 보인다
//   expired  세션이 없다 (401): 로그인 화면으로 간다
//   stale    화면이 본 것과 서버가 다르다 (409 다른 사람이 먼저 처리함, 404 없어짐): 알리고 다시 받는다
//   failed   그 밖의 오류: 문구만 보인다
export type Reply<T> = { data?: T; error?: ApiError; response: Response };
export type Answer<T> = { kind: "ok"; data: T } | { kind: "expired" } | { kind: "stale" | "failed"; text: string };

export const NETWORK_TEXT = "서버에 닿지 않아요. 연결을 확인하고 다시 시도해 주세요.";

export function answerOf<T>({ data, error, response }: Reply<T>): Answer<T> {
  if (response.ok) return { kind: "ok", data: data as T };
  if (response.status === 401) return { kind: "expired" };
  const changed = response.status === 404 || response.status === 409;
  return { kind: changed ? "stale" : "failed", text: errorText(error?.code ?? "", error?.message) };
}
