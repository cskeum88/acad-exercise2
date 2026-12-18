import type { ApiError } from "./client";

// 서버의 답. 연결이 끊겨 답이 없으면 status 0.
// error 는 화면이 보일 오류이고, code 는 서버가 준 코드다 (없을 수 있다).
export type Answer<T> = { data?: T; error?: { code?: string; message: string }; status: number };

type Asked<T> = Promise<{ data?: T; error?: ApiError; response: Response }>;

const NO_ANSWER = "서버에 연결하지 못했어요. 잠시 뒤 다시 시도해 주세요.";
const BROKEN = "지금은 처리하지 못했어요. 잠시 뒤 다시 시도해 주세요.";

// 요청 하나의 결과를 언제나 값으로 돌려준다. 연결이 끊긴 것도, 우리 형식이 아닌 오류(중간 서버의 502 등)도 error 로 온다.
// 개인의 이용 내역·적립금·동의 결과는 화면이 떠 있는 동안 메모리에만 두고 어디에도 저장하지 않는다.
export async function ask<T>(asked: Asked<T>): Promise<Answer<T>> {
  let res: Awaited<Asked<T>>;
  try {
    res = await asked;
  } catch {
    return { status: 0, error: { message: NO_ANSWER } };
  }
  const { data, response } = res;
  if (response.ok) return { status: response.status, data };
  const e = res.error as Partial<ApiError> | undefined;
  return { status: response.status, error: { code: e?.code, message: e?.message || BROKEN } };
}
