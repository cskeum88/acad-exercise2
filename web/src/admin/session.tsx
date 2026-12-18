import { useCallback, useEffect, useRef, useState } from "react";
import { NETWORK_TEXT, answerOf, type Answer, type Reply } from "./answer";
import type { AdminClient } from "./api/client";

// 로그인한 동안 모든 탭이 함께 쓰는 것. 틀(Shell.tsx)이 만들어 준다.
export type Session = {
  client: AdminClient;
  // 서버에 묻는다. 세션이 없으면(401) 로그인 화면으로 보낸다. 받은 값은 어디에도 저장하지 않는다.
  ask: <T>(reply: Promise<Reply<T>>) => Promise<Answer<T>>;
  // 화면에 하나뿐인 알림 칸(role=status)에 결과를 적는다.
  say: (text: string) => void;
  // 처리할 일의 개수(메뉴의 표시)를 다시 받는다. 운영자가 무엇을 바꿀 때마다 부른다.
  recount: () => void;
  // 사람이 30분 동안 손대지 않았으면 로그아웃하고 true. 저절로 도는 요청은 보내기 전에 꼭 묻는다.
  idle: () => boolean;
};

export async function askServer<T>(reply: Promise<Reply<T>>): Promise<Answer<T>> {
  try {
    return answerOf(await reply);
  } catch {
    return { kind: "failed", text: NETWORK_TEXT };
  }
}

// ms 마다 run 을 부른다. 이 요청도 서버의 30분 타이머를 늘리므로 손대지 않은 지 오래면 부르지 않는다.
export function usePoll({ idle }: Session, run: () => unknown, ms: number) {
  useEffect(() => {
    const t = setInterval(() => {
      if (!idle()) run();
    }, ms);
    return () => clearInterval(t);
  }, [idle, run, ms]);
}

// 한 번에 다 받는 목록이나 이용 건. 화면을 열 때 받고, reload 로 다시 받는다 (볼 때마다 감사 기록에 남으므로 저절로 다시 묻지 않는다).
// request 는 바뀌지 않는 함수여야 한다 (useCallback).
export function useLoad<T>({ ask }: Session, request: () => Promise<Reply<T>>) {
  const [data, setData] = useState<T | null>(null);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(true);
  const [at, setAt] = useState(""); // 마지막으로 받은 시각
  const turn = useRef(0); // 늦게 온 앞선 답은 버린다

  const show = useCallback((fresh: T) => {
    turn.current += 1;
    setData(fresh);
    setAt(new Date().toISOString());
    setError("");
    setBusy(false);
  }, []);

  const reload = useCallback(async () => {
    const mine = ++turn.current;
    setBusy(true);
    const answer = await ask(request());
    if (mine !== turn.current || answer.kind === "expired") return;
    if (answer.kind === "ok") return show(answer.data);
    setError(answer.text);
    setBusy(false);
  }, [ask, request, show]);

  useEffect(() => void reload(), [reload]);
  return { data, error, busy, at, reload, show };
}

type Page<T, C> = { items: T[]; next?: C };
type Pages<T, C> = { items: T[] | null; next?: C; error: string; busy: boolean; at: string };

// 조건으로 찾고 "더 보기"로 이어 받는 목록. request 와 pageOf 는 바뀌지 않는 함수여야 한다.
export function usePages<Q, D, T, C>({ ask }: Session, request: (query: Q, before?: C) => Promise<Reply<D>>, pageOf: (data: D) => Page<T, C>) {
  const [pages, setPages] = useState<Pages<T, C>>({ items: null, error: "", busy: false, at: "" });
  const query = useRef<Q | null>(null); // 지금 보이는 목록의 조건. 그 뒤에 고친 입력 칸과 섞이지 않게 따로 둔다
  const turn = useRef(0);

  // 조건을 바꿔 찾으면 앞선 목록을 지운다: 찾지 못했는데 다른 조건의 목록이 남아 보이면 안 된다.
  const find = useCallback(
    async (q: Q) => {
      const mine = ++turn.current;
      const again = q === query.current;
      query.current = q;
      setPages((p) => ({ ...p, items: again ? p.items : null, next: again ? p.next : undefined, error: "", busy: true }));
      const answer = await ask(request(q));
      if (mine !== turn.current || answer.kind === "expired") return;
      if (answer.kind === "ok") setPages({ ...pageOf(answer.data), error: "", busy: false, at: new Date().toISOString() });
      else setPages((p) => ({ ...p, error: answer.text, busy: false }));
    },
    [ask, request, pageOf],
  );

  const more = useCallback(
    async (before: C) => {
      if (query.current === null) return;
      const mine = ++turn.current;
      setPages((p) => ({ ...p, error: "", busy: true }));
      const answer = await ask(request(query.current, before));
      if (mine !== turn.current || answer.kind === "expired") return;
      if (answer.kind === "ok") {
        const page = pageOf(answer.data);
        setPages((p) => ({ ...p, items: [...(p.items ?? []), ...page.items], next: page.next, busy: false }));
      } else setPages((p) => ({ ...p, error: answer.text, busy: false }));
    },
    [ask, request, pageOf],
  );

  const refresh = useCallback(() => (query.current === null ? undefined : find(query.current)), [find]);
  return { ...pages, find, more, refresh };
}

// 운영자가 무엇을 바꾸는 요청 하나. 성공하면 onDone, 다른 사람이 먼저 처리했거나 없어졌으면 onStale, 나머지 오류는 그 자리에 보인다.
export function useSend<T>({ ask, recount }: Session, onDone: (data: T) => void, onStale: (text: string) => void) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  async function send(reply: Promise<Reply<T>>) {
    setBusy(true);
    setError("");
    const answer = await ask(reply);
    if (answer.kind === "expired") return;
    setBusy(false);
    if (answer.kind === "failed") return setError(answer.text);
    recount();
    if (answer.kind === "ok") onDone(answer.data);
    else onStale(answer.text);
  }
  return { busy, error, setError, send };
}
