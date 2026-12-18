import { useCallback, useEffect, useReducer, useRef, type Key, type ReactNode } from "react";
import { emptyList, pagedReducer, type Page, type Paged } from "./paging";

type FetchPage<T, C> = (before?: C) => Promise<Page<T, C> | null>;

// 서버가 쪽으로 나눠 주는 목록. 화면을 열 때마다 처음부터 새로 받는다. fetchPage 는 바뀌지 않는 함수여야 한다.
export function usePaged<T, C>(fetchPage: FetchPage<T, C>) {
  const [list, send] = useReducer(pagedReducer<T, C>, emptyList);
  const open = useCallback(async () => {
    send({ type: "open" });
    send({ type: "opened", page: await fetchPage() });
  }, [fetchPage]);
  const more = useCallback(
    async (after: C) => {
      send({ type: "more" });
      send({ type: "added", page: await fetchPage(after), after });
    },
    [fetchPage],
  );
  useEffect(() => void open(), [open]);
  return { list, open, more };
}

type Props<T, C> = {
  label: string; // 목록의 이름 (화면 낭독기)
  empty: string; // 아무것도 없을 때
  of: { list: Paged<T, C>; open: () => Promise<void>; more: (after: C) => Promise<void> };
  keyOf: (item: T) => Key;
  row: (item: T) => ReactNode; // 줄마다 링크(a) 하나
};

export function PagedList<T, C>({ label, empty, of: { list, open, more }, keyOf, row }: Props<T, C>) {
  const rows = useRef<HTMLUListElement>(null);
  const shown = useRef(0); // "더 보기"를 누를 때 보이던 줄 수
  const { items, next } = list;

  // 더 받으면 새로 나온 첫 줄에 초점을 옮긴다: 마지막 쪽이면 "더 보기" 버튼이 사라져 초점을 잃기 때문이다.
  useEffect(() => {
    if (shown.current === 0 || items.length <= shown.current) return;
    rows.current?.children[shown.current]?.querySelector("a")?.focus();
    shown.current = 0;
  }, [items.length]);

  if (list.status === "loading") return <Loading />;
  if (list.status === "failed") return <LoadFailed onRetry={open} />;
  if (items.length === 0) return <p className="body empty">{empty}</p>;
  return (
    <>
      <ul ref={rows} className="rows" aria-label={label}>
        {items.map((item) => (
          <li key={keyOf(item)}>{row(item)}</li>
        ))}
      </ul>
      {list.more === "failed" && (
        <p className="message" role="alert">
          다음 내역을 불러오지 못했어요. 다시 눌러 주세요.
        </p>
      )}
      {next !== undefined && (
        <button
          type="button"
          className="secondary"
          disabled={list.more === "loading"}
          onClick={() => {
            shown.current = items.length;
            return more(next);
          }}
        >
          {list.more === "loading" ? "불러오는 중이에요…" : "더 보기"}
        </button>
      )}
    </>
  );
}

export function Loading() {
  return (
    <p className="body empty" aria-busy="true">
      불러오는 중이에요…
    </p>
  );
}

export function LoadFailed({ onRetry }: { onRetry: () => void }) {
  return (
    <div className="stack">
      <p className="message" role="alert">
        불러오지 못했어요. 연결을 확인하고 다시 시도해 주세요.
      </p>
      <button type="button" className="secondary" onClick={onRetry}>
        다시 시도
      </button>
    </div>
  );
}
